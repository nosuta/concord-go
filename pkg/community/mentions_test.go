package community

import (
	"strings"
	"testing"

	"github.com/nosuta/nostr"
)

func mentionFixture(t *testing.T) (*State, Access, nostr.SecretKey, [32]byte, [32]byte, nostr.PubKey) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	every, _ := EncodeEveryone(Everyone{Permissions: EveryoneDefaultPerms})
	ed, _ := v2TestEdition(t, a, owner, VSKRoleV2, EveryoneLocator(cid), 1, nil, every, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	modRole, staffRole := [32]byte{0xa1}, [32]byte{0xb2}
	for _, role := range []RoleV2{
		{RoleID: modRole, Name: "Mods", Rank: "M", Permissions: PermManageMessages, Mentionable: true, Color: 7},
		{RoleID: staffRole, Name: "Staff", Rank: "N", Permissions: PermBan},
	} {
		content, _ := EncodeRoleV2(role)
		ed, _ = v2TestEdition(t, a, owner, VSKRoleV2, role.RoleID, 1, nil, content, nil)
		if err := st.ApplyEdition(ed); err != nil {
			t.Fatal(err)
		}
	}
	return st, a, owner, modRole, staffRole, nostr.SecretKey{7}.Public()
}

func mentionRumor(author nostr.PubKey, content string, ids ...[32]byte) nostr.Event {
	tags := nostr.Tags{{"channel", "00"}, {"epoch", "0"}, {"ms", "0"}}
	for _, id := range ids {
		tags = append(tags, nostr.Tag{"role", hex32(id)})
	}
	ev := nostr.Event{Kind: 9, PubKey: author, Content: content, CreatedAt: 1700000000, Tags: tags}
	ev.ID = ev.GetID()
	return ev
}

func TestRoleMentions(t *testing.T) {
	st, a, owner, modRole, staffRole, reader := mentionFixture(t)
	cid := a.Identity.ID
	// The reader holds both Roles; the message author holds neither.
	for _, member := range []nostr.PubKey{reader, (nostr.SecretKey{9}).Public()} {
		g, _ := (Grant{Member: member, RoleIDs: [][32]byte{modRole, staffRole}}).Encode()
		ed, _ := v2TestEdition(t, a, owner, VSKGrant, grantLocator(cid, member), 1, nil, g, nil)
		if err := st.ApplyEdition(ed); err != nil {
			t.Fatal(err)
		}
	}
	author := nostr.SecretKey{6}.Public()
	rumor := mentionRumor(author, "hello @Mods and @Staff", modRole, staffRole)
	got := st.RoleMentions(rumor, reader)
	if len(got) != 1 || got[0].RoleID != modRole || got[0].Color != 7 {
		t.Fatalf("mentions = %+v, want only mentionable Mods", got)
	}

	// Text binding: the tag alone is not a ping. Lowercase @mods does not
	// name the Role byte for byte (§8).
	if got := st.RoleMentions(mentionRumor(author, "hello @Mods @staff", modRole, staffRole), reader); len(got) != 1 {
		t.Errorf("text binding = %+v", got)
	}
	if got := st.RoleMentions(mentionRumor(author, "hello role tags only", modRole), reader); len(got) != 0 {
		t.Errorf("mention without text pinged: %+v", got)
	}

	// MENTION_EVERYONE from the author makes the non-mentionable Role ping.
	_, perms := st.Roster.Rank(author)
	if perms&PermMentionEveryone != 0 {
		t.Fatal("fixture author unexpectedly holds MENTION_EVERYONE")
	}
	everyoneRole, _ := EncodeRoleV2(RoleV2{RoleID: [32]byte{0xc3}, Name: "Ping", Rank: "L", Permissions: PermMentionEveryone})
	ed, _ := v2TestEdition(t, a, owner, VSKRoleV2, [32]byte{0xc3}, 1, nil, everyoneRole, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	grant, _ := (Grant{Member: author, RoleIDs: [][32]byte{{0xc3}}}).Encode()
	ed, _ = v2TestEdition(t, a, owner, VSKGrant, grantLocator(cid, author), 1, nil, grant, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	if got := st.RoleMentions(mentionRumor(author, "hey @Staff", staffRole), reader); len(got) != 1 {
		t.Errorf("MENTION_EVERYONE author should ping Staff: %+v", got)
	}

	// A reader who does not hold the Role is never pinged.
	stranger := nostr.SecretKey{11}.Public()
	if got := st.RoleMentions(rumor, stranger); len(got) != 0 {
		t.Errorf("non-holder pinged: %+v", got)
	}
	// An Edit pings nobody; a banned author pings nobody.
	edit := rumor
	edit.Kind = KindEdit
	edit.ID = edit.GetID()
	if got := st.RoleMentions(edit, reader); len(got) != 0 {
		t.Errorf("Edit pinged: %+v", got)
	}
	ban, _ := (Banlist{Members: []nostr.PubKey{author}}).Encode()
	ed, _ = v2TestEdition(t, a, owner, VSKBanlist, BanlistLocator(cid), 1, nil, ban, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	if got := st.RoleMentions(mentionRumor(author, "hello @Mods", modRole), reader); len(got) != 0 {
		t.Errorf("banned author pinged: %+v", got)
	}
}

func TestMentionsEveryone(t *testing.T) {
	st, a, owner, _, _, _ := mentionFixture(t)
	cid := a.Identity.ID
	author := nostr.SecretKey{6}.Public()
	// The owner always holds MENTION_EVERYONE.
	if !st.MentionsEveryone(mentionRumor(owner.Public(), "hi @everyone")) {
		t.Error("owner @everyone did not ping")
	}
	// A plain member's @everyone is inactive, and only a standalone token counts.
	if st.MentionsEveryone(mentionRumor(author, "hi @everyone")) {
		t.Error("member without MENTION_EVERYONE pinged")
	}
	for _, content := range []string{
		"mail@everyone.com", "@everyone_team", "@everyone2", "@Everyone", "hello",
	} {
		if st.MentionsEveryone(mentionRumor(owner.Public(), content)) {
			t.Errorf("owner %q pinged", content)
		}
	}
	for _, content := range []string{"@everyone", "hey @everyone!", "(@everyone)"} {
		if !st.MentionsEveryone(mentionRumor(owner.Public(), content)) {
			t.Errorf("owner %q did not ping", content)
		}
	}
	// A Role carrying MENTION_EVERYONE activates the ping for its holder.
	pingRole, _ := EncodeRoleV2(RoleV2{RoleID: [32]byte{0xc3}, Name: "Ping", Rank: "L", Permissions: PermMentionEveryone})
	ed, _ := v2TestEdition(t, a, owner, VSKRoleV2, [32]byte{0xc3}, 1, nil, pingRole, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	grant, _ := (Grant{Member: author, RoleIDs: [][32]byte{{0xc3}}}).Encode()
	ed, _ = v2TestEdition(t, a, owner, VSKGrant, grantLocator(cid, author), 1, nil, grant, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	if !st.MentionsEveryone(mentionRumor(author, "hey @everyone")) {
		t.Error("MENTION_EVERYONE holder did not ping")
	}
	// An Edit never pings anew, and a banned author never pings.
	edit := mentionRumor(author, "hey @everyone")
	edit.Kind = KindEdit
	edit.ID = edit.GetID()
	if st.MentionsEveryone(edit) {
		t.Error("Edit pinged @everyone")
	}
	ban, _ := (Banlist{Members: []nostr.PubKey{author}}).Encode()
	ed, _ = v2TestEdition(t, a, owner, VSKBanlist, BanlistLocator(cid), 1, nil, ban, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	if st.MentionsEveryone(mentionRumor(author, "hey @everyone")) {
		t.Error("banned author pinged @everyone")
	}
}

func TestParseRoleMentionsCapAndValidation(t *testing.T) {
	ids := make([][32]byte, MaxRoleMentions+5)
	for i := range ids {
		ids[i] = [32]byte{byte(i + 1)}
	}
	rumor := mentionRumor(nostr.SecretKey{6}.Public(), "text", ids...)
	if got := ParseRoleMentions(rumor); len(got) != MaxRoleMentions {
		t.Errorf("parsed %d tags, want %d", len(got), MaxRoleMentions)
	}
	bad := nostr.Event{Kind: 9, Tags: nostr.Tags{{"role", "ABC"}, {"role", strings.Repeat("g", 64)}}}
	if got := ParseRoleMentions(bad); len(got) != 0 {
		t.Errorf("invalid role tag parsed: %x", got)
	}
}
