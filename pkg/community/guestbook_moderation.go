package community

import (
	"strconv"
	"unicode"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// Moderation rumors on the Guestbook plane (CORD-04 §8, §10). A Timeout
// silences a member for a bounded window; a Nickname changes the name this
// Community shows for a member. Both are off-consensus and judged by the
// Roster as it stands, so a strip or ban undoes them on every reader.
const (
	// A timeout reaches at most 28 days past the rumor's own time (§8).
	MaxTimeoutSeconds  uint64 = 28 * 24 * 60 * 60
	MaxNicknameScalars        = 32
)

type timeoutEntry struct {
	until  uint64 // unix seconds, exclusive end of the window
	time   wire.Millis
	id     nostr.ID
	author nostr.PubKey
}

type nicknameEntry struct {
	name   string
	time   wire.Millis
	id     nostr.ID
	author nostr.PubKey
}

// singleTagValue reads a tag that must appear exactly once with one value.
func singleTagValue(rumor nostr.Event, key string) (string, bool) {
	var value string
	found := false
	for _, tag := range rumor.Tags {
		if len(tag) >= 2 && tag[0] == key {
			if found {
				return "", false
			}
			value, found = tag[1], true
		}
	}
	return value, found
}

func parseModerationTarget(rumor nostr.Event) (nostr.PubKey, error) {
	value, ok := singleTagValue(rumor, "p")
	if !ok {
		return nostr.PubKey{}, ErrGuestbookRumor
	}
	id, err := parseHex32EitherCase(value)
	if err != nil {
		return nostr.PubKey{}, ErrGuestbookRumor
	}
	return nostr.PubKey(id), nil
}

// applyTimeout folds a moderator's Timeout (CORD-04 §8). The signer must
// hold MODERATE_MEMBERS server-wide and strictly outrank the target, and
// (unless the owner acts) cite a synced Grant. A later Timeout with until=0
// lifts the window.
func (g *GuestbookFold) applyTimeout(rumor nostr.Event, t wire.Millis) error {
	target, err := parseModerationTarget(rumor)
	if err != nil || target == g.roster.owner {
		return ErrGuestbookRumor
	}
	untilRaw, ok := singleTagValue(rumor, "until")
	if !ok {
		return ErrGuestbookRumor
	}
	until, err := strconv.ParseUint(untilRaw, 10, 64)
	if err != nil {
		return ErrGuestbookRumor
	}
	// Cap at 28 days past the rumor's own time, judged against the rumor
	// so every reader agrees (§8).
	issued := uint64(t / 1000)
	if until > issued+MaxTimeoutSeconds {
		until = issued + MaxTimeoutSeconds
	}
	if _, banned := g.banned[rumor.PubKey]; banned {
		return nil
	}
	if !g.roster.CanAct(rumor.PubKey, target, PermModerateMembers) {
		return ErrUnauthorized
	}
	if rumor.PubKey != g.roster.owner {
		// The citation is a three-part tag; find it for the shared
		// block-until-synced validator.
		var vacTag nostr.Tag
		for _, tag := range rumor.Tags {
			if len(tag) >= 4 && tag[0] == "vac" {
				vacTag = tag
				break
			}
		}
		vac, ok := parseVacLenient(vacTag)
		if !ok || !g.kickCitationValid(rumor, &vac) {
			return ErrUnranked
		}
	}
	entry := timeoutEntry{until: until, time: t, id: rumor.ID, author: rumor.PubKey}
	if cur, ok := g.timeouts[target]; ok && !better(t, rumor.ID, cur.time, cur.id) {
		return nil
	}
	g.timeouts[target] = entry
	return nil
}

// TimeoutOf returns the live window for a member. A window with until=0
// (a lift) or one already elapsed reads as inactive.
func (g *GuestbookFold) TimeoutOf(member nostr.PubKey) (until uint64, active bool) {
	e, ok := g.timeouts[member]
	if !ok || e.until == 0 || e.until <= uint64(g.now/1000) {
		return 0, false
	}
	// Judged by the Roster as it stands: a stripped moderator's Timeout
	// comes undone on every reader (§8).
	if _, perms := g.roster.Rank(e.author); perms&PermModerateMembers == 0 && e.author != g.roster.owner {
		return 0, false
	}
	return e.until, true
}

// applyNickname folds a Nickname (CORD-04 §10). One's own name takes
// CHANGE_NICKNAME (including @everyone's bits, no citation needed); another
// member's takes MANAGE_NICKNAMES, a strict outrank and a Grant citation.
func (g *GuestbookFold) applyNickname(rumor nostr.Event, t wire.Millis) error {
	target, err := parseModerationTarget(rumor)
	if err != nil {
		return ErrGuestbookRumor
	}
	if _, banned := g.banned[rumor.PubKey]; banned {
		return nil
	}
	own := target == rumor.PubKey
	if target == g.roster.owner && !own {
		return ErrGuestbookRumor // nobody names the owner but the owner
	}
	if own {
		_, perms := g.roster.Rank(rumor.PubKey)
		if perms&PermChangeNickname == 0 {
			return ErrUnauthorized
		}
		if _, timedOut := g.TimeoutOf(rumor.PubKey); timedOut {
			return nil
		}
	} else {
		if !g.roster.CanAct(rumor.PubKey, target, PermManageNicknames) {
			return ErrUnauthorized
		}
		if rumor.PubKey != g.roster.owner {
			var vacTag nostr.Tag
			for _, tag := range rumor.Tags {
				if len(tag) >= 4 && tag[0] == "vac" {
					vacTag = tag
					break
				}
			}
			vac, ok := parseVacLenient(vacTag)
			if !ok || !g.kickCitationValid(rumor, &vac) {
				return ErrUnranked
			}
		}
	}
	name := rumor.Content
	for _, r := range name {
		if unicode.Is(unicode.Cc, r) {
			return ErrGuestbookRumor
		}
	}
	if len([]rune(name)) > MaxNicknameScalars {
		name = string([]rune(name)[:MaxNicknameScalars])
	}
	entry := nicknameEntry{name: name, time: t, id: rumor.ID, author: rumor.PubKey}
	if cur, ok := g.nicknames[target]; ok && !better(t, rumor.ID, cur.time, cur.id) {
		return nil
	}
	g.nicknames[target] = entry
	return nil
}

// Nickname returns the name this Community shows for a member, or "" when
// none stands. An own nickname stops showing while its author lacks
// CHANGE_NICKNAME or is timed out; it shows again if they regain it (§10).
func (g *GuestbookFold) Nickname(member nostr.PubKey) string {
	e, ok := g.nicknames[member]
	if !ok {
		return ""
	}
	if e.author == member {
		_, perms := g.roster.Rank(member)
		if perms&PermChangeNickname == 0 || e.name == "" {
			return ""
		}
		if _, timedOut := g.TimeoutOf(member); timedOut {
			return ""
		}
	} else if _, perms := g.roster.Rank(e.author); perms&PermManageNicknames == 0 && e.author != g.roster.owner {
		return ""
	}
	return e.name
}
