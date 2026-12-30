package client

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// RefoundOptions tunes a refounding (CORD-06 §3).
type RefoundOptions struct {
	// Removed are the members to cut off; every other survivor receives the
	// new root.
	Removed []nostr.PubKey
	// Members and Staff override the recipient sets derived from the folded
	// state (useful for testing or partial folds). Members is the survivor
	// recipient set; Staff receive the new control_root.
	Members []nostr.PubKey
	Staff   []nostr.PubKey
	// At is the refounding clock in unix milliseconds.
	At wire.Millis
	// ChunkSize caps blobs per 3303 rumor (0 uses the protocol default).
	ChunkSize int
	// Sever marks this Refounding as a containment: every link creator should
	// retire public links minted before the new epoch (CORD-06 §3).
	Sever bool
}

// Refound performs a whole-community rekey: it rolls the community_root and
// control_root to the next epoch, delivers the new material to every
// survivor, compacts the Control Plane into the new epoch, rotates every
// held private channel, and seeds the new Guestbook. Only a split,
// staff-held access may refound (CORD-06 §3).
//
// On success the session adopts the new epoch locally and resets its folded
// state, which the compacted Control Plane and Guestbook snapshot refill.
func (s *Session) Refound(ctx context.Context, opts RefoundOptions) (community.Access, error) {
	if s.access.Legacy || s.access.ControlRoot == nil {
		return community.Access{}, ErrNotStaff
	}
	author, err := s.authorKeyer()
	if err != nil {
		return community.Access{}, err
	}
	to, err := community.RollAccess(s.access)
	if err != nil {
		return community.Access{}, err
	}
	heads, err := s.controlHeads(ctx)
	if err != nil {
		return community.Access{}, err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return community.Access{}, ErrClosed
	}
	members := opts.Members
	if members == nil {
		members = s.state.Guest.Memberlist()
	}
	members = excludePubKeys(members, opts.Removed)
	if !containsPubKey(members, s.account) {
		// The refounder is always a recipient; a one-person community still
		// produces a valid (self-addressed) rotation.
		members = append(members, s.account)
	}
	staff := opts.Staff
	if staff == nil {
		staff = s.staffLocked(members)
	}
	vac := s.controlVac()
	guestbook := s.state.Guest
	roster := s.state.Roster
	updates := map[[32]byte]community.Channel{}
	var channels []community.ChannelRekey
	for _, ch := range s.channelsLocked() {
		if !ch.Private || ch.Key == nil {
			continue
		}
		newKey, err := community.NewChannelKey()
		if err != nil {
			s.mu.Unlock()
			return community.Access{}, err
		}
		// A private channel's key is its read capability (CORD-03 §2), so a
		// refounding hands the next key only to survivors who may view the
		// channel (CORD-06 §3). A legacy community has no per-channel standing,
		// so there its keys follow the survivor set, the only rule it has.
		recipients := members
		if s.state.Roster.RolesV2Active() {
			recipients = s.channelViewersLocked(members, ch.ID)
		}
		channels = append(channels, community.ChannelRekey{
			ID: ch.ID, Epoch: ch.Epoch, PrevKey: *ch.Key, NewKey: newKey, Members: recipients,
		})
		updated := ch
		updated.Key = &newKey
		updated.Epoch = ch.Epoch + 1
		updates[ch.ID] = updated
	}
	s.mu.Unlock()

	snapshotID, err := randomID()
	if err != nil {
		return community.Access{}, err
	}
	publication, err := community.Refounding{
		From:       s.access,
		To:         to,
		Refounder:  author,
		Roster:     roster,
		Members:    members,
		Staff:      staff,
		Channels:   channels,
		Heads:      heads,
		Guestbook:  guestbook,
		Removed:    opts.Removed,
		SnapshotID: snapshotID,
		Vac:        vac,
		At:         opts.At,
		ChunkSize:  opts.ChunkSize,
		Sever:      opts.Sever,
	}.Build(ctx)
	if err != nil {
		return community.Access{}, err
	}
	result, err := publication.Publish(ctx, func(c context.Context, ev nostr.Event) error {
		return s.client.publishEvent(c, s.relays, ev)
	})
	if err != nil {
		return community.Access{}, err
	}
	if result.SnapshotError != nil {
		s.emitError("refounding snapshot", result.SnapshotError)
	}
	if !result.Complete {
		return community.Access{}, errors.New("client: refounding publication incomplete")
	}
	// Snapshot the account's Registry head before the fold resets to the new
	// epoch: a severing rotation must extend that chain (CORD-05 §5).
	registryVersion, registryPrev, hadRegistry := s.inviteRegistryHead()
	if err := s.adoptAccess(to, updates); err != nil {
		return community.Access{}, err
	}
	// The refounder knows the exact rotation time.
	s.mu.Lock()
	s.epochAt = opts.At
	s.mu.Unlock()
	s.client.bus.Publish(RefoundedEvent{
		Community: s.communityID,
		Epoch:     to.RootEpoch,
		Removed:   opts.Removed,
		Sever:     opts.Sever,
	})
	if opts.Sever {
		// CORD-06 §3: the refounder is a link creator too, so it retires its
		// own pre-sever links just like a member adopting the rotation does.
		s.retireLinksOnSever(ctx, to.RootEpoch, registryVersion, registryPrev, hadRegistry)
	}
	return to, nil
}

// AdoptChannelRekeys fetches the next epoch's rotation for every held private
// channel and installs the fresh key (CORD-06 §3). A channel rekey is sealed
// under the prior community_root, so this must run before AdoptBaseRekey
// advances the root; after a base rotation has landed it transparently uses the
// retained prior root. It returns the number of channels advanced.
func (s *Session) AdoptChannelRekeys(ctx context.Context) (int, error) {
	if s.client.cfg.Pool == nil {
		return 0, ErrNoPool
	}
	root := s.channelRekeyRoot()
	advanced := 0
	for _, ch := range s.Channels() {
		if !ch.Private || ch.Key == nil {
			continue
		}
		ok, err := s.adoptChannelRekey(ctx, ch, root)
		if err != nil {
			return advanced, err
		}
		if ok {
			advanced++
		}
	}
	return advanced, nil
}

// adoptChannelRekey adopts one private Channel's next rotation. The root is
// passed explicitly because a base rotation may already have advanced the
// session past the root the rekey was sealed under. A wrap whose scope, epoch,
// or prior-key commitment does not match this Channel is skipped: other
// channels are independent and a single bad wrap must not strand the rest.
func (s *Session) adoptChannelRekey(ctx context.Context, ch community.Channel, priorRoot [32]byte) (bool, error) {
	if s.client.cfg.Pool == nil {
		return false, ErrNoPool
	}
	holder, err := s.authorKeyer()
	if err != nil {
		return false, err
	}
	newEpoch := ch.Epoch + 1
	keys, err := community.ChannelRekeyReadView(priorRoot, ch.ID, newEpoch)
	if err != nil {
		return false, err
	}
	log.Printf("concord: channel rekey scan community=%x channel=%x epoch=%d->%d prior_root=%s stream=%s",
		s.communityID, ch.ID, ch.Epoch, newEpoch, hex.EncodeToString(priorRoot[:4]), keys.PublicKey.Hex())
	filter := nostr.Filter{Kinds: []nostr.Kind{nostr.KindGiftWrap}, Authors: []nostr.PubKey{keys.PublicKey}}
	results := s.client.cfg.Pool.FetchMany(ctx, s.relays, filter, nostr.SubscriptionOptions{})
	for result := range results {
		opened, err := stream.OpenEvent(result.Event, keys)
		if err != nil {
			continue
		}
		header, _, err := community.ParseRekeyRumor(opened.Rumor)
		if err != nil || header.ScopeID != ch.ID || header.NewEpoch != newEpoch || header.PrevEpoch != ch.Epoch {
			log.Printf("concord: channel rekey wrap skipped community=%x channel=%x scope=%x epoch=%d->%d want=%d->%d parse_err=%v",
				s.communityID, ch.ID, header.ScopeID, header.PrevEpoch, header.NewEpoch, ch.Epoch, newEpoch, err)
			continue
		}
		if header.PrevCommit != community.EpochKeyCommitment(ch.Epoch, *ch.Key) {
			log.Printf("concord: channel rekey prevcommit mismatch community=%x channel=%x epoch=%d", s.communityID, ch.ID, newEpoch)
			continue
		}
		plain, err := community.OpenBlob(ctx, opened.Rumor, holder, opened.Rumor.PubKey, ch.ID, newEpoch, s.communityID)
		if err != nil {
			continue
		}
		blob, err := community.ParseChannelBlob(plain)
		if err != nil || blob.ScopeID != ch.ID {
			continue
		}
		updated := ch
		newKey := blob.NewKey
		updated.Key = &newKey
		updated.Epoch = newEpoch
		if err := s.AddChannel(updated); err != nil {
			return false, err
		}
		s.state.PrivateEpoch[ch.ID] = newEpoch
		if err := s.resealChannelAfterRekey(ctx, ch, updated, s.client.Now()); err != nil {
			s.emitError("channel-reseal", err)
		}
		log.Printf("concord: channel rekey adopted community=%x channel=%x epoch=%d old_key=%s new_key=%s",
			s.communityID, ch.ID, newEpoch, diagKeyPrefix(ch.Key), diagKeyPrefix(updated.Key))
		return true, nil
	}
	return false, nil
}

// AdoptBaseRekey fetches the next epoch's base rotation and, when it carries
// a blob for this account, adopts the new community_root/control material
// (CORD-06 §2–3). It returns true when the session advanced.
func (s *Session) AdoptBaseRekey(ctx context.Context) (bool, error) {
	if s.client.cfg.Pool == nil {
		return false, ErrNoPool
	}
	newEpoch := s.access.RootEpoch + 1
	keys, err := community.BaseRekeyReadView(s.access.CommunityRoot, s.communityID, newEpoch)
	if err != nil {
		return false, err
	}
	filter := nostr.Filter{Kinds: []nostr.Kind{nostr.KindGiftWrap}, Authors: []nostr.PubKey{keys.PublicKey}}
	results := s.client.cfg.Pool.FetchMany(ctx, s.relays, filter, nostr.SubscriptionOptions{})
	for result := range results {
		opened, err := stream.OpenEvent(result.Event, keys)
		if err != nil {
			continue
		}
		adopted, err := s.adoptBaseRekeyOpened(ctx, opened)
		if err != nil {
			return false, err
		}
		if adopted {
			return true, nil
		}
	}
	return false, nil
}

// epochCatchUpLimit bounds how many base rotations one catch-up follows. A
// device that was away through several refoundings walks them in one pass; the
// cap keeps a hostile relay chain from making a single open loop forever.
const epochCatchUpLimit = 32

// rekeyCatchUpInterval bounds how often a session probes relays for rotations
// it missed while closed. One probe is a one-shot fetch per private channel
// plus the next base rotation, and a frontend that opens channels back to back
// must not pay for it on every call. Rotations published while the session runs
// arrive on the live Run subscription instead.
const rekeyCatchUpInterval = 30 * time.Second

// rekeyCatchUpTimeout bounds one probe so a slow relay cannot hold a live Run
// subscription or a channel catch-up hostage.
const rekeyCatchUpTimeout = 6 * time.Second

// AdoptPendingRekeys advances the session through every channel and base
// rotation it missed, returning how many base epochs it adopted (CORD-06
// §2-3). Adopting a rotation is the only way to read the state and messages
// wrapped under the new community_root.
//
// Live subscriptions replay only wraps newer than the session start, and a
// sync pass deliberately skips the rotation watch scopes, so a client that was
// closed across a refounding stayed on the outgoing root indefinitely: old
// history remained readable while every new edition and post was invisible.
// This walk is what closes that gap on a cold start.
//
// Each step adopts channel rotations before the base rotation, because a
// channel rekey is sealed under the root it rotates away from. The final step
// (no next base rotation) still covers standalone channel rotations.
func (s *Session) AdoptPendingRekeys(ctx context.Context) (int, error) {
	if s.client.cfg.Pool == nil {
		return 0, ErrNoPool
	}
	advanced := 0
	for step := 0; step < epochCatchUpLimit; step++ {
		if err := ctx.Err(); err != nil {
			return advanced, err
		}
		// A channel rekey is sealed under the prior root, so it must land
		// before AdoptBaseRekey moves the session past that root.
		if _, err := s.AdoptChannelRekeys(ctx); err != nil {
			return advanced, err
		}
		adopted, err := s.AdoptBaseRekey(ctx)
		if err != nil {
			return advanced, err
		}
		if !adopted {
			return advanced, nil
		}
		advanced++
	}
	return advanced, nil
}

// catchUpRekeys runs AdoptPendingRekeys at most once per interval and reports
// how many base epochs it adopted. Errors are announced, not returned to the
// caller's flow: a session stuck on an outgoing root still reads its history,
// and a relay hiccup must not fail a channel open or the live loop. Callers
// must not hold s.mu.
func (s *Session) catchUpRekeys(parent context.Context) (int, error) {
	if s.client.cfg.Pool == nil || parent.Err() != nil {
		return 0, nil
	}
	s.rekeyMu.Lock()
	defer s.rekeyMu.Unlock()
	now := s.client.Now()
	if s.rekeysCheckedAt != 0 && now-s.rekeysCheckedAt < wire.Millis(rekeyCatchUpInterval/time.Millisecond) {
		return 0, nil
	}
	s.rekeysCheckedAt = now
	ctx, cancel := context.WithTimeout(parent, rekeyCatchUpTimeout)
	defer cancel()
	advanced, err := s.AdoptPendingRekeys(ctx)
	if advanced > 0 {
		// The adoption reset the fold; Run refills it before subscribing so
		// the current epoch's roles, metadata and channels are present.
		s.rekeysAdopted = true
	}
	if err != nil {
		if parent.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
			s.emitError("epoch-catchup", err)
		}
		return advanced, err
	}
	return advanced, nil
}

// takeRekeyAdoption reports whether a catch-up advanced the epoch since the
// last call, clearing the flag. Run uses it to refill the fold that adopting a
// rotation reset, even when another caller (a channel catch-up) performed the
// adoption first.
func (s *Session) takeRekeyAdoption() bool {
	s.rekeyMu.Lock()
	defer s.rekeyMu.Unlock()
	adopted := s.rekeysAdopted
	s.rekeysAdopted = false
	return adopted
}

// adoptBaseRekeyOpened verifies one opened base-rotation rumor and adopts it
// when it is the next epoch over the held root and targets this account.
func (s *Session) adoptBaseRekeyOpened(ctx context.Context, opened stream.Opened) (bool, error) {
	header, _, err := community.ParseRekeyRumor(opened.Rumor)
	if err != nil {
		return false, nil
	}
	if header.ScopeID != community.BaseScopeID ||
		header.NewEpoch != s.access.RootEpoch+1 ||
		header.PrevEpoch != s.access.RootEpoch {
		return false, nil
	}
	if header.PrevCommit != community.EpochKeyCommitment(s.access.RootEpoch, s.access.CommunityRoot) {
		return false, nil
	}
	holder, err := s.authorKeyer()
	if err != nil {
		return false, err
	}
	plain, err := community.OpenBlob(ctx, opened.Rumor, holder, opened.Rumor.PubKey, community.BaseScopeID, header.NewEpoch, s.communityID)
	if err != nil {
		return false, nil
	}
	var (
		newRoot        [32]byte
		newControlPK   nostr.PubKey
		newControlRoot *[32]byte
	)
	switch len(plain) {
	case community.BlobBaseMemberSize:
		blob, err := community.ParseBaseMemberBlob(plain)
		if err != nil {
			return false, nil
		}
		newRoot, newControlPK = blob.NewRoot, blob.NewControlPK
	case community.BlobBaseStaffSize:
		blob, err := community.ParseBaseStaffBlob(plain)
		if err != nil {
			return false, nil
		}
		newRoot, newControlPK = blob.NewRoot, blob.NewControlPK
		root := blob.NewControlRoot
		newControlRoot = &root
	default:
		return false, nil
	}
	candidate := community.BaseRotation{
		Rotator:      opened.Rumor.PubKey,
		PrevEpoch:    header.PrevEpoch,
		PrevCommit:   header.PrevCommit,
		NewEpoch:     header.NewEpoch,
		NewRoot:      newRoot,
		NewControlPK: newControlPK,
	}
	if !community.ShouldAdoptBaseRotation(s.access.RootEpoch, s.access.CommunityRoot, candidate) {
		return false, nil
	}
	to := s.access
	to.CommunityRoot = newRoot
	to.RootEpoch = header.NewEpoch
	to.ControlPK = newControlPK
	to.ControlRoot = newControlRoot
	// A member view rebuilt from a Community List is flagged Legacy when the
	// list snapshot omits control_pk. A split rotation supplies that key, so
	// the candidate is a split access; validating it with Legacy still set
	// rejects it and strands the member on the outgoing root forever.
	if to.Legacy && newControlPK != (nostr.PubKey{}) {
		to.Legacy = false
	}
	// The fold is about to reset, so snapshot this account's Registry head to
	// extend it if the rotation turns out to be a severing one.
	registryVersion, registryPrev, hadRegistry := s.inviteRegistryHead()
	if err := s.adoptAccess(to, nil); err != nil {
		return false, err
	}
	// Record the rotation boundary for a timeline's "KEY ROTATED" mark.
	if at, err := wire.ParseMS(opened.Rumor); err == nil {
		s.mu.Lock()
		s.epochAt = at
		s.mu.Unlock()
	}
	sever := header.Sever && header.ScopeID == community.BaseScopeID
	s.client.bus.Publish(RefoundedEvent{
		Community: s.communityID, Epoch: header.NewEpoch, Sever: sever,
	})
	if sever {
		// CORD-06 §3: retire this account's pre-sever public links and never
		// refresh them into the new epoch. Links at the new epoch stand.
		s.retireLinksOnSever(ctx, header.NewEpoch, registryVersion, registryPrev, hadRegistry)
	}
	return true, nil
}

// retireLinksOnSever tombstones this account's pre-sever public links, never
// refreshes them into the new epoch, and drops the retired signers from the
// account's Registry (CORD-06 §3, CORD-05 §5). Both the refounder and a member
// adopting the rotation run it, so no creator keeps a live link that should
// have died with the containment.
//
// version/prev are the Registry head captured before adoptAccess reset the
// fold: a compaction carries the registry chain into the new epoch unchanged,
// so the new edition must extend it instead of restarting at version 1.
func (s *Session) retireLinksOnSever(ctx context.Context, newEpoch, version uint64, prev *[32]byte, hadHead bool) {
	at := s.client.Now()
	list, err := s.client.LoadInviteList(ctx, s.account)
	if err != nil {
		s.emitError("sever-list", err)
		return
	}
	updated, revocations, err := RetireLinksOnSever(ctx, list, s.communityID, newEpoch, at)
	if err != nil {
		s.emitError("sever-list", err)
		return
	}
	for _, ev := range revocations {
		if err := s.client.publishEvent(ctx, s.relays, ev); err != nil {
			s.emitError("sever-link", err)
		}
	}
	// Retired links should not linger in Discover either. Best effort and
	// only when this account could have published listings.
	if len(revocations) > 0 && s.client.cfg.Pool != nil && len(s.client.cfg.Relays) > 0 {
		signers := make([]nostr.PubKey, 0, len(revocations))
		for _, ev := range revocations {
			signers = append(signers, ev.PubKey)
		}
		if _, err := s.client.RemoveDiscoverListingsForLinks(ctx, s.account, signers, at); err != nil {
			s.emitError("discover-unlist", err)
		}
	}
	if err := s.client.SaveInviteList(ctx, s.account, updated); err != nil {
		s.emitError("sever-list", err)
		return
	}
	if !hadHead {
		return
	}
	// The Registry is the Community's Public/Private source of truth, so a
	// retired link left in it keeps the Community reading as Public.
	links := make([]nostr.PubKey, 0, len(updated.Entries))
	for _, entry := range updated.Entries {
		if entry.CommunityID == s.communityID {
			links = append(links, entry.SignerSK.Public())
		}
	}
	s.mu.Lock()
	vac := s.controlVac()
	s.mu.Unlock()
	ts := nostr.Timestamp(int64(at) / 1000)
	if err := s.publishInviteRegistry(ctx, links, version+1, prev, vac, ts); err != nil {
		s.emitError("sever-registry", err)
	}
}

// adoptAccess installs new epoch access (and any rotated channel keys),
// resets the folded state, and persists. The caller does not hold s.mu.
func (s *Session) adoptAccess(to community.Access, channels map[[32]byte]community.Channel) error {
	state, err := community.NewState(to, s.client.Now())
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	// Retain every channel's outgoing Chat Plane scope before the epoch
	// advances, so history stored under the previous access stays readable.
	oldAccess := s.access
	for id, ch := range s.channels {
		if sc, ok := chatScopeForChannel(oldAccess, ch); ok {
			s.rememberChatScopeLocked(id, sc)
		}
	}
	// A Community List or invite bundle can still describe a now-public Channel
	// as private with an obsolete key. The Control Plane owns visibility, but
	// the new epoch's compacted editions may not be folded yet when the rotation
	// lands. Carry the already-folded public definitions across the state reset
	// so adoptPublicChannels can drop such keys immediately instead of leaving
	// the Channel on the wrong Chat Plane until a later fold.
	for id, meta := range s.state.Channel {
		if meta.Deleted || meta.Private {
			continue
		}
		state.Channel[id] = community.ChannelMetadata{
			ChannelID: id, Name: meta.Name, Private: false,
			Custom: meta.Custom, Extra: meta.Extra, Creator: meta.Creator,
		}
	}
	if to.RootEpoch > oldAccess.RootEpoch {
		prior := oldAccess
		s.priorAccess = &prior
	}
	s.access = to
	for id, ch := range channels {
		s.channels[id] = ch
	}
	s.state = state
	s.editions = map[[32]byte]map[uint64][]nostr.Event{}
	s.seen = map[nostr.ID]struct{}{}
	// The epoch changed, so the folded-event and derived-scope caches are
	// stale: clear them so the new epoch's history is folded from scratch and
	// chat keys are re-derived from the new access.
	s.folded = map[nostr.ID]struct{}{}
	s.chatScopes = map[[32]byte]planeScope{}
	// The new epoch's roster/guestbook replace the old state, so the grouped
	// member order must be rebuilt; channel rekeys also move the chat plane, so
	// the cached latest-message watermarks are stale and the persisted state
	// must be folded again (Load).
	s.groupedMembers = nil
	s.latest = map[[32]byte]latestMessage{}
	s.loaded = false
	s.dissolved = false
	// A new epoch: its rotation time is unknown until a base rekey, a Guestbook
	// snapshot, or a local Refound records it.
	s.epochAt = 0
	s.mu.Unlock()
	// Reconcile the carried-over public definitions before the new epoch's
	// Control Plane has been folded; the per-channel Chat Plane scopes and
	// watermarks must be rebuilt on the new root right away.
	if err := s.adoptPublicChannels(); err != nil {
		return err
	}
	return s.client.persistSession(context.Background(), s)
}

// controlHeads gathers the highest accepted edition per entity from the
// stored Control Plane wraps, as opened plaintext seals, so a compaction can
// re-wrap them into the next epoch. It reads the store directly rather than
// the live fold, so a freshly restored session can still refound.
func (s *Session) controlHeads(ctx context.Context) ([]stream.Opened, error) {
	if s.client.cfg.Store == nil {
		return nil, ErrNoStore
	}
	ctrl, err := controlKeys(s.access)
	if err != nil {
		return nil, err
	}
	type head struct {
		opened  stream.Opened
		version uint64
	}
	heads := map[[32]byte]head{}
	// Streamed: only the per-entity heads are kept, so the read never holds
	// the whole Control Plane scope at once.
	sc := planeScope{address: ctrl.Address}
	if err := s.streamStoredOpened(ctx, sc, store.Query{}, func(ev store.OpenedEvent) error {
		opened, err := stream.OpenEvent(ev.Event, ctrl.ReadView())
		if err != nil {
			return nil
		}
		edition, _, err := community.VerifyEdition(opened.Rumor)
		if err != nil {
			return nil
		}
		if existing, ok := heads[edition.EID]; !ok || edition.Version > existing.version {
			heads[edition.EID] = head{opened: opened, version: edition.Version}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	out := make([]stream.Opened, 0, len(heads))
	for _, h := range heads {
		out = append(out, h.opened)
	}
	return out, nil
}

// channelViewersLocked returns the survivors who may view channelID under the
// forced-private rules, always including the refounder and the owner: the
// rotator must keep the key it just minted. Callers hold s.mu.
func (s *Session) channelViewersLocked(members []nostr.PubKey, channelID [32]byte) []nostr.PubKey {
	out := make([]nostr.PubKey, 0, len(members)+1)
	seen := make(map[nostr.PubKey]struct{}, len(members)+1)
	add := func(pk nostr.PubKey) {
		if pk == nostr.ZeroPK {
			return
		}
		if _, ok := seen[pk]; ok {
			return
		}
		seen[pk] = struct{}{}
		out = append(out, pk)
	}
	add(s.account)
	add(s.access.Identity.Owner)
	for _, member := range members {
		if s.state.WouldViewPrivate(member, channelID) {
			add(member)
		}
	}
	return out
}

// staffLocked returns the staff recipients among members: the owner and any
// member holding a Control-writing bit. Callers hold s.mu.
func (s *Session) staffLocked(members []nostr.PubKey) []nostr.PubKey {
	var staff []nostr.PubKey
	seen := map[nostr.PubKey]struct{}{}
	add := func(pk nostr.PubKey) {
		if _, ok := seen[pk]; ok {
			return
		}
		seen[pk] = struct{}{}
		staff = append(staff, pk)
	}
	add(s.access.Identity.Owner)
	for _, pk := range members {
		if pk == s.access.Identity.Owner {
			continue
		}
		if _, perms := s.state.Roster.Rank(pk); perms&community.StaffBits != 0 {
			add(pk)
		}
	}
	return staff
}

func excludePubKeys(members, removed []nostr.PubKey) []nostr.PubKey {
	if len(removed) == 0 {
		return members
	}
	cut := map[nostr.PubKey]struct{}{}
	for _, pk := range removed {
		cut[pk] = struct{}{}
	}
	out := make([]nostr.PubKey, 0, len(members))
	for _, pk := range members {
		if _, skip := cut[pk]; skip {
			continue
		}
		out = append(out, pk)
	}
	return out
}

func containsPubKey(haystack []nostr.PubKey, needle nostr.PubKey) bool {
	for _, pk := range haystack {
		if pk == needle {
			return true
		}
	}
	return false
}

func randomID() ([32]byte, error) {
	var out [32]byte
	if _, err := rand.Read(out[:]); err != nil {
		return out, err
	}
	return out, nil
}

// resealChannelAfterRekey republishes a Private Channel's sealed metadata
// under the new epoch's key (CORD-06 §3 rotation duty). The Rotator must not
// re-seal what it could not read; an unreadable old seal is skipped with an
// emitted error rather than replaced.
func (s *Session) resealChannelAfterRekey(ctx context.Context, old, updated community.Channel, at wire.Millis) error {
	s.mu.Lock()
	meta, ok := s.state.Channel[old.ID]
	head, hash, hasHead := s.state.Fold.Head(old.ID)
	vac := s.controlVac()
	eb := community.EditionBinding(s.communityID)
	s.mu.Unlock()
	if !ok || meta.Sealed == "" || !hasHead {
		return nil
	}
	oldKeys, err := community.ChatKeys(s.access, old)
	if err != nil {
		return err
	}
	newKeys, err := community.ChatKeys(s.access, updated)
	if err != nil {
		return err
	}
	sealed := community.SealedChannel{Epoch: meta.SealedEpoch, Sealed: meta.Sealed, Deleted: meta.Deleted}
	content, err := community.ResealSealedChannel(sealed, oldKeys.ConvKey, newKeys.ConvKey, updated.Epoch, &hash)
	if err != nil {
		return err
	}
	version := head.Version + 1
	rumor, err := community.EditionRumorMarked(s.account, community.VSKChannel, old.ID,
		version, &hash, content, vac, eb, nostr.Timestamp(at/1000))
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}

// RetireLinksOnSever implements CORD-06 §3's link-creator duty: after
// adopting a Severing Refounding, every public link for this Community that
// was minted before newEpoch gets a revocation tombstone at its own
// coordinate, and is never refreshed into the new epoch. The caller owns
// publishing the returned events and persisting the updated Invite List.
func RetireLinksOnSever(ctx context.Context, list invite.InviteList, communityID [32]byte, newEpoch uint64, at wire.Millis) (invite.InviteList, []nostr.Event, error) {
	_ = ctx
	retired := invite.LinksToRetireOnSever(list, communityID, newEpoch)
	var events []nostr.Event
	for _, entry := range retired {
		ev, err := invite.RevocationEvent(entry.SignerSK, nostr.Timestamp(at/1000))
		if err != nil {
			return list, nil, err
		}
		events = append(events, ev)
		list.Revoke(entry.Token, communityID)
		// Drop the entry itself: a re-join must start at the current epoch,
		// so no old mint data survives in the creator's list.
		kept := list.Entries[:0]
		for _, e := range list.Entries {
			if e.Token != entry.Token {
				kept = append(kept, e)
			}
		}
		list.Entries = kept
	}
	return list, events, nil
}
