package community

import (
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// KindTimerNotice is the Chat-plane rumour staff post after changing the
// Community's disappearing-messages timer (CORD-08 §4).
const KindTimerNotice nostr.Kind = 1740

// TagTimer carries the timer in seconds; "0" means turned off.
const TagTimer = "timer"

// TimerNoticeRumor builds the informational notice a staff member posts into
// one Channel after editing message_expiration. It is an ordinary Chat rumor
// (channel/epoch bound, ms-stamped) and never carries an expiration itself.
func TimerNoticeRumor(actor nostr.PubKey, channelID [32]byte, epoch, timerSeconds uint64, at wire.Millis) (nostr.Event, error) {
	if at < 0 {
		return nostr.Event{}, ErrTimestamp
	}
	rumor := nostr.Event{
		Kind:      KindTimerNotice,
		PubKey:    actor,
		CreatedAt: nostr.Timestamp(at / 1000),
		Content:   "",
		Tags: nostr.Tags{
			{"channel", hex32(channelID)},
			{"epoch", wire.TagNumber(epoch)},
			{TagTimer, wire.TagNumber(timerSeconds)},
			wire.MS(at),
		},
	}
	rumor.ID = rumor.GetID()
	return rumor, nil
}

// TimerOf reads the timer-seconds value from a timer notice.
func TimerOf(rumor nostr.Event) (uint64, bool) {
	for _, tag := range rumor.Tags {
		if len(tag) != 2 || tag[0] != TagTimer {
			continue
		}
		n, err := wire.ParseTagNumber(tag[1])
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return 0, false
}
