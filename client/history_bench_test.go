package client

import (
	"context"
	"fmt"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store/sqlitestore"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// benchStore opens an in-memory SQLite store so a benchmark measures the real
// decode path (canonical-JSON parse per row), not MemStore's no-decode map.
func benchStore(b *testing.B) *sqlitestore.Store {
	b.Helper()
	mem, err := sqlitestore.Open(":memory:")
	if err != nil {
		b.Fatalf("open store: %v", err)
	}
	b.Cleanup(func() { _ = mem.Close() })
	return mem
}

// historyBenchSession builds a session with one channel holding `messages`
// real chat wraps, so a benchmark measures the actual NIP-44 + Schnorr cost of
// the read path rather than a stub. It returns the session and channel id.
func historyBenchSession(b *testing.B, messages int) (*Session, [32]byte) {
	b.Helper()
	mem := benchStore(b)
	c, err := New(Config{Pool: newFakePool(), Store: mem})
	if err != nil {
		b.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{91})
	if err != nil {
		b.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{7}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		b.Fatalf("create: %v", err)
	}
	ctx := context.Background()
	for i := 0; i < messages; i++ {
		at := wire.Millis(1_700_000_000_000 + int64(i)*1000)
		if _, err := session.SendMessage(ctx, channelID, fmt.Sprintf("message %d", i), at); err != nil {
			b.Fatalf("send %d: %v", i, err)
		}
	}
	return session, channelID
}

// BenchmarkHistoryWarm measures a warm channel open (the newest 50 messages)
// and reports the wraps it decrypted via the stream census. Before STORE_TODO
// S2 the first read decrypts the page window; the intent is that after S2 a
// repeat read decrypts none.
func BenchmarkHistoryWarm(b *testing.B) {
	session, channelID := historyBenchSession(b, DefaultChannelHistoryPage)
	ctx := context.Background()
	// One cold read populates the persisted rumors; the loop then measures the
	// warm read, which STORE_TODO S2 should make crypto-free.
	coldBefore, _ := stream.OpenEventStats()
	if _, err := session.History(ctx, channelID, 50); err != nil {
		b.Fatalf("cold history: %v", err)
	}
	coldAfter, _ := stream.OpenEventStats()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		before, beforeNs := stream.OpenEventStats()
		if _, err := session.History(ctx, channelID, 50); err != nil {
			b.Fatalf("history: %v", err)
		}
		after, afterNs := stream.OpenEventStats()
		b.ReportMetric(float64(after-before), "opens/op")
		b.ReportMetric(float64(afterNs-beforeNs)/1e6, "decrypt_ms/op")
	}
	b.ReportMetric(float64(coldAfter-coldBefore), "cold_opens")
}

// BenchmarkRecentMessages measures the merged "All messages" read across a
// handful of channels, the other read path STORE_TODO S2/S4 target.
func BenchmarkRecentMessages(b *testing.B) {
	mem := benchStore(b)
	c, err := New(Config{Pool: newFakePool(), Store: mem})
	if err != nil {
		b.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{92})
	if err != nil {
		b.Fatalf("add account: %v", err)
	}
	channels := make([]community.Channel, 6)
	for i := range channels {
		channels[i] = community.Channel{ID: [32]byte{byte(i + 1)}}
	}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: channels})
	if err != nil {
		b.Fatalf("create: %v", err)
	}
	ctx := context.Background()
	for i, ch := range channels {
		for j := 0; j < 40; j++ {
			at := wire.Millis(1_700_000_000_000 + int64(i*40+j)*1000)
			if _, err := session.SendMessage(ctx, ch.ID, fmt.Sprintf("c%d m%d", i, j), at); err != nil {
				b.Fatalf("send: %v", err)
			}
		}
	}
	b.ReportAllocs()
	// Cold read first so the loop measures the warm path (S2/S4).
	coldBefore, _ := stream.OpenEventStats()
	if _, err := session.RecentMessages(ctx, 50); err != nil {
		b.Fatalf("cold recent: %v", err)
	}
	coldAfter, _ := stream.OpenEventStats()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		before, beforeNs := stream.OpenEventStats()
		if _, err := session.RecentMessages(ctx, 50); err != nil {
			b.Fatalf("recent: %v", err)
		}
		after, afterNs := stream.OpenEventStats()
		b.ReportMetric(float64(after-before), "opens/op")
		b.ReportMetric(float64(afterNs-beforeNs)/1e6, "decrypt_ms/op")
	}
	b.ReportMetric(float64(coldAfter-coldBefore), "cold_opens")
}
