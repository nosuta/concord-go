package invite

import (
	"errors"
	"fmt"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// ErrExpired reports a link whose expires_at has passed: the preview still
// renders, joining refuses (CORD-05 §1).
var ErrExpired = errors.New("invite: link has expired")

// CanJoin enforces the bundle's optional expiry. nowMillis and ExpiresAt are
// both unix milliseconds; a zero ExpiresAt never expires.
func (b Bundle) CanJoin(nowMillis int64) error {
	if err := b.Validate(); err != nil {
		return err
	}
	if b.ExpiresAt != 0 && nowMillis >= b.ExpiresAt {
		return ErrExpired
	}
	return nil
}

// Attribution renders the optional Guestbook Join tag echoing the bundle's
// creator and label (CORD-05 §1): ["invite", creator npub hex, label]. A
// bundle naming no creator yields no tag.
func (b Bundle) Attribution() nostr.Tag {
	if b.Creator == nil {
		return nil
	}
	return nostr.Tag{"invite", b.Creator.Hex(), b.Label}
}

// JoinRumor builds the self-signed Guestbook Join an accepting joiner
// publishes, echoing the invite's attribution so per-link counts are
// possible (CORD-02 §5, CORD-05 §1).
func JoinRumor(b Bundle, member nostr.SecretKey, at wire.Millis) (nostr.Event, error) {
	if err := b.Validate(); err != nil {
		return nostr.Event{}, err
	}
	if at < 0 {
		return nostr.Event{}, fmt.Errorf("%w: negative timestamp", ErrInviteList)
	}
	tags := nostr.Tags{wire.MS(at)}
	if attr := b.Attribution(); attr != nil {
		tags = append(tags, attr)
	}
	rumor := nostr.Event{
		Kind:      community.KindJoinLeave,
		PubKey:    member.Public(),
		CreatedAt: nostr.Timestamp(at / 1000),
		Content:   "join",
		Tags:      tags,
	}
	rumor.ID = rumor.GetID()
	return rumor, nil
}
