package community

import (
	"crypto/sha256"
	"encoding/binary"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/nostr"
)

// The November 2026 spec revision (Concord PR #25) adds Control entities that
// need coordinates bound to the community_id alone, so a fresh joiner derives
// the same addresses as a founding member. All derivations below are frozen
// by CORD-02 Appendix A.6; the golden vectors live in derive_golden_test.go.

// LabelEveryone is the @everyone Role coordinate label (CORD-02 A.6).
const LabelEveryone = "concord/everyone"

// LabelACL is the per-(scope, kind, target) overwrite coordinate label.
const LabelACL = "concord/acl"

// LabelSync is the Channel-sync coordinate label.
const LabelSync = "concord/sync"

// LabelWriters is the restricted-Channel Writers ledger coordinate label.
const LabelWriters = "concord/writers"

// LabelTenure is the per-(member, sealer) Tenure coordinate label.
const LabelTenure = "concord/tenure"

// LabelEditionBinding is what a marked edition names in `eb` to bind itself
// to its Community (CORD-04 §1).
const LabelEditionBinding = "concord/edition-binding"

// LabelChannelAccess is a Channel's access plane, where key deliveries ride
// (CORD-03 §5).
const LabelChannelAccess = "concord/channel-access"

// LabelChannelWriter is a restricted Channel's writer address and wrap signer
// (CORD-03 §1).
const LabelChannelWriter = "concord/channel-writer"

// LabelWrapOwner derives the deterministic `p` key of an author's own wrap,
// so any of their devices can delete it without saving the ephemeral key
// (CORD-01 §Deletions).
const LabelWrapOwner = "concord/wrap-owner"

// LabelJoinInbox derives the CORD-09 Join Inbox keypair from the staff-held
// control_root, bound to the community and its current root epoch.
const LabelJoinInbox = "concord/join-inbox"

// EveryoneLocator derives the @everyone coordinate (CORD-04 §2): the one
// coordinate that holds @everyone alone, so a Role aimed at it names nothing.
func EveryoneLocator(communityID [32]byte) [32]byte {
	return coordinateLocator(LabelEveryone, communityID, [32]byte{})
}

// EditionBinding derives the value a marked edition carries in `eb`
// (CORD-04 §1): a reader refuses a marked edition bound to another
// Community, which is what stops an edition being lifted between them.
func EditionBinding(communityID [32]byte) [32]byte {
	return coordinateLocator(LabelEditionBinding, communityID, [32]byte{})
}

// ACLTargetKind names what an overwrite targets (CORD-04 §8). The kind is
// hashed with the target bytes, so a Role and a member that happen to share
// 32 bytes never share an overwrite.
type ACLTargetKind string

const (
	ACLEveryone ACLTargetKind = "everyone"
	ACLRole     ACLTargetKind = "role"
	ACLMember   ACLTargetKind = "member"
)

// ACLLocator derives one overwrite's coordinate (CORD-02 A.6):
// id = SHA-256(scope ‖ SHA-256(utf8(kind) ‖ target)). For kind "everyone" the
// target is EveryoneLocator(communityID) — the @everyone coordinate, not
// zeroes — so callers pass it explicitly like any other target.
func ACLLocator(communityID, scope [32]byte, kind ACLTargetKind, target [32]byte) [32]byte {
	var inner, id [32]byte
	h := sha256.New()
	h.Write([]byte(kind))
	h.Write(target[:])
	h.Sum(inner[:0])
	h.Reset()
	h.Write(scope[:])
	h.Write(inner[:])
	h.Sum(id[:0])
	return coordinateLocator(LabelACL, communityID, id)
}

// SyncLocator derives a Channel's sync coordinate (CORD-04 §8): the link to
// a Category is its own plaintext entity because every member resolves
// entitlement, while a Private Channel seals its metadata.
func SyncLocator(communityID, channelID [32]byte) [32]byte {
	return coordinateLocator(LabelSync, communityID, channelID)
}

// WritersLocator derives a restricted Channel's Writers ledger coordinate
// (CORD-03 §1): which address serves posts when, folded like any Control
// entity so a Refounding carries it.
func WritersLocator(communityID, channelID [32]byte) [32]byte {
	return coordinateLocator(LabelWriters, communityID, channelID)
}

// TenureLocator derives a member's Tenure coordinate from one sealer
// (CORD-04 §9): one entity per member per sealer, so nobody re-signs a
// standing someone else sealed.
func TenureLocator(communityID [32]byte, member, sealer nostr.PubKey) [32]byte {
	var pair [64]byte
	copy(pair[:32], member[:])
	copy(pair[32:], sealer[:])
	id := sha256.Sum256(pair[:])
	return coordinateLocator(LabelTenure, communityID, id)
}

// ChannelAccessKeys derives a Channel's access plane (CORD-03 §5): the
// plane every member can address, where key deliveries wait at per-recipient
// locators. Rooted in the community_root so any member can see who is
// already served.
func ChannelAccessKeys(a Access, ch Channel) (PlaneKeys, error) {
	secret, epoch, err := ChannelSecret(a, ch)
	if err != nil {
		return PlaneKeys{}, err
	}
	key, err := ckdf.NewGroupKey(LabelChannelAccess, secret[:], ch.ID[:], &epoch)
	if err != nil {
		return PlaneKeys{}, err
	}
	write := key.SecretKey
	return PlaneKeys{Address: key.PublicKey, ConvKey: key.ConvKey, WriteKey: &write}, nil
}

// ChannelWriterKeys derives a restricted Channel's writer address for one
// writer epoch (CORD-03 §1): posting moves there while the ledger names it,
// and only writers hold this secret — reading stays on the Channel's own
// conversation key, so the split gates posting without gating reading.
func ChannelWriterKeys(writerSecret [32]byte, ch Channel, writerEpoch uint64) (PlaneKeys, error) {
	key, err := ckdf.NewGroupKey(LabelChannelWriter, writerSecret[:], ch.ID[:], &writerEpoch)
	if err != nil {
		return PlaneKeys{}, err
	}
	write := key.SecretKey
	return PlaneKeys{Address: key.PublicKey, ConvKey: key.ConvKey, WriteKey: &write}, nil
}

// WrapOwnerKeys derives an author's own wrap `p` key (CORD-01 §Deletions):
// deterministic from the author's secret and (stream address, rumor id), so
// any client of theirs can delete their giftwraps from any device, and a
// stranger's derived key links the wrap to nobody.
func WrapOwnerKeys(authorSecret nostr.SecretKey, streamAddress nostr.PubKey, rumorID [32]byte) (PlaneKeys, error) {
	var id [32]byte
	h := sha256.New()
	h.Write(streamAddress[:])
	h.Write(rumorID[:])
	h.Sum(id[:0])
	key, err := ckdf.NewGroupKey(LabelWrapOwner, authorSecret[:], id[:], nil)
	if err != nil {
		return PlaneKeys{}, err
	}
	write := key.SecretKey
	return PlaneKeys{Address: key.PublicKey, ConvKey: key.ConvKey, WriteKey: &write}, nil
}

// The CORD-02 A.7 scope hashes: sha256(utf8(string) ‖ channel_id). They
// bind a delivered blob to the Channel it was minted for, so a writer secret
// can never be spliced in as a read key (CORD-03 §1, CORD-06 §1).
func scopeHash(label string, channelID [32]byte) [32]byte {
	h := sha256.New()
	h.Write([]byte(label))
	h.Write(channelID[:])
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// WriterScope binds a restricted Channel's writer-key deliveries (CORD-03 §1).
func WriterScope(channelID [32]byte) [32]byte {
	return scopeHash("concord/writer-scope", channelID)
}

// CertifierScope binds a restricted Channel's certifier-secret deliveries
// (CORD-03 §1).
func CertifierScope(channelID [32]byte) [32]byte {
	return scopeHash("concord/certifier-scope", channelID)
}

// HistoryScope binds a Channel's read-only history deliveries (CORD-03 §5).
func HistoryScope(channelID [32]byte) [32]byte {
	return scopeHash("concord/history-scope", channelID)
}

// WriterCertDigest is the digest a writer certificate signs (CORD-03 §1):
// over the never-published kind-3320 preimage event whose only tag names
// this digest. Offline-verifiable proof that its author was a writer at
// that epoch.
func WriterCertDigest(communityID, channelID [32]byte, writerEpoch uint64, writer nostr.PubKey) [32]byte {
	h := sha256.New()
	h.Write([]byte("concord/writer-cert"))
	h.Write(communityID[:])
	h.Write(channelID[:])
	var eb [8]byte
	binary.BigEndian.PutUint64(eb[:], writerEpoch)
	h.Write(eb[:])
	h.Write(writer[:])
	var out [32]byte
	h.Sum(out[:0])
	return out
}
