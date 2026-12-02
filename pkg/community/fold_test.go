package community

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// editionBuilder assembles a signed 3308 rumor the way a client would.
type editionBuilder struct {
	actor   nostr.SecretKey
	vsk     VSK
	eid     [32]byte
	version uint64
	prev    *[32]byte
	content any
	vac     *Vac
}

func (b editionBuilder) build(t *testing.T) (Edition, [32]byte) {
	t.Helper()
	tags := nostr.Tags{
		{"vsk", fmt.Sprintf("%d", int(b.vsk))},
		{"eid", hex32(b.eid)},
		{"ev", wire.TagNumber(b.version)},
	}
	if b.prev != nil {
		tags = append(tags, nostr.Tag{"ep", hex32(*b.prev)})
	}
	if b.vac != nil {
		tags = append(tags, b.vac.Tag())
	}
	content, err := json.Marshal(b.content)
	if err != nil {
		t.Fatal(err)
	}
	rumor := nostr.Event{
		Kind:      EditionKind,
		PubKey:    b.actor.Public(),
		CreatedAt: nostr.Timestamp(100 + b.version),
		Content:   string(content),
		Tags:      tags,
	}
	rumor.ID = rumor.GetID()
	e, hash, err := VerifyEdition(rumor)
	if err != nil {
		t.Fatal(err)
	}
	return e, hash
}

func roleJSON(id [32]byte, position uint32, perms uint64) string {
	return fmt.Sprintf(`{"role_id":%q,"name":"mods","position":%d,"permissions":"%d","scope":{"kind":"server"}}`,
		hex32(id), position, perms)
}

func grantJSON(member [32]byte, roles ...[32]byte) string {
	ids := ""
	for i, r := range roles {
		if i > 0 {
			ids += ","
		}
		ids += fmt.Sprintf("%q", hex32(r))
	}
	return fmt.Sprintf(`{"member":%q,"role_ids":[%s]}`, hex32(member), ids)
}

func TestFoldChainAndTiebreak(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	fold := NewFold()

	modRole := [32]byte{0xa1}
	// The owner mints the mod role at position 1 with MANAGE_ROLES.
	e1, h1 := editionBuilder{actor: owner, vsk: VSKRole, eid: modRole, version: 1,
		content: json.RawMessage(roleJSON(modRole, 5, PermManageRoles))}.build(t)
	if err := roster.Apply(e1); err != nil {
		t.Fatal(err)
	}
	if err := fold.Accept(e1, h1, roster); err != nil {
		t.Fatal(err)
	}

	// A member grant signed by the owner; the grantee then edits the role.
	member := nostr.SecretKey{2}
	e2, h2 := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantLocator(access.Identity.ID, member.Public()),
		version: 1, content: json.RawMessage(grantJSON(member.Public(), modRole))}.build(t)
	if err := fold.Accept(e2, h2, roster); err != nil {
		t.Fatal(err)
	}
	if err := roster.Apply(e2); err != nil {
		t.Fatal(err)
	}

	// The member cannot claim a position above (lower than) their own.
	_, headHash, _ := fold.Head(modRole)
	selfPromo, selfHash := editionBuilder{actor: member, vsk: VSKRole, eid: modRole, version: 2,
		prev: &headHash, content: json.RawMessage(roleJSON(modRole, 1, PermManageRoles))}.build(t)
	if err := fold.Accept(selfPromo, selfHash, roster); err == nil {
		t.Fatal("self-promotion toward the top must be refused")
	}
}

func TestVacCitationGate(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	fold := NewFold()

	modRole := [32]byte{0xa1}
	e1, h1 := editionBuilder{actor: owner, vsk: VSKRole, eid: modRole, version: 1,
		content: json.RawMessage(roleJSON(modRole, 5, PermManageRoles))}.build(t)
	if err := roster.Apply(e1); err != nil {
		t.Fatal(err)
	}
	if err := fold.Accept(e1, h1, roster); err != nil {
		t.Fatal(err)
	}

	member := nostr.SecretKey{2}
	grantEID := grantLocator(access.Identity.ID, member.Public())
	e2, h2 := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantEID, version: 1,
		content: json.RawMessage(grantJSON(member.Public(), modRole))}.build(t)
	if err := fold.Accept(e2, h2, roster); err != nil {
		t.Fatal(err)
	}
	if err := roster.Apply(e2); err != nil {
		t.Fatal(err)
	}

	// The member cites their grant to authorize a role edition strictly
	// below their own position.
	lowerRole := [32]byte{0xa2}
	vac := &Vac{GrantEID: grantEID, Version: 1, Hash: h2}
	good, goodHash := editionBuilder{actor: member, vsk: VSKRole, eid: lowerRole, version: 1,
		vac: vac, content: json.RawMessage(roleJSON(lowerRole, 8, PermKick))}.build(t)
	if err := fold.Accept(good, goodHash, roster); err != nil {
		t.Fatal("valid citation must resolve:", err)
	}
	if err := roster.Apply(good); err != nil {
		t.Fatal(err)
	}

	// A forged citation hash parks the edition (never resolves).
	_, lowerHead, _ := fold.Head(lowerRole)
	badVac := &Vac{GrantEID: grantEID, Version: 1, Hash: [32]byte{}}
	bad, _ := editionBuilder{actor: member, vsk: VSKRole, eid: lowerRole, version: 2,
		prev: &lowerHead, vac: badVac, content: json.RawMessage(roleJSON(lowerRole, 8, PermBan))}.build(t)
	if err := fold.Accept(bad, EditionHash(bad.EID, bad.Version, bad.Prev, bad.Content), roster); err == nil {
		t.Fatal("citation hash mismatch must park the edition")
	}

	// A missing bit is refused even with a valid citation.
	noBit, _ := editionBuilder{actor: member, vsk: VSKChannel, eid: [32]byte{0xc1}, version: 1,
		vac: vac, content: json.RawMessage(`{"name":"x","private":false}`)}.build(t)
	if err := fold.Accept(noBit, EditionHash(noBit.EID, noBit.Version, noBit.Prev, noBit.Content), roster); err == nil {
		t.Fatal("missing required bit must be refused")
	}

	// Owner needs no citation.
	ownerEdit, ownerHash := editionBuilder{actor: owner, vsk: VSKChannel, eid: [32]byte{0xc2}, version: 1,
		content: json.RawMessage(`{"name":"general","private":false}`)}.build(t)
	if err := fold.Accept(ownerEdit, ownerHash, roster); err != nil {
		t.Fatal("owner acts without citation:", err)
	}
}

func TestVersionNoDowngrade(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	fold := NewFold()

	meta := access.Identity.ID
	e1, h1 := editionBuilder{actor: owner, vsk: VSKMetadata, eid: meta, version: 1,
		content: json.RawMessage(`{"name":"v1"}`)}.build(t)
	if err := fold.Accept(e1, h1, roster); err != nil {
		t.Fatal(err)
	}
	// Same version replay is refused (no downgrade / no duplicate).
	if err := fold.Accept(e1, h1, roster); err == nil {
		t.Fatal("same-version replay must be refused")
	}
	// A lower version arriving late is ignored (refuse to downgrade).
	// But a stale chain that does not cite the head is broken.
	wrongPrev := h1
	e2, _ := editionBuilder{actor: owner, vsk: VSKMetadata, eid: meta, version: 2, prev: &wrongPrev,
		content: json.RawMessage(`{"name":"v2"}`)}.build(t)
	if err := fold.Accept(e2, EditionHash(e2.EID, e2.Version, e2.Prev, e2.Content), roster); err != nil {
		t.Fatal(err)
	}
	// An edition citing a superseded head (fork from v1) is refused even at
	// a higher version: the chain must extend the current head.
	e3, _ := editionBuilder{actor: owner, vsk: VSKMetadata, eid: meta, version: 3, prev: &h1,
		content: json.RawMessage(`{"name":"v3"}`)}.build(t)
	if err := fold.Accept(e3, EditionHash(e3.EID, e3.Version, e3.Prev, e3.Content), roster); err == nil {
		t.Fatal("edition not citing the current head must be refused")
	}
}

// TestCompactedHeadSeedsFold covers CORD-06 §3: a Refounding trims the Control
// Plane's prior history, so a fresh joiner's first edition for an entity can be
// a head with version > 1 and no chain. The fold must seed from that head (its
// signature and actor authority are still checked) instead of parking it.
func TestCompactedHeadSeedsFold(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	fold := NewFold()

	meta := access.Identity.ID
	prev := [32]byte{0xAB}
	e4, h4 := editionBuilder{actor: owner, vsk: VSKMetadata, eid: meta, version: 4, prev: &prev,
		content: json.RawMessage(`{"name":"compacted"}`)}.build(t)
	if err := fold.Accept(e4, h4, roster); err != nil {
		t.Fatalf("compacted head must seed the fold: %v", err)
	}
	if head, _, ok := fold.Head(meta); !ok || head.Version != 4 {
		t.Fatalf("head = %+v ok=%v, want version 4", head, ok)
	}
	// A stale genesis arriving after the seeded head is refused (no downgrade).
	e1, h1 := editionBuilder{actor: owner, vsk: VSKMetadata, eid: meta, version: 1,
		content: json.RawMessage(`{"name":"v1"}`)}.build(t)
	if err := fold.Accept(e1, h1, roster); err == nil {
		t.Fatal("version 1 after a seeded version 4 must be refused")
	}
}

// TestAcceptCompactedUsesCurrentRoster covers GUI-28: a Refounding trims an
// entity's history, so a compacted head cites a grant version that no longer
// exists. The strict path parks it, but AcceptCompacted authorizes the actor
// against the current roster.
func TestAcceptCompactedUsesCurrentRoster(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	fold := NewFold()

	// A Role and its Grant, both seeded as compacted heads (no prior chain).
	modRole := [32]byte{0xb1}
	role, roleHash := editionBuilder{actor: owner, vsk: VSKRole, eid: modRole, version: 1,
		content: json.RawMessage(roleJSON(modRole, 5, PermManageChannels))}.build(t)
	if err := fold.AcceptCompacted(role, roleHash, roster); err != nil {
		t.Fatal(err)
	}
	if err := roster.Apply(role); err != nil {
		t.Fatal(err)
	}

	member := nostr.SecretKey{2}
	grantEID := grantLocator(access.Identity.ID, member.Public())
	grant, grantHash := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantEID, version: 3,
		content: json.RawMessage(grantJSON(member.Public(), modRole))}.build(t)
	if err := fold.AcceptCompacted(grant, grantHash, roster); err != nil {
		t.Fatal(err)
	}
	if err := roster.Apply(grant); err != nil {
		t.Fatal(err)
	}

	// The channel head cites grant version 1, which compaction removed.
	staleVac := &Vac{GrantEID: grantEID, Version: 1, Hash: [32]byte{}}
	ch, chHash := editionBuilder{actor: member, vsk: VSKChannel, eid: [32]byte{0xc3}, version: 5,
		vac: staleVac, content: json.RawMessage(`{"name":"general","private":false}`)}.build(t)
	if err := fold.Accept(ch, chHash, roster); err == nil {
		t.Fatal("strict path must reject a trimmed citation")
	}
	if err := fold.AcceptCompacted(ch, chHash, roster); err != nil {
		t.Fatal("compacted path must accept via the current roster:", err)
	}
}

func TestRolePositionZeroRefused(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	role := [32]byte{0xb1}
	e, _ := editionBuilder{actor: owner, vsk: VSKRole, eid: role, version: 1,
		content: json.RawMessage(roleJSON(role, 0, PermManageRoles))}.build(t)
	if err := roster.Apply(e); err == nil {
		t.Fatal("no role may claim position 0")
	}
}

func TestPermissionsParsing(t *testing.T) {
	p, err := ParsePermissions("4294967296")
	if err != nil || p != 1<<32 {
		t.Fatalf("decimal string parse = %d, %v", p, err)
	}
	p, err = ParsePermissions(float64(5))
	if err != nil || p != 5 {
		t.Fatalf("legacy number parse = %d, %v", p, err)
	}
	if _, err := ParsePermissions("nope"); err == nil {
		t.Fatal("garbage string must fail")
	}
}
