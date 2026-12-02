package sqlitestore_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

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
