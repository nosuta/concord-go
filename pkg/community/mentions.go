package community

import (
	"strings"

	"github.com/nosuta/nostr"
)

// MaxRoleMentions is CORD-03 §3's cap on role tags in one message.
const MaxRoleMentions = 16

// KindEdit is the Chat-plane Edit rumor (CORD-02 Appendix B). An Edit never
// pings anew, even if a caller copies role tags into it (§8).
const KindEdit nostr.Kind = 3302

// RoleMention is a Role a message named and the details a notifier needs to
// render the ping (CORD-04 §8).
type RoleMention struct {
	RoleID [32]byte
	Name   string
	Color  uint32
}

// ParseRoleMentions reads the first MaxRoleMentions distinct, well-formed
// role tags. A tag must be 64 lowercase hex characters; anything else is
// skipped (§8). The order is tag order, which is what a reader uses for the
// cap.
func ParseRoleMentions(rumor nostr.Event) [][32]byte {
	if rumor.Kind == KindEdit {
		return nil
	}
	var out [][32]byte
	seen := map[[32]byte]bool{}
	for _, tag := range rumor.Tags {
		if len(tag) < 2 || tag[0] != "role" || len(out) == MaxRoleMentions {
			continue
		}
		id, err := parseHex32(tag[1]) // strict lowercase hex64
		if err != nil || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// mentionsEveryoneText reports whether content names @everyone as a token.
// The spelling is byte-exact, like a Role name (CORD-04 §8), and must not be
// embedded in an email-like or path token or continue as a longer identifier.
func mentionsEveryoneText(content string) bool {
	const token = "@everyone"
	for start := 0; ; {
		i := strings.Index(content[start:], token)
		if i < 0 {
			return false
		}
		i += start
		end := i + len(token)
		if (i == 0 || !mentionTokenByte(content[i-1])) &&
			(end == len(content) || !mentionTokenByte(content[end])) {
			return true
		}
		start = i + 1
	}
}

func mentionTokenByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' ||
		b >= '0' && b <= '9' || b == '_' || b == '/' || b == '@'
}

// MentionsEveryone reports whether rumor carries an effective @everyone ping:
// the text names @everyone and the author holds MENTION_EVERYONE server-wide
// (the owner always does) — CORD-04 §3. A banned author's post and an Edit
// never ping anew (CORD-04 §8).
func (s *State) MentionsEveryone(rumor nostr.Event) bool {
	if rumor.Kind == KindEdit || s.Bans.Banned(rumor.PubKey) {
		return false
	}
	if !mentionsEveryoneText(rumor.Content) {
		return false
	}
	if rumor.PubKey == s.Access.Identity.Owner {
		return true
	}
	_, authorPerms := s.Roster.Rank(rumor.PubKey)
	return authorPerms&PermMentionEveryone != 0
}

// RoleMentions returns the mentions that should notify reader. A role tag
// only counts when the text beside it names the Role as "@" followed by its
// CURRENT name byte for byte (so a stripped or renamed Role never pings
// unseen). The Role must stand and the reader must hold it; the author must
// not be banned, and either the Role is mentionable or the author holds
// MENTION_EVERYONE server-wide (the owner always does) — CORD-04 §8.
func (s *State) RoleMentions(rumor nostr.Event, reader nostr.PubKey) []RoleMention {
	ids := ParseRoleMentions(rumor)
	if len(ids) == 0 || s.Bans.Banned(rumor.PubKey) {
		return nil
	}
	stands := map[[32]byte]Role{}
	for _, role := range s.Roster.Roles() {
		stands[role.RoleID] = role
	}
	held := map[[32]byte]bool{}
	if reader == s.Access.Identity.Owner {
		// The owner outranks and effectively holds every Role (§3), but
		// MemberRoles returns nothing for them by definition.
		for id := range stands {
			held[id] = true
		}
	}
	for _, role := range s.Roster.MemberRoles(reader) {
		held[role.RoleID] = true
	}
	_, authorPerms := s.Roster.Rank(rumor.PubKey)
	mentionEveryone := rumor.PubKey == s.Access.Identity.Owner || authorPerms&PermMentionEveryone != 0

	var out []RoleMention
	for _, id := range ids {
		role, ok := stands[id]
		if !ok || role.Deleted || !held[id] {
			continue
		}
		if !role.Mentionable && !mentionEveryone {
			continue
		}
		if !strings.Contains(rumor.Content, "@"+role.Name) {
			continue
		}
		out = append(out, RoleMention{RoleID: id, Name: role.Name, Color: role.Color})
	}
	return out
}
