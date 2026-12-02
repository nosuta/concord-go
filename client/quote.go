package client

import (
	"context"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// QuoteRef names the message an inline quote replies to (NIP-C7): its rumor id
// and author. Concord has no public event for a rumor, so the q tag's relay
// hint is empty and its pubkey hint is the quoted author's, letting a reader
// that does not hold the quoted message still credit it.
type QuoteRef struct {
	ID     nostr.ID
	Author nostr.PubKey
}

// quoteTag builds the NIP-C7 "q" tag for an inline quote:
// ["q", <rumor id>, <relay hint>, <author>]. The relay hint is empty because
// Concord messages exist only inside encrypted chat wraps, never at a relay
// address the id could name.
func quoteTag(ref QuoteRef) nostr.Tag {
	return nostr.Tag{"q", ref.ID.Hex(), "", ref.Author.Hex()}
}

// quoteRefOf extracts an inline quote's target from a rumor's q tag, reporting
// false when the rumor carries none or the id is malformed.
func quoteRefOf(rumor nostr.Event) (QuoteRef, bool) {
	tag := rumor.Tags.Find("q")
	if tag == nil || len(tag) < 2 {
		return QuoteRef{}, false
	}
	id, err := nostr.IDFromHex(tag[1])
	if err != nil {
		return QuoteRef{}, false
	}
	ref := QuoteRef{ID: id}
	if len(tag) >= 4 {
		if pk, err := nostr.PubKeyFromHex(tag[3]); err == nil {
			ref.Author = pk
		}
	}
	return ref, true
}

// quoteOf returns a rumor's inline-quote target id and author, or the zero
// values for a plain message. It is the two-value form used when building a
// history or event view.
func quoteOf(rumor nostr.Event) (nostr.ID, nostr.PubKey) {
	ref, ok := quoteRefOf(rumor)
	if !ok {
		return nostr.ID{}, nostr.PubKey{}
	}
	return ref.ID, ref.Author
}

// SendMessageQuote seals and publishes a chat message that inline-quotes ref
// (NIP-C7 q tag). The message is an ordinary kind-9 timeline message, not a
// thread reply; a frontend renders the quoted author and excerpt above the
// body. It returns the outer wrap and the opened inner rumor, matching
// SendMessageRumor so the caller can reference the sent message by id.
func (s *Session) SendMessageQuote(ctx context.Context, channelID [32]byte, content string, at wire.Millis, ref QuoteRef) (nostr.Event, nostr.Event, error) {
	return s.sendChatRumor(ctx, channelID, s.client.chatKind(), content, at, nostr.Tags{quoteTag(ref)})
}

// SendMessageQuoteMedia is SendMessageQuote with NIP-92 `imeta` attachments:
// the message quotes ref and carries Blossom blobs.
func (s *Session) SendMessageQuoteMedia(ctx context.Context, channelID [32]byte, content string, at wire.Millis, ref QuoteRef, media []MediaAttachment) (nostr.Event, nostr.Event, error) {
	tags := append(nostr.Tags{quoteTag(ref)}, imetaTagsOf(media)...)
	return s.sendChatRumor(ctx, channelID, s.client.chatKind(), content, at, tags)
}
