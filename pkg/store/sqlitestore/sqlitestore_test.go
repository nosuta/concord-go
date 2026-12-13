package sqlitestore_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/store/sqlitestore"
	"github.com/nosuta/concord-go/pkg/store/storetest"
	"github.com/nosuta/nostr"
)

func TestSQLiteStore(t *testing.T) {
	storetest.Run(t, func(t *testing.T) (store.Store, func()) {
		path := filepath.Join(t.TempDir(), "concord.db")
		s, err := sqlitestore.Open(path)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		return s, func() { _ = s.Close() }
	})
}

func TestSQLiteStoreMigratesV1AddsRumorColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.db")
	ctx := context.Background()
	scope := store.Scope{Community: [32]byte{4}, Address: nostr.SecretKey{8}.Public()}
	sk := nostr.SecretKey{8}
	evt := nostr.Event{
		Kind:      nostr.KindGiftWrap,
		PubKey:    sk.Public(),
		CreatedAt: 42,
		Content:   "v1 wrap",
		Tags:      nostr.Tags{},
	}
	if err := evt.Sign(sk); err != nil {
		t.Fatalf("sign: %v", err)
	}

	// Hand-build a v1 database: the events table has no rumor column.
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	stmts := []string{
		`CREATE TABLE events (community BLOB NOT NULL, address BLOB NOT NULL, id BLOB NOT NULL,
            kind INTEGER NOT NULL, pubkey BLOB NOT NULL, created_at INTEGER NOT NULL, event BLOB NOT NULL,
            PRIMARY KEY (address, id)) WITHOUT ROWID`,
		`CREATE TABLE cursors (community BLOB NOT NULL, address BLOB NOT NULL, cursor INTEGER NOT NULL,
            PRIMARY KEY (community, address)) WITHOUT ROWID`,
		`CREATE TABLE blobs (key TEXT PRIMARY KEY, value BLOB NOT NULL) WITHOUT ROWID`,
		`PRAGMA user_version = 1`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("v1 schema: %v", err)
		}
	}
	if _, err := db.Exec(
		`INSERT INTO events (community, address, id, kind, pubkey, created_at, event) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		scope.Community[:], scope.Address[:], evt.ID[:], int64(evt.Kind), evt.PubKey[:], int64(evt.CreatedAt), evt.String(),
	); err != nil {
		t.Fatalf("v1 insert: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}

	// Opening migrates the schema and adds the rumor column; the old row reads
	// without a rumor and can then be filled.
	s, err := sqlitestore.Open(path)
	if err != nil {
		t.Fatalf("migrate open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	rows, err := s.QueryScopes(ctx, []store.ScopeQuery{{Scope: scope, Query: store.Query{}}})
	if err != nil {
		t.Fatalf("query after migrate: %v", err)
	}
	if len(rows) != 1 || len(rows[0]) != 1 || rows[0][0].HasRumor {
		t.Fatalf("v1 row = %#v, want one row without a rumor", rows)
	}
	rumor := nostr.Event{Kind: 1, PubKey: sk.Public(), CreatedAt: 42, Content: "rumor", Tags: nostr.Tags{}}
	if err := rumor.Sign(sk); err != nil {
		t.Fatalf("sign rumor: %v", err)
	}
	if err := s.PutRumors(ctx, store.Rumor{Scope: scope, ID: evt.ID, Event: rumor}); err != nil {
		t.Fatalf("put rumor after migrate: %v", err)
	}
	rows, _ = s.QueryScopes(ctx, []store.ScopeQuery{{Scope: scope, Query: store.Query{}}})
	if len(rows) != 1 || len(rows[0]) != 1 || !rows[0][0].HasRumor || rows[0][0].Rumor.Content != "rumor" {
		t.Fatalf("rumor after migrate = %#v, want cached", rows)
	}
}

func TestSQLiteStorePrunesHistoryAndExpiry(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "prune.db")
	s, err := sqlitestore.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	scope := store.Scope{Community: [32]byte{5}, Address: nostr.SecretKey{11}.Public()}
	sk := nostr.SecretKey{11}

	put := func(createdAt int64, content string, expiration string) {
		tags := nostr.Tags{}
		if expiration != "" {
			tags = append(tags, nostr.Tag{"expiration", expiration})
		}
		evt := nostr.Event{Kind: 1, PubKey: sk.Public(), CreatedAt: nostr.Timestamp(createdAt), Content: content, Tags: tags}
		if err := evt.Sign(sk); err != nil {
			t.Fatalf("sign %s: %v", content, err)
		}
		if err := s.Put(ctx, store.Event{Scope: scope, Event: evt}); err != nil {
			t.Fatalf("put %s: %v", content, err)
		}
	}

	// 100, 101, 102, 102, 103: keeping the newest three preserves the whole
	// boundary second, so only 100 and 101 are removed.
	put(100, "a", "")
	put(101, "b", "")
	put(102, "c", "")
	put(102, "d", "")
	put(103, "e", "")
	removed, err := s.TrimHistory(ctx, scope, 3)
	if err != nil || removed != 2 {
		t.Fatalf("TrimHistory = %d, %v; want 2", removed, err)
	}
	left, err := s.Query(ctx, scope, store.Query{})
	if err != nil {
		t.Fatalf("query after trim: %v", err)
	}
	if len(left) != 3 {
		t.Fatalf("after trim rows = %d, want 3", len(left))
	}
	for _, evt := range left {
		if evt.CreatedAt < 102 {
			t.Fatalf("trim kept %d, want >= 102", evt.CreatedAt)
		}
	}
	// Fewer rows than the keep count is a no-op.
	if removed, err := s.TrimHistory(ctx, scope, 10); err != nil || removed != 0 {
		t.Fatalf("TrimHistory keep=10 = %d, %v; want 0", removed, err)
	}

	// An expired event is deleted without decoding callers; a live one stays.
	put(200, "expired", "150")
	put(201, "live", "1000")
	removed, err = s.PurgeExpired(ctx, scope, time.Unix(300, 0))
	if err != nil || removed != 1 {
		t.Fatalf("PurgeExpired = %d, %v; want 1", removed, err)
	}
	if removed, err := s.PurgeExpired(ctx, scope, time.Unix(300, 0)); err != nil || removed != 0 {
		t.Fatalf("second PurgeExpired = %d, %v; want 0", removed, err)
	}
}

func TestSQLiteStorePurgesLegacyRowsAfterMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy-expiry.db")
	scope := store.Scope{Community: [32]byte{6}, Address: nostr.SecretKey{12}.Public()}
	sk := nostr.SecretKey{12}
	sign := func(createdAt int64, expiration string) nostr.Event {
		tags := nostr.Tags{}
		if expiration != "" {
			tags = append(tags, nostr.Tag{"expiration", expiration})
		}
		evt := nostr.Event{Kind: 1, PubKey: sk.Public(), CreatedAt: nostr.Timestamp(createdAt), Content: "x", Tags: tags}
		if err := evt.Sign(sk); err != nil {
			t.Fatalf("sign: %v", err)
		}
		return evt
	}
	expired, live := sign(10, "100"), sign(11, "")

	// Hand-build a v2 database: events has rumor but no expires_at, and both
	// rows predate the classification.
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	for _, stmt := range []string{
		`CREATE TABLE events (community BLOB NOT NULL, address BLOB NOT NULL, id BLOB NOT NULL,
            kind INTEGER NOT NULL, pubkey BLOB NOT NULL, created_at INTEGER NOT NULL, event BLOB NOT NULL,
            rumor BLOB, PRIMARY KEY (address, id)) WITHOUT ROWID`,
		`CREATE TABLE cursors (community BLOB NOT NULL, address BLOB NOT NULL, cursor INTEGER NOT NULL,
            PRIMARY KEY (community, address)) WITHOUT ROWID`,
		`CREATE TABLE blobs (key TEXT PRIMARY KEY, value BLOB NOT NULL) WITHOUT ROWID`,
		`PRAGMA user_version = 2`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("v2 schema: %v", err)
		}
	}
	for _, evt := range []nostr.Event{expired, live} {
		if _, err := db.Exec(
			`INSERT INTO events (community, address, id, kind, pubkey, created_at, event) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			scope.Community[:], scope.Address[:], evt.ID[:], int64(evt.Kind), evt.PubKey[:], int64(evt.CreatedAt), evt.String(),
		); err != nil {
			t.Fatalf("legacy insert: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}

	s, err := sqlitestore.Open(path)
	if err != nil {
		t.Fatalf("migrate open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	removed, err := s.PurgeExpired(ctx, scope, time.Unix(200, 0))
	if err != nil || removed != 1 {
		t.Fatalf("legacy PurgeExpired = %d, %v; want 1", removed, err)
	}
	left, err := s.Query(ctx, scope, store.Query{})
	if err != nil {
		t.Fatalf("query after legacy purge: %v", err)
	}
	if len(left) != 1 || left[0].ID != live.ID {
		t.Fatalf("legacy purge left %#v, want only the live row", left)
	}
}

func TestSQLiteStoreLooksUpRumorByID(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rumor-index.db")
	s, err := sqlitestore.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	scope := store.Scope{Community: [32]byte{7}, Address: nostr.SecretKey{13}.Public()}
	sk := nostr.SecretKey{13}
	wrap := nostr.Event{Kind: nostr.KindGiftWrap, PubKey: sk.Public(), CreatedAt: 10, Content: "wrap", Tags: nostr.Tags{}}
	if err := wrap.Sign(sk); err != nil {
		t.Fatalf("sign wrap: %v", err)
	}
	rumor := nostr.Event{Kind: 1, PubKey: sk.Public(), CreatedAt: 10, Content: "hello", Tags: nostr.Tags{}}
	if err := rumor.Sign(sk); err != nil {
		t.Fatalf("sign rumor: %v", err)
	}
	if err := s.Put(ctx, store.Event{Scope: scope, Event: wrap}); err != nil {
		t.Fatalf("put wrap: %v", err)
	}
	if err := s.PutRumors(ctx, store.Rumor{Scope: scope, ID: wrap.ID, Event: rumor}); err != nil {
		t.Fatalf("put rumor: %v", err)
	}
	got, ok, err := s.RumorByID(ctx, scope, rumor.ID)
	if err != nil || !ok {
		t.Fatalf("RumorByID = %v, %v; want found", ok, err)
	}
	if !got.HasRumor || got.Rumor.Content != "hello" || got.Event.ID != wrap.ID {
		t.Fatalf("RumorByID row = %#v", got)
	}
	if _, ok, err := s.RumorByID(ctx, scope, nostr.ID{99}); err != nil || ok {
		t.Fatalf("missing RumorByID = %v, %v; want not found", ok, err)
	}
}

func TestSQLiteStoreBackfillsRumorIDsOnMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy-rumor-index.db")
	scope := store.Scope{Community: [32]byte{8}, Address: nostr.SecretKey{14}.Public()}
	sk := nostr.SecretKey{14}
	wrap := nostr.Event{Kind: nostr.KindGiftWrap, PubKey: sk.Public(), CreatedAt: 20, Content: "wrap", Tags: nostr.Tags{}}
	if err := wrap.Sign(sk); err != nil {
		t.Fatalf("sign wrap: %v", err)
	}
	rumor := nostr.Event{Kind: 1, PubKey: sk.Public(), CreatedAt: 20, Content: "cached", Tags: nostr.Tags{}}
	if err := rumor.Sign(sk); err != nil {
		t.Fatalf("sign rumor: %v", err)
	}

	// A v2 database has a rumor column but no rumor_id, so the index must be
	// built from the cached rumor when it opens.
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	for _, stmt := range []string{
		`CREATE TABLE events (community BLOB NOT NULL, address BLOB NOT NULL, id BLOB NOT NULL,
            kind INTEGER NOT NULL, pubkey BLOB NOT NULL, created_at INTEGER NOT NULL, event BLOB NOT NULL,
            rumor BLOB, PRIMARY KEY (address, id)) WITHOUT ROWID`,
		`CREATE TABLE cursors (community BLOB NOT NULL, address BLOB NOT NULL, cursor INTEGER NOT NULL,
            PRIMARY KEY (community, address)) WITHOUT ROWID`,
		`CREATE TABLE blobs (key TEXT PRIMARY KEY, value BLOB NOT NULL) WITHOUT ROWID`,
		`PRAGMA user_version = 2`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("v2 schema: %v", err)
		}
	}
	if _, err := db.Exec(
		`INSERT INTO events (community, address, id, kind, pubkey, created_at, event, rumor) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		scope.Community[:], scope.Address[:], wrap.ID[:], int64(wrap.Kind), wrap.PubKey[:], int64(wrap.CreatedAt), wrap.String(), rumor.String(),
	); err != nil {
		t.Fatalf("legacy insert: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}

	s, err := sqlitestore.Open(path)
	if err != nil {
		t.Fatalf("migrate open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	got, ok, err := s.RumorByID(ctx, scope, rumor.ID)
	if err != nil || !ok {
		t.Fatalf("backfilled RumorByID = %v, %v; want found", ok, err)
	}
	if got.Rumor.Content != "cached" {
		t.Fatalf("backfilled rumor = %q, want cached", got.Rumor.Content)
	}
}

func TestSQLiteStoreReadsBlobRanges(t *testing.T) {
	ctx := context.Background()
	s, err := sqlitestore.Open(filepath.Join(t.TempDir(), "blob-range.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	data := make([]byte, 10000)
	for i := range data {
		data[i] = byte(i % 251)
	}
	const key = "concord/media/range"
	if err := s.PutBlob(ctx, key, data); err != nil {
		t.Fatalf("put blob: %v", err)
	}
	size, found, err := s.BlobSize(ctx, key)
	if err != nil || !found || size != int64(len(data)) {
		t.Fatalf("BlobSize = %d, %v, %v; want %d, true", size, found, err, len(data))
	}

	var got []byte
	buf := make([]byte, 3333)
	for off := int64(0); ; {
		n, readErr := s.ReadBlobAt(ctx, key, off, buf)
		got = append(got, buf[:n]...)
		off += int64(n)
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			t.Fatalf("ReadBlobAt: %v", readErr)
		}
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("range read returned %d bytes that differ from the blob", len(got))
	}

	if _, found, err := s.BlobSize(ctx, "missing"); err != nil || found {
		t.Fatalf("missing BlobSize = %v, %v; want not found", found, err)
	}
	if n, err := s.ReadBlobAt(ctx, "missing", 0, buf); !errors.Is(err, io.EOF) || n != 0 {
		t.Fatalf("missing ReadBlobAt = %d, %v; want 0, EOF", n, err)
	}
}

func TestSQLiteStorePersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "concord.db")
	ctx := context.Background()
	scope := store.Scope{Community: [32]byte{3}, Address: nostr.SecretKey{7}.Public()}

	sk := nostr.SecretKey{7}
	evt := nostr.Event{
		Kind:      nostr.KindGiftWrap,
		PubKey:    sk.Public(),
		CreatedAt: 1234,
		Content:   "persisted",
		Tags:      nostr.Tags{},
	}
	if err := evt.Sign(sk); err != nil {
		t.Fatalf("sign: %v", err)
	}

	first, err := sqlitestore.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := first.Put(ctx, store.Event{Scope: scope, Event: evt}); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := first.SetCursor(ctx, scope, 1234); err != nil {
		t.Fatalf("set cursor: %v", err)
	}
	if err := first.PutBlob(ctx, "access", []byte("secret")); err != nil {
		t.Fatalf("put blob: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	second, err := sqlitestore.Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })

	got, ok, err := second.Get(ctx, scope, evt.ID)
	if err != nil || !ok {
		t.Fatalf("get after reopen = %v, %v", ok, err)
	}
	if got.Content != "persisted" || got.CreatedAt != 1234 || got.ID != evt.ID || !got.CheckID() {
		t.Fatalf("event did not round-trip: %+v", got)
	}
	if cursor, _ := second.Cursor(ctx, scope); cursor != 1234 {
		t.Fatalf("cursor after reopen = %d, want 1234", cursor)
	}
	if value, ok, _ := second.Blob(ctx, "access"); !ok || string(value) != "secret" {
		t.Fatalf("blob after reopen = %q, %v", value, ok)
	}
}
