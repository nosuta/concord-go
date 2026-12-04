package community

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nosuta/nostr"
)

// ErrRoleDefinition reports a malformed or out-of-bounds Role.
var ErrRoleDefinition = errors.New("community: invalid role definition")

// ErrGrantDefinition reports a malformed or out-of-bounds Grant.
var ErrGrantDefinition = errors.New("community: invalid grant definition")

// MaxRolesPerGrant is the member ceiling on Roles held (CORD-04 §2).
const MaxRolesPerGrant = 64

// MaxRoles is the Community ceiling on folded Roles: clients keep the 100
// lowest role_ids and ignore the rest (CORD-04 §2).
const MaxRoles = 100

// MaxCategories is CORD-03 §4's fold cap.
const MaxCategories = 100

// ErrCategoryDefinition reports a malformed Category edition.
var ErrCategoryDefinition = errors.New("community: invalid category definition")

// ErrCategoryDeleted reports an edit to a terminally deleted Category. Like a
// channel, a deleted category_id is never reused (CORD-03 §4).
var ErrCategoryDeleted = errors.New("community: category deletion is terminal")

// NewRoleID mints the random 32-byte role_id a new Role is created with
// (CORD-04 §2).
func NewRoleID() ([32]byte, error) { return randomID() }

// NewCategoryID mints the random 32-byte id of a new Category. The id is the
// edition's eid: the vsk 15 content has no id field (CORD-03 §4).
func NewCategoryID() ([32]byte, error) { return randomID() }

type roleScopeJSON struct {
	Kind      string `json:"kind"`
	ChannelID string `json:"channel_id,omitempty"`
}

type roleContentJSON struct {
	RoleID      string        `json:"role_id"`
	Name        string        `json:"name"`
	Position    uint32        `json:"position"`
	Permissions string        `json:"permissions"`
	Scope       roleScopeJSON `json:"scope"`
	Color       uint32        `json:"color"`
}

// Encode validates and renders the vsk 1 content: hex role_id, decimal-string
// permissions (normative, CORD-04 §3), and the server/channel scope.
func (r Role) Encode() ([]byte, error) {
	if len(r.Name) == 0 || len(r.Name) > MaxMetadataName {
		return nil, fmt.Errorf("%w: name missing or exceeds %d bytes", ErrRoleDefinition, MaxMetadataName)
	}
	if r.Position == 0 {
		return nil, fmt.Errorf("%w: no role claims owner position 0", ErrRoleDefinition)
	}
	scope := roleScopeJSON{Kind: "server"}
	if !r.ScopeServer {
		scope = roleScopeJSON{Kind: "channel", ChannelID: hex32(r.ScopeChan)}
	}
	return json.Marshal(roleContentJSON{
		RoleID:      hex32(r.RoleID),
		Name:        r.Name,
		Position:    r.Position,
		Permissions: fmt.Sprint(r.Permissions),
		Scope:       scope,
		Color:       r.Color,
	})
}

// RoleRumor builds the relay-ready vsk 1 edition rumor for a Role. The
// caller seals it plaintext on the Control Plane; the owner needs no vac, a
// MANAGE_ROLES holder cites their Grant.
func RoleRumor(actor nostr.PubKey, role Role, version uint64, prev *[32]byte, vac *Vac, createdAt nostr.Timestamp) (nostr.Event, error) {
	content, err := role.Encode()
	if err != nil {
		return nostr.Event{}, err
	}
	return EditionRumor(actor, VSKRole, role.RoleID, version, prev, content, vac, createdAt)
}

// GrantContent is the vsk 3 content shape.
type grantContentJSON struct {
	Member      string   `json:"member"`
	RoleIDs     []string `json:"role_ids"`
	ControlWrap string   `json:"control_wrap,omitempty"`
}

// Encode validates and renders the vsk 3 content. An empty RoleIDs is a
// revoke (CORD-04 §2); control_wrap is the optional staff write key,
// base64-encoded pairwise ciphertext.
func (g Grant) Encode() ([]byte, error) {
	if len(g.RoleIDs) > MaxRolesPerGrant {
		return nil, fmt.Errorf("%w: %d roles exceeds %d", ErrGrantDefinition, len(g.RoleIDs), MaxRolesPerGrant)
	}
	ids := make([]string, 0, len(g.RoleIDs))
	for _, id := range g.RoleIDs {
		ids = append(ids, hex32(id))
	}
	out := grantContentJSON{Member: hex32(g.Member), RoleIDs: ids}
	if len(g.ControlWrap) > 0 {
		out.ControlWrap = base64.StdEncoding.EncodeToString(g.ControlWrap)
	}
	return json.Marshal(out)
}

// DecodeGrant parses the vsk 3 content into a Grant. It is the inverse of
// Grant.Encode for readers that inspect an edition before folding it.
func DecodeGrant(content []byte) (Grant, error) {
	return decodeGrant(content)
}

// GrantRumor builds the relay-ready vsk 3 edition rumor for a grant or
// revoke, at the member's derived Grant coordinate (CORD-04 §2).
func GrantRumor(actor nostr.PubKey, communityID [32]byte, grant Grant, version uint64, prev *[32]byte, vac *Vac, createdAt nostr.Timestamp) (nostr.Event, error) {
	content, err := grant.Encode()
	if err != nil {
		return nostr.Event{}, err
	}
	eid := grantLocator(communityID, grant.Member)
	return EditionRumor(actor, VSKGrant, eid, version, prev, content, vac, createdAt)
}
