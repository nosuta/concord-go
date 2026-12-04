package community

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

var ErrRefounding = errors.New("community: invalid refounding input")

func validateRecipient(pk nostr.PubKey) error {
	if _, err := nostr.PubKeyFromHex(pk.Hex()); err != nil {
		return fmt.Errorf("%w: recipient: %w", ErrRefounding, err)
	}
	return nil
}

// baseRekeyKeys derives the stream that carries a base rotation at newEpoch
// (CORD-06 §2): group_key("concord/base-rekey-pseudonym", prior_root,
// community_id, new_epoch). BaseRekeyAddress exposes the address alone; a
// rotator needs the signer and conversation key to seal the rotation.
func baseRekeyKeys(priorRoot, communityID [32]byte, newEpoch uint64) (stream.KeySet, error) {
	key, err := ckdf.NewGroupKey(LabelBaseRekeyPseudonym, priorRoot[:], communityID[:], &newEpoch)
	if err != nil {
		return stream.KeySet{}, err
	}
	return stream.KeySet{PublicKey: key.PublicKey, SecretKey: key.SecretKey, ConvKey: key.ConvKey}, nil
}

// channelRekeyKeys derives the stream that carries a private channel
// rotation at newEpoch. Per CORD-06 §3 channel rekeys are sealed and
// addressed under the PRIOR community_root, never the freshly minted one.
func channelRekeyKeys(priorRoot, channelID [32]byte, newEpoch uint64) (stream.KeySet, error) {
	key, err := ckdf.NewGroupKey(LabelRekeyPseudonym, priorRoot[:], channelID[:], &newEpoch)
	if err != nil {
		return stream.KeySet{}, err
	}
	return stream.KeySet{PublicKey: key.PublicKey, SecretKey: key.SecretKey, ConvKey: key.ConvKey}, nil
}

// wrapRekeyChunks seals each chunk of a built rotation into the rekey stream
// as an encrypted (20013) wrap signed by the rotator's real key (CORD-06 §1).
// The rotator may hold no raw secret (a NIP-07 extension), so the seal is
// signed through signer.
func wrapRekeyChunks(ctx context.Context, chunks []nostr.Event, signer nostr.Signer, keys stream.KeySet) ([]nostr.Event, error) {
	s := stream.New(nil, nil, keys)
	wraps := make([]nostr.Event, 0, len(chunks))
	for _, chunk := range chunks {
		wrap, err := s.PublishSigner(ctx, giftwrap.KindSealEncrypted, chunk, signer, nil)
		if err != nil {
			return nil, err
		}
		wraps = append(wraps, wrap)
	}
	return wraps, nil
}

// BuildBaseBlobs mints one base-rotation blob per recipient (CORD-06 §1):
// members get the 104-byte form, staff the 136-byte form that also carries
// new_control_root. A recipient listed in both receives only the staff form.
// to MUST be the split next-epoch access the refounder already holds. The
// refounder's NIP-44 runs through keyer, so an external signer works.
func BuildBaseBlobs(ctx context.Context, refounder nostr.Keyer, to Access, members, staff []nostr.PubKey) ([]WrappedBlob, error) {
	if err := to.Validate(); err != nil {
		return nil, fmt.Errorf("%w: target access: %w", ErrRefounding, err)
	}
	if to.Legacy || to.ControlRoot == nil || to.RootEpoch == 0 {
		return nil, fmt.Errorf("%w: target must be a split, staff-held next epoch", ErrRefounding)
	}
	if refounder == nil {
		return nil, fmt.Errorf("%w: invalid rotator", ErrRefounding)
	}
	if _, err := refounder.GetPublicKey(ctx); err != nil {
		return nil, fmt.Errorf("%w: rotator: %w", ErrRefounding, err)
	}
	staffSet := make(map[nostr.PubKey]struct{}, len(staff))
	for _, pk := range staff {
		if err := validateRecipient(pk); err != nil {
			return nil, err
		}
		staffSet[pk] = struct{}{}
	}
	blobs := make([]WrappedBlob, 0, len(members)+len(staff))
	seen := make(map[nostr.PubKey]struct{}, len(members)+len(staff))
	memberPlain := BaseMemberBlob{
		ScopeID:      BaseScopeID,
		Epoch:        to.RootEpoch,
		NewRoot:      to.CommunityRoot,
		NewControlPK: to.ControlPK,
	}
	for _, pk := range members {
		if err := validateRecipient(pk); err != nil {
			return nil, err
		}
		if _, ok := staffSet[pk]; ok {
			continue
		}
		if _, ok := seen[pk]; ok {
			continue
		}
		seen[pk] = struct{}{}
		blob, err := wrapBlob(ctx, memberPlain.encode(), refounder, pk)
		if err != nil {
			return nil, err
		}
		blobs = append(blobs, blob)
	}
	staffPlain := BaseStaffBlob{
		ScopeID:        BaseScopeID,
		Epoch:          to.RootEpoch,
		NewRoot:        to.CommunityRoot,
		NewControlPK:   to.ControlPK,
		NewControlRoot: *to.ControlRoot,
	}
	for _, pk := range staff {
		if _, ok := seen[pk]; ok {
			continue
		}
		seen[pk] = struct{}{}
		blob, err := wrapBlob(ctx, staffPlain.encode(), refounder, pk)
		if err != nil {
			return nil, err
		}
		blobs = append(blobs, blob)
	}
	if len(blobs) == 0 {
		return nil, fmt.Errorf("%w: no base rotation recipients", ErrRefounding)
	}
	return blobs, nil
}

// ChannelRekey rotates one private channel's key under the prior
// community_root (CORD-06 §3), delivering the fresh key to its remaining
// holders. Epoch is the channel's current epoch; the rotation targets
// Epoch+1. PrevKey is the key the rotator currently holds, for prevcommit.
type ChannelRekey struct {
	ID      [32]byte
	Epoch   uint64
	PrevKey [32]byte
	NewKey  [32]byte
	Members []nostr.PubKey
}

// Refounding assembles every stage of a whole-community rekey before the
// first publish (CORD-06 §3): the base rotation blobs, the compacted
// Control Plane heads, the relevant private channel rekeys, and the new
// epoch's Guestbook snapshot. Build returns a resumable publication that
// sequences them base -> compaction -> channels -> snapshot.
//
// The caller supplies the already-acquired state: a fully folded Control
// Plane (Heads), the solved recipient sets, freshly minted channel keys,
// and the rolled RootEpoch/CommunityRoot plus fresh ControlRoot on To. The
// folded Roster is required so Build enforces authority before assembling:
// the refounder must hold BAN (the owner does by definition) and strictly
// outrank every removed target, citing its Grant when not the owner
// (CORD-06 §3, CORD-04 §3/§5).
type Refounding struct {
	From      Access
	To        Access
	Refounder nostr.Keyer
	Roster    *Roster
	Members   []nostr.PubKey
	Staff     []nostr.PubKey
	Channels  []ChannelRekey
	Heads     []stream.Opened
	// Guestbook, when set, seeds To's Guestbook with the Complete
	// Memberlist minus Removed. SnapshotID identifies the shared chunk set.
	Guestbook  *GuestbookFold
	Removed    []nostr.PubKey
	SnapshotID [32]byte
	// Vac, when set, is cited on every rotation as the Grant it acts under.
	Vac *Vac
	// Sever marks the base rotation as a Severing Refounding (CORD-06 §3):
	// link creators should retire links minted before the new epoch.
	Sever     bool
	At        wire.Millis
	ChunkSize int
}

func (r Refounding) validate(ctx context.Context) error {
	if err := r.From.Validate(); err != nil {
		return fmt.Errorf("%w: from access: %w", ErrRefounding, err)
	}
	if err := r.To.Validate(); err != nil {
		return fmt.Errorf("%w: to access: %w", ErrRefounding, err)
	}
	if r.From.Identity != r.To.Identity {
		return fmt.Errorf("%w: identity must not change across a refounding", ErrRefounding)
	}
	if r.To.Legacy || r.To.ControlRoot == nil {
		return fmt.Errorf("%w: target must be a split epoch with a fresh control_root", ErrRefounding)
	}
	if r.From.ControlRoot == nil {
		return fmt.Errorf("%w: refounder must hold the prior control_root", ErrRefounding)
	}
	if r.To.RootEpoch != r.From.RootEpoch+1 || r.To.CommunityRoot == r.From.CommunityRoot {
		return fmt.Errorf("%w: target must be the next epoch over a rolled community_root", ErrRefounding)
	}
	if r.At < 0 {
		return fmt.Errorf("%w: refounding clock must not be negative", ErrRefounding)
	}
	if r.Refounder == nil {
		return fmt.Errorf("%w: invalid rotator", ErrRefounding)
	}
	if _, err := r.Refounder.GetPublicKey(ctx); err != nil {
		return fmt.Errorf("%w: rotator: %w", ErrRefounding, err)
	}
	if len(r.Heads) == 0 {
		return fmt.Errorf("%w: a refounding must compact the Control Plane", ErrRefounding)
	}
	if r.Guestbook != nil && r.SnapshotID == ([32]byte{}) {
		return fmt.Errorf("%w: a guestbook snapshot requires an id", ErrRefounding)
	}
	return r.Authorize(ctx, r.Roster)
}

// Authorize verifies the refounder may perform this refounding against a
// folded Roster: the Rotator must hold BAN (the owner holds every bit) and
// strictly outrank every removed target. A non-owner must also cite the
// Grant it acts under, and the citation must name the refounder's own Grant
// (CORD-06 §3, CORD-04 §3/§5). Channel rekeys inside a refounding ride the
// same BAN authority. The roster must be rooted at the community's owner and
// belong to the same community_id.
func (r Refounding) Authorize(ctx context.Context, roster *Roster) error {
	if roster == nil {
		return fmt.Errorf("%w: a refounding requires a folded roster", ErrRefounding)
	}
	if roster.communityID != r.From.Identity.ID || roster.owner != r.From.Identity.Owner {
		return fmt.Errorf("%w: roster does not belong to this community", ErrRefounding)
	}
	if r.Refounder == nil {
		return fmt.Errorf("%w: invalid rotator", ErrRefounding)
	}
	actor, err := r.Refounder.GetPublicKey(ctx)
	if err != nil {
		return fmt.Errorf("%w: rotator: %w", ErrRefounding, err)
	}
	position, permissions := roster.Rank(actor)
	if position == ^uint32(0) || permissions&PermBan != PermBan {
		return fmt.Errorf("%w: refounder does not hold BAN", ErrRefounding)
	}
	if actor != roster.owner {
		if r.Vac == nil {
			return fmt.Errorf("%w: a non-owner refounder must cite its Grant", ErrRefounding)
		}
		if r.Vac.GrantEID != grantLocator(roster.communityID, actor) {
			return fmt.Errorf("%w: citation does not name the refounder's Grant", ErrRefounding)
		}
	}
	for _, target := range r.Removed {
		if !roster.CanAct(actor, target, PermBan) {
			return fmt.Errorf("%w: refounder does not strictly outrank %s", ErrRefounding, target.Hex())
		}
	}
	return nil
}

// Build renders the four publication batches without publishing anything.
func (r Refounding) Build(ctx context.Context) (*RefoundingPublication, error) {
	if err := r.validate(ctx); err != nil {
		return nil, err
	}
	rotator, err := r.Refounder.GetPublicKey(ctx)
	if err != nil {
		return nil, err
	}
	createdAt := nostr.Timestamp(r.At / 1000)
	base, err := r.buildBase(ctx, rotator, createdAt)
	if err != nil {
		return nil, err
	}
	compaction, err := r.buildCompaction()
	if err != nil {
		return nil, err
	}
	channels, err := r.buildChannelRekeys(ctx, createdAt)
	if err != nil {
		return nil, err
	}
	snapshots, err := r.buildSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	return NewRefoundingPublication(base, compaction, channels, snapshots)
}

// buildBase delivers the rolled root and fresh control pair to every member
// (and the secret root to staff) via one chunked 3303 rotation (CORD-06 §1).
func (r Refounding) buildBase(ctx context.Context, rotator nostr.PubKey, createdAt nostr.Timestamp) ([]nostr.Event, error) {
	blobs, err := BuildBaseBlobs(ctx, r.Refounder, r.To, r.Members, r.Staff)
	if err != nil {
		return nil, err
	}
	chunks, err := RekeyRumor{
		Rotator:   rotator,
		ScopeID:   BaseScopeID,
		NewEpoch:  r.To.RootEpoch,
		PrevEpoch: r.From.RootEpoch,
		PrevKey:   r.From.CommunityRoot,
		Blobs:     blobs,
		ChunkSize: r.ChunkSize,
		Vac:       r.Vac,
		Sever:     r.Sever,
	}.Build(createdAt)
	if err != nil {
		return nil, err
	}
	keys, err := baseRekeyKeys(r.From.CommunityRoot, r.From.Identity.ID, r.To.RootEpoch)
	if err != nil {
		return nil, err
	}
	return wrapRekeyChunks(ctx, chunks, r.Refounder, keys)
}

// buildCompaction re-wraps the opened Control Plane heads into the new epoch
// so authors' signatures survive (CORD-06 §3).
func (r Refounding) buildCompaction() ([]nostr.Event, error) {
	from, err := NewControlPlaneView(r.From, r.From.RootEpoch)
	if err != nil {
		return nil, err
	}
	to, err := NewControlPlaneView(r.To, r.To.RootEpoch)
	if err != nil {
		return nil, err
	}
	return Compaction{From: from, To: to}.Compact(r.Heads)
}

// BuildChannelRekey assembles the wraps that rotate one private channel's key
// under the prior community root, delivering the fresh key to ch.Members
// (CORD-06 §3). The caller publishes them. A Refounding applies it to every
// private channel; a standalone rotation applies it to one.
func BuildChannelRekey(ctx context.Context, rotator nostr.Keyer, priorRoot [32]byte, ch ChannelRekey, at nostr.Timestamp, chunkSize int, vac *Vac) ([]nostr.Event, error) {
	if len(ch.Members) == 0 {
		return nil, nil
	}
	rotatorPK, err := rotator.GetPublicKey(ctx)
	if err != nil {
		return nil, err
	}
	newEpoch := ch.Epoch + 1
	blobs := make([]WrappedBlob, 0, len(ch.Members))
	seen := make(map[nostr.PubKey]struct{}, len(ch.Members))
	plain := ChannelBlob{ScopeID: ch.ID, Epoch: newEpoch, NewKey: ch.NewKey}.encode()
	for _, pk := range ch.Members {
		if err := validateRecipient(pk); err != nil {
			return nil, err
		}
		if _, ok := seen[pk]; ok {
			continue
		}
		seen[pk] = struct{}{}
		blob, err := wrapBlob(ctx, plain, rotator, pk)
		if err != nil {
			return nil, err
		}
		blobs = append(blobs, blob)
	}
	chunks, err := RekeyRumor{
		Rotator:   rotatorPK,
		ScopeID:   ch.ID,
		NewEpoch:  newEpoch,
		PrevEpoch: ch.Epoch,
		PrevKey:   ch.PrevKey,
		Blobs:     blobs,
		ChunkSize: chunkSize,
		Vac:       vac,
	}.Build(at)
	if err != nil {
		return nil, err
	}
	keys, err := channelRekeyKeys(priorRoot, ch.ID, newEpoch)
	if err != nil {
		return nil, err
	}
	return wrapRekeyChunks(ctx, chunks, rotator, keys)
}

// buildChannelRekeys rotates each listed private channel, sealed under the
// prior community_root so a losing base branch can still open it (CORD-06 §3).
func (r Refounding) buildChannelRekeys(ctx context.Context, createdAt nostr.Timestamp) ([]nostr.Event, error) {
	var wraps []nostr.Event
	for _, ch := range r.Channels {
		channelWraps, err := BuildChannelRekey(ctx, r.Refounder, r.From.CommunityRoot, ch, createdAt, r.ChunkSize, r.Vac)
		if err != nil {
			return nil, err
		}
		wraps = append(wraps, channelWraps...)
	}
	return wraps, nil
}

// buildSnapshot seeds the new epoch's Guestbook (CORD-02 §5). It is the
// best-effort final step; a refounding succeeds without it.
func (r Refounding) buildSnapshot(ctx context.Context) ([]nostr.Event, error) {
	if r.Guestbook == nil {
		return nil, nil
	}
	return GuestbookSnapshot{
		From:      r.From,
		To:        r.To,
		Refounder: r.Refounder,
		ID:        r.SnapshotID,
	}.Build(ctx, r.Guestbook, r.Removed, r.At)
}

// BaseRotation is one refounder's candidate base rotation at an epoch, as
// observed from a delivered 3303 base rekey (CORD-06 §3). NewRoot is the
// ranked key; the control pair rides the winner's blobs, never compared.
type BaseRotation struct {
	Rotator      nostr.PubKey
	PrevEpoch    uint64
	PrevCommit   [32]byte
	NewEpoch     uint64
	NewRoot      [32]byte
	NewControlPK nostr.PubKey
}

// SelectBaseRotation returns the winning candidate among rotations sharing
// one continuity point and target epoch: the lexicographically lowest new
// base key (CORD-06 §3). Candidates at different continuity points or
// epochs are not comparable and are rejected.
func SelectBaseRotation(candidates []BaseRotation) (BaseRotation, error) {
	if len(candidates) == 0 {
		return BaseRotation{}, fmt.Errorf("%w: no base rotation candidates", ErrRefounding)
	}
	winner := candidates[0]
	for _, c := range candidates[1:] {
		if c.PrevEpoch != winner.PrevEpoch || c.PrevCommit != winner.PrevCommit || c.NewEpoch != winner.NewEpoch {
			return BaseRotation{}, fmt.Errorf("%w: candidates are not at one continuity point", ErrRefounding)
		}
		if bytes.Compare(c.NewRoot[:], winner.NewRoot[:]) < 0 {
			winner = c
		}
	}
	return winner, nil
}

// ShouldAdoptBaseRotation reports whether a member holding heldEpoch/heldRoot
// should converge on cand. A strictly higher epoch always advances; a
// same-epoch race heals only to a strictly lower new base key; a lower epoch
// never overrides. The same-epoch heal is down-only, so a flaky fetch that
// returns only the higher sibling can never re-fork a settled epoch
// (CORD-06 §3).
func ShouldAdoptBaseRotation(heldEpoch uint64, heldRoot [32]byte, cand BaseRotation) bool {
	switch {
	case cand.NewEpoch > heldEpoch:
		return true
	case cand.NewEpoch == heldEpoch:
		return bytes.Compare(cand.NewRoot[:], heldRoot[:]) < 0
	default:
		return false
	}
}

// ChannelRotation publishes a standalone Channel rekey, as used when a
// Public Channel is made Private (CORD-03 §2). The rotation is sealed and
// addressed under the PRIOR community_root at the new channel epoch, so a
// reader holding only the root can adopt it; its prevcommit extends the
// public era's root key (the conversion exception in CORD-06 §2).
type ChannelRotation struct {
	PriorRoot [32]byte
	ChannelID [32]byte
	PrevEpoch uint64 // the root epoch of the public era
	NewEpoch  uint64
	NewKey    [32]byte
	Rotator   nostr.Keyer
	Members   []nostr.PubKey
	Vac       *Vac
	At        nostr.Timestamp
}

// Build renders the wrapped rotation chunks.
func (r ChannelRotation) Build(ctx context.Context) ([]nostr.Event, error) {
	if len(r.Members) == 0 || r.NewEpoch == 0 {
		return nil, errors.New("community: channel rotation needs recipients and an epoch")
	}
	rotator, err := r.Rotator.GetPublicKey(ctx)
	if err != nil {
		return nil, err
	}
	blobs := make([]WrappedBlob, 0, len(r.Members))
	for _, member := range r.Members {
		blob, err := wrapBlob(ctx, channelBlob(r.ChannelID, r.NewEpoch, r.NewKey), r.Rotator, member)
		if err != nil {
			return nil, err
		}
		blobs = append(blobs, blob)
	}
	chunks, err := (RekeyRumor{
		Rotator: rotator, ScopeID: r.ChannelID,
		NewEpoch: r.NewEpoch, PrevEpoch: r.PrevEpoch,
		PrevKey: r.PriorRoot, Blobs: blobs, Vac: r.Vac,
	}).Build(r.At)
	if err != nil {
		return nil, err
	}
	keys, err := channelRekeyKeys(r.PriorRoot, r.ChannelID, r.NewEpoch)
	if err != nil {
		return nil, err
	}
	return wrapRekeyChunks(ctx, chunks, r.Rotator, keys)
}

func channelBlob(channelID [32]byte, epoch uint64, key [32]byte) []byte {
	plain := make([]byte, 0, BlobChannelSize)
	plain = append(plain, channelID[:]...)
	var eb [8]byte
	binary.BigEndian.PutUint64(eb[:], epoch)
	plain = append(plain, eb[:]...)
	plain = append(plain, key[:]...)
	return plain
}
