package community

import (
	"bytes"
	"encoding/json"
	"sort"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// State aggregates the Control Plane fold with the Roster and the
// Guestbook: the single object a client syncs toward convergence
// (CORD-02 §5, CORD-04 §1).
type State struct {
	Access  Access
	Roster  *Roster
	Fold    *Fold
	Guest   *GuestbookFold
	Bans    Banlist
	Meta    *Metadata
	Channel map[[32]byte]ChannelMetadata
	// Registry holds each creator's folded Invite-link Registry (CORD-05 §5).
	Registry map[[32]byte]InviteRegistry
	// ACLs are the per-(scope, kind, target) overwrites (vsk 14), Categories
	// the sidebar/permission groups (vsk 15), Syncs the Channel→Category
	// overwrite link (vsk 17). They are projected from the Control fold and
	// resolved by ChannelPermissions (CORD-04 §8, CORD-03 §4).
	ACLs       map[[32]byte]ACL
	Categories map[[32]byte]Category
	Syncs      map[[32]byte]Sync // keyed by channel_id
	// Writers holds each restricted Channel's vsk 18 ledger, keyed by
	// channel_id (CORD-03 §1).
	Writers map[[32]byte]WritersLedger
	// PrivateEpoch remembers the highest channel_epoch a Channel has ever
	// been private at, so a public→private conversion never reuses an epoch
	// (CORD-03 §2).
	PrivateEpoch map[[32]byte]uint64
}

// NewState builds a converged state from access material. The guestbook's
// snapshot authority is the access owner (the genesis refounder).
func NewState(a Access, now wire.Millis) (*State, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	s := &State{
		Access:       a,
		Roster:       NewRoster(a.Identity.ID, a.Identity.Owner),
		Channel:      map[[32]byte]ChannelMetadata{},
		Registry:     map[[32]byte]InviteRegistry{},
		ACLs:         map[[32]byte]ACL{},
		Categories:   map[[32]byte]Category{},
		Syncs:        map[[32]byte]Sync{},
		Writers:      map[[32]byte]WritersLedger{},
		PrivateEpoch: map[[32]byte]uint64{},
	}
	s.Fold = NewFold()
	s.Fold.BindRolesV2(s.Roster.v2)
	s.Guest = NewGuestbookFold(now, s.Roster, a.Identity.Owner)
	s.Fold.BindGuestbook(s.Guest)
	return s, nil
}

// ApplyEdition verifies and folds one candidate edition, updating the
// roster, banlist, metadata, and channel definitions it carries.
func (s *State) ApplyEdition(rumor nostr.Event) error {
	e, hash, err := VerifyEdition(rumor)
	if err != nil {
		return err
	}
	if err := s.Fold.Accept(e, hash, s.Roster); err != nil {
		return err
	}
	return s.absorb(e)
}

// ApplyEditionCompacted folds a head from a compacted Control Plane
// (CORD-06 §3): the actor is authorized against the current roster rather than
// the trimmed vac citation. See Fold.AcceptCompacted.
func (s *State) ApplyEditionCompacted(rumor nostr.Event) error {
	e, hash, err := VerifyEdition(rumor)
	if err != nil {
		return err
	}
	if err := s.Fold.AcceptCompacted(e, hash, s.Roster); err != nil {
		return err
	}
	return s.absorb(e)
}

// absorb projects an accepted edition into the derived views.
func (s *State) absorb(e Edition) error {
	switch e.VSK {
	case VSKRole, VSKGrant:
		if err := s.Roster.Apply(e); err != nil {
			return err
		}
	case VSKBanlist:
		list, err := DecodeBanlist(e.Content)
		if err != nil {
			return err
		}
		s.Bans = list
		s.Guest.SetBans(list)
		if s.Roster.v2 != nil {
			s.Roster.v2.SetBans(list) // control editions by a banned member are void (§4)
		}
	case VSKMetadata:
		meta, err := DecodeMetadata(e.Content)
		if err != nil {
			return err
		}
		s.Meta = &meta
	case VSKChannel:
		if sealed, ok := ParseSealedChannel(e.Content); ok {
			// Keep the last readable fields; only the access-relevant part
			// (private, epoch, the seal) is plain on the wire (CORD-03 §2).
			ch := s.Channel[e.EID]
			ch.ChannelID = e.EID
			ch.Private = true
			ch.Sealed, ch.SealedEpoch, ch.SealedPrev = sealed.Sealed, sealed.Epoch, e.Prev
			if sealed.Epoch > s.PrivateEpoch[e.EID] {
				s.PrivateEpoch[e.EID] = sealed.Epoch
			}
			if sealed.Deleted {
				ch.Deleted = true
			}
			s.Channel[e.EID] = ch
			return nil
		}
		ch, err := DecodeChannelMetadata(e.Content)
		if err != nil {
			return err
		}
		// The channel_id is the edition's eid (CORD-03 §2).
		ch.ChannelID = e.EID
		s.Channel[e.EID] = ch
	case VSKInviteRegistry:
		reg, err := DecodeInviteRegistry(e.Content)
		if err != nil {
			return err
		}
		s.Registry[e.EID] = reg
	case VSKACL:
		acl, err := DecodeACL(e.Content)
		if err != nil {
			return err
		}
		// An overwrite at a coordinate its own scope/target do not derive
		// is aimed elsewhere and applies nothing (CORD-04 §8). For the
		// everyone target the coordinate hashes the @everyone locator, not
		// the empty id the content carries.
		target := acl.TargetID
		if acl.Kind == ACLEveryone {
			target = EveryoneLocator(s.Access.Identity.ID)
		}
		if e.EID == ACLLocator(s.Access.Identity.ID, acl.Scope, acl.Kind, target) {
			s.ACLs[e.EID] = acl
		}
	case VSKCategory:
		cat, err := DecodeCategory(e.Content)
		if err != nil {
			return err
		}
		// The category_id is the edition's eid, not a content field
		// (CORD-03 §4), just like a Channel.
		cat.CategoryID = e.EID
		if cat.Deleted {
			delete(s.Categories, e.EID) // its ACLs survive (§4)
		} else {
			// At most 100 Categories, the lowest category_ids (CORD-03 §4).
			if _, exists := s.Categories[e.EID]; !exists && len(s.Categories) >= MaxCategories {
				var max [32]byte
				for id := range s.Categories {
					if bytes.Compare(id[:], max[:]) > 0 {
						max = id
					}
				}
				if bytes.Compare(e.EID[:], max[:]) >= 0 {
					return nil
				}
				delete(s.Categories, max)
			}
			s.Categories[e.EID] = cat
		}
	case VSKWriters:
		var coordinate struct {
			Channel string `json:"channel"`
		}
		if json.Unmarshal(e.Content, &coordinate) != nil {
			return ErrWritersLedger
		}
		chID, err := parseHex32EitherCase(coordinate.Channel)
		if err != nil || WritersLocator(s.Access.Identity.ID, chID) != e.EID {
			return ErrWritersLedger
		}
		ledger, err := DecodeWritersLedger(e.Content, chID)
		if err != nil {
			return err
		}
		s.Writers[chID] = ledger
	case VSKSync:
		sync, err := DecodeSync(e.Content)
		if err != nil {
			return err
		}
		if e.EID == SyncLocator(s.Access.Identity.ID, sync.Channel) {
			s.Syncs[sync.Channel] = sync
		}
	}
	return nil
}

// ActiveInviteLinks aggregates every creator's Registry into the Community's
// live-link set, honoring only authors that currently hold CREATE_INVITE
// (CORD-05 §5).
func (s *State) ActiveInviteLinks() []nostr.PubKey {
	return s.Fold.ActiveInviteLinks(s.Roster)
}

// IsPublic reports whether a live invite link exists (CORD-05 §5).
func (s *State) IsPublic() bool {
	return s.Fold.IsPublic(s.Roster)
}

// ActiveChannels returns the folded channel definitions that are not
// deleted, ordered by channel_id (CORD-03 §2). Deletion is terminal, so a
// deleted id never reappears here.
func (s *State) ActiveChannels() []ChannelMetadata {
	out := make([]ChannelMetadata, 0, len(s.Channel))
	for _, ch := range s.Channel {
		if ch.Deleted {
			continue
		}
		out = append(out, ch)
	}
	sort.Slice(out, func(i, j int) bool {
		return bytes.Compare(out[i].ChannelID[:], out[j].ChannelID[:]) < 0
	})
	return out
}

// AuditLog exposes the accepted Control Plane chain as the audit log
// (CORD-04 §1): every action with its real-signature actor.
func (s *State) AuditLog() []AuditEntry {
	return s.Fold.AuditLog()
}

// OpenSealedChannel tries to decrypt a Private Channel's seal with the held
// Channel key at its epoch. A reader that lacks the key (or whose key is for
// another epoch) keeps the last readable details and can retry later
// (CORD-03 §2). A seal naming another edition's prev is unreadable; the
// terminal deletion form is exempt.
func (s *State) OpenSealedChannel(channelID [32]byte, channelKey [32]byte) error {
	ch, ok := s.Channel[channelID]
	if !ok || ch.Sealed == "" {
		return nil
	}
	key, err := ckdf.NewGroupKey(LabelChannel, channelKey[:], channelID[:], &ch.SealedEpoch)
	if err != nil {
		return err
	}
	ep := ch.SealedPrev
	if ch.Deleted {
		ep = nil // a deletion republishes the seal verbatim
	}
	plain, err := OpenSealedChannel(SealedChannel{Epoch: ch.SealedEpoch, Sealed: ch.Sealed}, key.ConvKey, ep)
	if err != nil {
		return err
	}
	ch.Name = plain.Name
	ch.Custom = plain.Custom
	// The seal is authoritative once opened: carry exactly the fields it
	// names, so a conversion or reseal that omitted one does not leave a
	// stale value from an older plain edition behind (CORD-03 §2).
	extra := make(map[string]json.RawMessage, len(plain.Extra)+4)
	for name, raw := range plain.Extra {
		extra[name] = raw
	}
	setExtra := func(name, value string) {
		if raw, err := json.Marshal(value); err == nil {
			extra[name] = raw
		}
	}
	if plain.Topic != "" {
		setExtra("topic", plain.Topic)
	}
	if plain.Position != "" {
		setExtra("position", plain.Position)
	}
	if plain.Category != nil {
		setExtra("category", hex32(*plain.Category))
	}
	if plain.View != "" {
		setExtra("view", plain.View)
	}
	if len(extra) == 0 {
		extra = nil
	}
	ch.Extra = extra
	ch.Creator, ch.PublicUntil = plain.Creator, plain.PublicUntil
	s.Channel[channelID] = ch
	return nil
}
