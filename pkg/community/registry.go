package community

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/nosuta/nostr"
)

// LabelInviteLinks binds each creator's Invite-link Registry coordinate
// (CORD-02 A.6): secret = community_id, id = creator_xonly, no epoch.
const LabelInviteLinks = "concord/invite-links"

// MaxRegistryLinks bounds one creator's registry so a hostile edition cannot
// force unbounded allocation.
const MaxRegistryLinks = 1024

// ErrRegistry reports a malformed or mis-bound Invite-link Registry.
var ErrRegistry = errors.New("community: invalid invite registry")

// InviteRegistry is the vsk 8 entity content (CORD-05 §5): the live links'
// coordinates only, never tokens, URLs, or signing secrets. The content is a
// JSON array of link_signer pubkey hex.
type InviteRegistry struct {
	LinkSigners []nostr.PubKey
}

// InviteRegistryLocator derives a creator's registry coordinate: the edition
// eid that binds a registry to its author (CORD-02 A.6).
func InviteRegistryLocator(communityID [32]byte, creator nostr.PubKey) [32]byte {
	return coordinateLocator(LabelInviteLinks, communityID, creator)
}

// DecodeInviteRegistry parses and validates a vsk 8 content, deduplicating
// coordinates and preserving their sorted order.
func DecodeInviteRegistry(content []byte) (InviteRegistry, error) {
	var raw []string
	if err := json.Unmarshal(content, &raw); err != nil {
		return InviteRegistry{}, fmt.Errorf("%w: not a json array: %v", ErrRegistry, err)
	}
	if len(raw) > MaxRegistryLinks {
		return InviteRegistry{}, fmt.Errorf("%w: %d links exceeds %d", ErrRegistry, len(raw), MaxRegistryLinks)
	}
	seen := make(map[nostr.PubKey]struct{}, len(raw))
	links := make([]nostr.PubKey, 0, len(raw))
	for _, s := range raw {
		id, err := parseHex32(s)
		if err != nil {
			return InviteRegistry{}, fmt.Errorf("%w: link signer: %v", ErrRegistry, err)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		links = append(links, id)
	}
	sort.Slice(links, func(i, j int) bool { return idLess(links[i], links[j]) })
	return InviteRegistry{LinkSigners: links}, nil
}

// EncodeInviteRegistry renders a registry content: the canonical, deduped,
// sorted JSON array of link_signer hex strings.
func EncodeInviteRegistry(links []nostr.PubKey) ([]byte, error) {
	if len(links) > MaxRegistryLinks {
		return nil, fmt.Errorf("%w: %d links exceeds %d", ErrRegistry, len(links), MaxRegistryLinks)
	}
	seen := make(map[nostr.PubKey]struct{}, len(links))
	hexes := make([]string, 0, len(links))
	for _, pk := range links {
		if _, err := nostr.PubKeyFromHex(pk.Hex()); err != nil {
			return nil, fmt.Errorf("%w: link signer: %v", ErrRegistry, err)
		}
		if _, dup := seen[pk]; dup {
			continue
		}
		seen[pk] = struct{}{}
		hexes = append(hexes, pk.Hex())
	}
	sort.Strings(hexes)
	return json.Marshal(hexes)
}

// RegistryRumor builds the relay-ready vsk 8 edition rumor extending a
// creator's registry chain. The caller seals it plaintext on the Control
// Plane; the owner needs no vac, a staff member cites their Grant.
func RegistryRumor(communityID [32]byte, creator nostr.PubKey, version uint64, prev *[32]byte, links []nostr.PubKey, vac *Vac, createdAt nostr.Timestamp) (nostr.Event, error) {
	content, err := EncodeInviteRegistry(links)
	if err != nil {
		return nostr.Event{}, err
	}
	eid := InviteRegistryLocator(communityID, creator)
	return EditionRumor(creator, VSKInviteRegistry, eid, version, prev, content, vac, createdAt)
}

// ActiveInviteLink pairs one live link signer with the account whose signed
// Registry lists it (CORD-05 §5).
type ActiveInviteLink struct {
	Creator nostr.PubKey
	Signer  nostr.PubKey
}

// ActiveInviteLinksByCreator folds every creator's Registry into the aggregate
// active-set, keeping each link's creator. A signer claimed by two registries
// resolves to the lowest creator key, so the result is independent of fold
// order. Callers only ever hold the token of their own links.
func (f *Fold) ActiveInviteLinksByCreator(roster *Roster) []ActiveInviteLink {
	if roster == nil {
		return nil
	}
	bySigner := map[nostr.PubKey]nostr.PubKey{}
	for _, chain := range f.entities {
		if len(chain) == 0 {
			continue
		}
		head := chain[len(chain)-1]
		if head.edition.VSK != VSKInviteRegistry {
			continue
		}
		author := head.edition.Rumor.PubKey
		if _, perms := roster.Rank(author); perms&PermCreateInvite != PermCreateInvite {
			continue // not (or no longer) a live link publisher
		}
		reg, err := DecodeInviteRegistry(head.edition.Content)
		if err != nil {
			continue
		}
		for _, pk := range reg.LinkSigners {
			if cur, ok := bySigner[pk]; ok && !idLess(author, cur) {
				continue
			}
			bySigner[pk] = author
		}
	}
	out := make([]ActiveInviteLink, 0, len(bySigner))
	for signer, creator := range bySigner {
		out = append(out, ActiveInviteLink{Creator: creator, Signer: signer})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Creator != out[j].Creator {
			return idLess(out[i].Creator, out[j].Creator)
		}
		return idLess(out[i].Signer, out[j].Signer)
	})
	return out
}

// ActiveInviteLinks folds every creator's Registry into the aggregate
// active-set that is the Community's Public/Private source of truth
// (CORD-05 §5). A creator's registry is honored only while its author
// currently holds CREATE_INVITE, so a demotion empties their contribution.
func (f *Fold) ActiveInviteLinks(roster *Roster) []nostr.PubKey {
	links := f.ActiveInviteLinksByCreator(roster)
	out := make([]nostr.PubKey, 0, len(links))
	for _, link := range links {
		out = append(out, link.Signer)
	}
	sort.Slice(out, func(i, j int) bool { return idLess(out[i], out[j]) })
	return out
}

// IsPublic reports whether at least one live invite link exists, i.e. the
// aggregate active-set is non-empty (CORD-05 §5).
func (f *Fold) IsPublic(roster *Roster) bool {
	return len(f.ActiveInviteLinks(roster)) > 0
}
