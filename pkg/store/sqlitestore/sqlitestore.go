// Package sqlitestore is the default durable store.Store implementation,
// backed by pure-Go SQLite (modernc.org/sqlite, no CGO). Events are stored in
// the compact binary encoding of pkg/store/codec (legacy canonical-JSON rows
// still decode); cursor and blob tables back differential sync and engine
// state.
package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/nosuta/concord-go/pkg/ephemeral"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/store/codec"
	"github.com/nosuta/nostr"
)

// schemaVersion is bumped whenever the on-disk layout changes. v2 added the
// cached decrypted-rumor column to events (STORE_TODO S2); v3 adds expires_at
// so expired chat wraps can be purged without decoding every row.
const schemaVersion = 3

// schemaStatements is the on-disk layout, split into one statement per
// element. The web (OPFS) driver compiles only the first statement of a
// multi-statement Exec, so each CREATE must be issued separately or the later
// tables (cursors, blobs) are silently skipped.
//
// Tables are created before columns are migrated and indexes last: an index on
// a column an older table does not have yet would fail.
var schemaTables = []string{
	`CREATE TABLE IF NOT EXISTS events (
    community  BLOB    NOT NULL,
    address    BLOB    NOT NULL,
    id         BLOB    NOT NULL,
    kind       INTEGER NOT NULL,
    pubkey     BLOB    NOT NULL,
    created_at INTEGER NOT NULL,
    event      BLOB    NOT NULL,
    rumor      BLOB,
    rumor_id   BLOB,
    expires_at INTEGER,
    PRIMARY KEY (address, id)
) WITHOUT ROWID`,
	`CREATE TABLE IF NOT EXISTS cursors (
    community BLOB    NOT NULL,
    address   BLOB    NOT NULL,
    cursor    INTEGER NOT NULL,
    PRIMARY KEY (community, address)
) WITHOUT ROWID`,
	`CREATE TABLE IF NOT EXISTS blobs (
    key   TEXT PRIMARY KEY,
    value BLOB NOT NULL
) WITHOUT ROWID`,
}

var schemaIndexes = []string{
	`CREATE INDEX IF NOT EXISTS events_by_created ON events(address, created_at)`,
	`CREATE INDEX IF NOT EXISTS events_by_community ON events(community, created_at)`,
	`CREATE INDEX IF NOT EXISTS events_by_rumor ON events(address, rumor_id)`,
}

// Store is a SQLite-backed store.Store. It is safe for concurrent use.
type Store struct {
	mu     sync.Mutex
	db     *sql.DB
	closed bool
}

// Open opens (creating if needed) the database at path and applies the
// schema. Pass ":memory:" for an ephemeral store backed by a single
// connection.
func Open(path string) (*Store, error) {
	dsn := path
	if path == ":memory:" {
		dsn = "file::memory:"
	} else if !strings.HasPrefix(path, "file:") {
		dsn = "file:" + path
	}
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	dsn += separator + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: open: %w", err)
	}
	// SQLite serializes writers; a single connection keeps :memory: stores
	// coherent and avoids lock churn for the small local workloads Concord
	// produces. database/sql still queues concurrent callers safely.
	db.SetMaxOpenConns(1)

	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// OpenDB wraps an existing database handle in a Store, applying the schema.
// The handle's driver is the caller's choice; OpenDB limits the pool to one
// connection (SQLite serialises writers) and takes ownership, so Store.Close
// closes the handle. It exists so a frontend can reuse a database opened by
// another layer — for example godash's sqlite abstraction, which selects the
// driver per platform (modernc on native, go-wasmsqlite + OPFS on web).
func OpenDB(db *sql.DB) (*Store, error) {
	if db == nil {
		return nil, errors.New("sqlitestore: nil database handle")
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		return nil, err
	}
	return s, nil
}

// migrate applies the schema, refusing databases written by a newer version.
func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("sqlitestore: read user_version: %w", err)
	}
	if version > schemaVersion {
		return fmt.Errorf("sqlitestore: database schema v%d is newer than supported v%d", version, schemaVersion)
	}
	for i, statement := range schemaTables {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("sqlitestore: apply schema statement %d: %w", i, err)
		}
	}
	// A database created before v2 has the events table without the cached
	// rumor column, and one before v3 lacks expires_at and rumor_id; CREATE
	// TABLE IF NOT EXISTS is a no-op on them, so add the columns explicitly.
	// Old rows keep a NULL rumor and a NULL expires_at, both filled lazily; a
	// pre-existing rumor is indexed once by backfillRumorIDs.
	addedRumorID, err := s.ensureEventsColumns(ctx)
	if err != nil {
		return err
	}
	if addedRumorID {
		if err := s.backfillRumorIDs(ctx); err != nil {
			return err
		}
	}
	for i, statement := range schemaIndexes {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("sqlitestore: apply schema index %d: %w", i, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return fmt.Errorf("sqlitestore: set user_version: %w", err)
	}
	return nil
}

// ensureEventsColumns adds the columns introduced after v1 to an events table
// created by an older version. Each ALTER is a no-op when the column exists.
// It reports whether rumor_id was just added, so the caller can index the
// rumors already cached without one.
func (s *Store) ensureEventsColumns(ctx context.Context) (addedRumorID bool, err error) {
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info(events)")
	if err != nil {
		return false, fmt.Errorf("sqlitestore: table_info(events): %w", err)
	}
	defer rows.Close()
	hasRumor, hasExpires, hasRumorID := false, false, false
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return false, fmt.Errorf("sqlitestore: scan table_info: %w", err)
		}
		switch name {
		case "rumor":
			hasRumor = true
		case "expires_at":
			hasExpires = true
		case "rumor_id":
			hasRumorID = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("sqlitestore: table_info rows: %w", err)
	}
	if !hasRumor {
		if _, err := s.db.ExecContext(ctx, "ALTER TABLE events ADD COLUMN rumor BLOB"); err != nil {
			return false, fmt.Errorf("sqlitestore: add rumor column: %w", err)
		}
	}
	if !hasExpires {
		if _, err := s.db.ExecContext(ctx, "ALTER TABLE events ADD COLUMN expires_at INTEGER"); err != nil {
			return false, fmt.Errorf("sqlitestore: add expires_at column: %w", err)
		}
	}
	if !hasRumorID {
		if _, err := s.db.ExecContext(ctx, "ALTER TABLE events ADD COLUMN rumor_id BLOB"); err != nil {
			return false, fmt.Errorf("sqlitestore: add rumor_id column: %w", err)
		}
		return true, nil
	}
	return false, nil
}

// backfillRumorIDBatch bounds the rows indexed per statement during the
// one-time rumor_id backfill.
const backfillRumorIDBatch = 500

// backfillRumorIDs indexes the rumors cached by an older schema. It decodes a
// small batch at a time so opening an upgraded database never holds more than
// a few hundred events in memory.
func (s *Store) backfillRumorIDs(ctx context.Context) error {
	for {
		rows, err := s.db.QueryContext(ctx,
			`SELECT community, address, id, rumor FROM events
			  WHERE rumor IS NOT NULL AND rumor_id IS NULL
			  LIMIT ?`, backfillRumorIDBatch)
		if err != nil {
			return fmt.Errorf("sqlitestore: scan rumor backfill: %w", err)
		}
		type backfill struct {
			community, address, id, rumorID []byte
		}
		var batch []backfill
		for rows.Next() {
			var (
				community []byte
				address   []byte
				id        []byte
				raw       []byte
			)
			if err := rows.Scan(&community, &address, &id, &raw); err != nil {
				rows.Close()
				return fmt.Errorf("sqlitestore: scan rumor backfill row: %w", err)
			}
			evt, derr := decode(raw)
			if derr != nil {
				// A corrupt cached rumor is not worth failing the open; mark it
				// with a zero id so the batch makes progress.
				batch = append(batch, backfill{community: community, address: address, id: id, rumorID: make([]byte, 32)})
				continue
			}
			rid := evt.ID
			batch = append(batch, backfill{community: community, address: address, id: id, rumorID: rid[:]})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("sqlitestore: scan rumor backfill rows: %w", err)
		}
		rows.Close()
		if len(batch) == 0 {
			return nil
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("sqlitestore: begin rumor backfill: %w", err)
		}
		stmt, err := tx.PrepareContext(ctx,
			`UPDATE events SET rumor_id = ? WHERE community = ? AND address = ? AND id = ?`)
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("sqlitestore: prepare rumor backfill: %w", err)
		}
		for _, b := range batch {
			if _, err := stmt.ExecContext(ctx, b.rumorID, b.community, b.address, b.id); err != nil {
				stmt.Close()
				_ = tx.Rollback()
				return fmt.Errorf("sqlitestore: backfill rumor id: %w", err)
			}
		}
		stmt.Close()
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("sqlitestore: commit rumor backfill: %w", err)
		}
		if len(batch) < backfillRumorIDBatch {
			return nil
		}
	}
}

func (s *Store) handle() (*sql.DB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, store.ErrClosed
	}
	return s.db, nil
}

// Put stores events idempotently in one transaction.
func (s *Store) Put(ctx context.Context, events ...store.Event) error {
	_, err := s.put(ctx, events, true)
	return err
}

// PutNew stores events idempotently in one transaction and reports how many
// were not already present, so a syncer can count new events without a Has
// round-trip per event.
func (s *Store) PutNew(ctx context.Context, events ...store.Event) (int, error) {
	return s.put(ctx, events, false)
}

// put writes events in one transaction, replacing existing rows when replace
// is set and ignoring them otherwise, and returns the number of rows inserted.
func (s *Store) put(ctx context.Context, events []store.Event, replace bool) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}
	db, err := s.handle()
	if err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("sqlitestore: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Replace must not drop a cached rumor, so it is an UPSERT that leaves the
	// rumor column untouched rather than INSERT OR REPLACE (which deletes and
	// re-inserts the row). PutNew keeps INSERT OR IGNORE so it reports the count
	// of genuinely new rows.
	const insertColumns = `(community, address, id, kind, pubkey, created_at, event, expires_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	statement := "INSERT OR IGNORE INTO events " + insertColumns
	if replace {
		statement = `INSERT INTO events ` + insertColumns + `
        ON CONFLICT(address, id) DO UPDATE SET
            community = excluded.community,
            kind = excluded.kind,
            pubkey = excluded.pubkey,
            created_at = excluded.created_at,
            event = excluded.event,
            expires_at = excluded.expires_at`
	}
	stmt, err := tx.PrepareContext(ctx, statement)
	if err != nil {
		return 0, fmt.Errorf("sqlitestore: prepare put: %w", err)
	}
	defer stmt.Close()

	added := 0
	for _, ev := range events {
		id := ev.Event.ID
		if id == (nostr.ID{}) {
			id = ev.Event.GetID()
		}
		result, err := stmt.ExecContext(ctx,
			ev.Scope.Community[:],
			ev.Scope.Address[:],
			id[:],
			int64(ev.Event.Kind),
			ev.Event.PubKey[:],
			int64(ev.Event.CreatedAt),
			codec.Encode(ev.Event),
			expiresAtOf(ev.Event),
		)
		if err != nil {
			return 0, fmt.Errorf("sqlitestore: put %s: %w", id.Hex(), err)
		}
		if !replace {
			// With OR IGNORE the row count is 1 for an insert and 0 for an
			// event already present; REPLACE always reports 1.
			if n, err := result.RowsAffected(); err == nil {
				added += int(n)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("sqlitestore: commit: %w", err)
	}
	return added, nil
}

// expiresAtOf returns an event's NIP-40 deadline in Unix seconds, or 0 when it
// never expires. A malformed or duplicated tag is treated as no expiry,
// matching ephemeral.Expired, so a bad row can never be deleted early.
func expiresAtOf(evt nostr.Event) int64 {
	at, ok, err := ephemeral.Expiration(evt)
	if !ok || err != nil {
		return 0
	}
	return int64(at)
}

// TrimHistory implements store.Pruner. It removes every row older than the
// whole boundary second of the keep-th newest event, in one statement, so a
// sync pass never materializes the history it is pruning.
func (s *Store) TrimHistory(ctx context.Context, scope store.Scope, keep int) (int, error) {
	if keep < 1 {
		return 0, nil
	}
	db, err := s.handle()
	if err != nil {
		return 0, err
	}
	result, err := db.ExecContext(ctx, `
DELETE FROM events
 WHERE community = ? AND address = ?
   AND created_at < (
       SELECT created_at FROM events
        WHERE community = ? AND address = ?
        ORDER BY created_at DESC, id DESC
        LIMIT 1 OFFSET ?
   )`,
		scope.Community[:], scope.Address[:],
		scope.Community[:], scope.Address[:], int64(keep-1),
	)
	if err != nil {
		return 0, fmt.Errorf("sqlitestore: trim history: %w", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return 0, nil
	}
	return int(removed), nil
}

// legacyExpiryBatch bounds the rows a pre-v3 database classifies per call. The
// column starts NULL for those rows; each batch decodes only a small window and
// then records the answer, so the migration never loads a whole scope.
const legacyExpiryBatch = 500

// PurgeExpired implements store.Pruner. Known deadlines are a single indexed
// DELETE. Rows written before the expires_at column are classified once in
// bounded batches, then normal deletes take over.
func (s *Store) PurgeExpired(ctx context.Context, scope store.Scope, now time.Time) (int, error) {
	db, err := s.handle()
	if err != nil {
		return 0, err
	}
	removed := 0
	result, err := db.ExecContext(ctx,
		`DELETE FROM events
		  WHERE community = ? AND address = ? AND expires_at > 0 AND expires_at <= ?`,
		scope.Community[:], scope.Address[:], now.Unix(),
	)
	if err != nil {
		return 0, fmt.Errorf("sqlitestore: purge expired: %w", err)
	}
	if n, err := result.RowsAffected(); err == nil {
		removed += int(n)
	}
	for {
		scanned, purged, err := s.classifyLegacyExpiry(ctx, db, scope, now.Unix())
		if err != nil {
			return removed, err
		}
		removed += purged
		if scanned < legacyExpiryBatch {
			return removed, nil
		}
	}
}

// classifyLegacyExpiry decodes one bounded batch of rows whose expires_at is
// still NULL, records each row's real deadline (0 for none), and deletes the
// ones already expired. It reports how many rows it examined and how many it
// deleted.
func (s *Store) classifyLegacyExpiry(ctx context.Context, db *sql.DB, scope store.Scope, nowSec int64) (scanned, purged int, err error) {
	rows, err := db.QueryContext(ctx,
		`SELECT id, event FROM events
		  WHERE community = ? AND address = ? AND expires_at IS NULL
		  LIMIT ?`,
		scope.Community[:], scope.Address[:], legacyExpiryBatch,
	)
	if err != nil {
		return 0, 0, fmt.Errorf("sqlitestore: scan legacy expiry: %w", err)
	}
	type classify struct {
		id  []byte
		exp int64
	}
	var updates []classify
	var deletes [][]byte
	for rows.Next() {
		var (
			id  []byte
			raw []byte
		)
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return scanned, purged, fmt.Errorf("sqlitestore: scan legacy expiry row: %w", err)
		}
		scanned++
		exp := int64(0)
		if evt, derr := decode(raw); derr == nil {
			exp = expiresAtOf(evt)
		}
		if exp > 0 && exp <= nowSec {
			deletes = append(deletes, id)
			continue
		}
		updates = append(updates, classify{id: id, exp: exp})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return scanned, purged, fmt.Errorf("sqlitestore: scan legacy expiry rows: %w", err)
	}
	rows.Close()
	if len(updates) == 0 && len(deletes) == 0 {
		return scanned, 0, nil
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return scanned, 0, fmt.Errorf("sqlitestore: begin legacy expiry: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	update, err := tx.PrepareContext(ctx,
		`UPDATE events SET expires_at = ? WHERE community = ? AND address = ? AND id = ?`)
	if err != nil {
		return scanned, 0, fmt.Errorf("sqlitestore: prepare legacy expiry: %w", err)
	}
	defer update.Close()
	for _, u := range updates {
		if _, err := update.ExecContext(ctx, u.exp, scope.Community[:], scope.Address[:], u.id); err != nil {
			return scanned, 0, fmt.Errorf("sqlitestore: record legacy expiry: %w", err)
		}
	}
	deleteStmt, err := tx.PrepareContext(ctx,
		`DELETE FROM events WHERE community = ? AND address = ? AND id = ?`)
	if err != nil {
		return scanned, 0, fmt.Errorf("sqlitestore: prepare legacy purge: %w", err)
	}
	defer deleteStmt.Close()
	for _, id := range deletes {
		if _, err := deleteStmt.ExecContext(ctx, scope.Community[:], scope.Address[:], id); err != nil {
			return scanned, 0, fmt.Errorf("sqlitestore: delete legacy expired: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return scanned, 0, fmt.Errorf("sqlitestore: commit legacy expiry: %w", err)
	}
	return scanned, len(deletes), nil
}

// Has reports whether an event is stored under the scope.
func (s *Store) Has(ctx context.Context, scope store.Scope, id nostr.ID) (bool, error) {
	db, err := s.handle()
	if err != nil {
		return false, err
	}
	var one int
	err = db.QueryRowContext(ctx,
		"SELECT 1 FROM events WHERE community = ? AND address = ? AND id = ? LIMIT 1",
		scope.Community[:], scope.Address[:], id[:],
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("sqlitestore: has: %w", err)
	}
	return true, nil
}

// Get returns a stored event by id.
func (s *Store) Get(ctx context.Context, scope store.Scope, id nostr.ID) (nostr.Event, bool, error) {
	db, err := s.handle()
	if err != nil {
		return nostr.Event{}, false, err
	}
	var raw []byte
	err = db.QueryRowContext(ctx,
		"SELECT event FROM events WHERE community = ? AND address = ? AND id = ? LIMIT 1",
		scope.Community[:], scope.Address[:], id[:],
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nostr.Event{}, false, nil
	}
	if err != nil {
		return nostr.Event{}, false, fmt.Errorf("sqlitestore: get: %w", err)
	}
	evt, err := decode(raw)
	if err != nil {
		return nostr.Event{}, false, err
	}
	return evt, true, nil
}

// RumorByID implements store.RumorLookup. The (address, rumor_id) index turns
// a message lookup into one row read instead of a 300-row scan of every
// retained chat scope.
func (s *Store) RumorByID(ctx context.Context, scope store.Scope, id nostr.ID) (store.OpenedEvent, bool, error) {
	db, err := s.handle()
	if err != nil {
		return store.OpenedEvent{}, false, err
	}
	// sql.RawBytes is only valid with Rows.Scan, so a single-row lookup keeps
	// the ordinary []byte copy (it is not the fold hot path).
	var raw, rumorRaw []byte
	err = db.QueryRowContext(ctx,
		`SELECT event, rumor FROM events
		  WHERE community = ? AND address = ? AND rumor_id = ? LIMIT 1`,
		scope.Community[:], scope.Address[:], id[:],
	).Scan(&raw, &rumorRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return store.OpenedEvent{}, false, nil
	}
	if err != nil {
		return store.OpenedEvent{}, false, fmt.Errorf("sqlitestore: rumor by id: %w", err)
	}
	wrap, err := decode(raw)
	if err != nil {
		return store.OpenedEvent{}, false, err
	}
	rumor, err := decode(rumorRaw)
	if err != nil {
		return store.OpenedEvent{}, false, err
	}
	return store.OpenedEvent{Event: wrap, Rumor: rumor, HasRumor: true}, true, nil
}

// Delete removes one event.
func (s *Store) Delete(ctx context.Context, scope store.Scope, id nostr.ID) error {
	db, err := s.handle()
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx,
		"DELETE FROM events WHERE community = ? AND address = ? AND id = ?",
		scope.Community[:], scope.Address[:], id[:],
	); err != nil {
		return fmt.Errorf("sqlitestore: delete: %w", err)
	}
	return nil
}

// eventFilter builds the shared WHERE clause for a scope and query.
func eventFilter(scope store.Scope, q store.Query) (string, []any) {
	var where []string
	args := []any{scope.Community[:], scope.Address[:]}
	where = append(where, "community = ?", "address = ?")

	if len(q.Kinds) > 0 {
		placeholders := make([]string, len(q.Kinds))
		for i, kind := range q.Kinds {
			placeholders[i] = "?"
			args = append(args, int64(kind))
		}
		where = append(where, "kind IN ("+strings.Join(placeholders, ",")+")")
	}
	if len(q.IDs) > 0 {
		placeholders := make([]string, len(q.IDs))
		for i, id := range q.IDs {
			placeholders[i] = "?"
			args = append(args, id[:])
		}
		where = append(where, "id IN ("+strings.Join(placeholders, ",")+")")
	}
	if q.Since != 0 {
		where = append(where, "created_at >= ?")
		args = append(args, int64(q.Since))
	}
	if q.Until != 0 {
		where = append(where, "created_at <= ?")
		args = append(args, int64(q.Until))
	}
	return strings.Join(where, " AND "), args
}

// orderClause returns the shared ORDER BY direction for a query.
func orderClause(q store.Query) string {
	direction := "ASC"
	if q.Descending {
		direction = "DESC"
	}
	return " ORDER BY created_at " + direction + ", id " + direction
}

// Query returns matching events ordered per the query.
func (s *Store) Query(ctx context.Context, scope store.Scope, q store.Query) ([]nostr.Event, error) {
	db, err := s.handle()
	if err != nil {
		return nil, err
	}
	filter, args := eventFilter(scope, q)
	query := "SELECT event FROM events WHERE " + filter + orderClause(q)
	if q.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, q.Limit)
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: query: %w", err)
	}
	defer rows.Close()

	var out []nostr.Event
	for rows.Next() {
		// sql.RawBytes avoids database/sql cloning every blob into a new slice
		// (bytes.Clone was 7.7% of a Web worker's allocation profile). The
		// buffer is only valid until the next Scan, and decode copies what it
		// keeps, so nothing outlives the row.
		var raw sql.RawBytes
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("sqlitestore: scan: %w", err)
		}
		evt, err := decode(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, evt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlitestore: rows: %w", err)
	}
	return out, nil
}

// IDs returns the ids of the events Query would return, in the same order,
// without decoding their bodies.
func (s *Store) IDs(ctx context.Context, scope store.Scope, q store.Query) ([]nostr.ID, error) {
	db, err := s.handle()
	if err != nil {
		return nil, err
	}
	filter, args := eventFilter(scope, q)
	query := "SELECT id FROM events WHERE " + filter + orderClause(q)
	if q.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, q.Limit)
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: ids: %w", err)
	}
	defer rows.Close()

	var out []nostr.ID
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("sqlitestore: scan id: %w", err)
		}
		var id nostr.ID
		if len(raw) != len(id) {
			return nil, fmt.Errorf("sqlitestore: bad id length %d", len(raw))
		}
		copy(id[:], raw)
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlitestore: id rows: %w", err)
	}
	return out, nil
}

// PutRumors records decrypted rumors for already-stored wraps in one
// transaction. A rumor for an unstored wrap is ignored; the wrap row and any
// other cached rumor are left untouched.
func (s *Store) PutRumors(ctx context.Context, rumors ...store.Rumor) error {
	if len(rumors) == 0 {
		return nil
	}
	db, err := s.handle()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlitestore: begin rumors: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx,
		"UPDATE events SET rumor = ?, rumor_id = ? WHERE community = ? AND address = ? AND id = ?")
	if err != nil {
		return fmt.Errorf("sqlitestore: prepare rumor: %w", err)
	}
	defer stmt.Close()
	for _, r := range rumors {
		rumorID := r.Event.ID
		if rumorID == (nostr.ID{}) {
			rumorID = r.Event.GetID()
		}
		if _, err := stmt.ExecContext(ctx, codec.Encode(r.Event), rumorID[:], r.Scope.Community[:], r.Scope.Address[:], r.ID[:]); err != nil {
			return fmt.Errorf("sqlitestore: put rumor %s: %w", r.ID.Hex(), err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlitestore: commit rumors: %w", err)
	}
	return nil
}

// QueryScopes returns each query's matching events with their cached rumors,
// partitioned in the input order. Each scope's SELECT is UNION ALL'd into one
// statement (tagged with its index so partitioning is exact), so several scopes
// cost one round-trip rather than one per scope (STORE_TODO S4).
func (s *Store) QueryScopes(ctx context.Context, queries []store.ScopeQuery) ([][]store.OpenedEvent, error) {
	if len(queries) == 0 {
		return nil, nil
	}
	db, err := s.handle()
	if err != nil {
		return nil, err
	}
	var (
		parts []string
		args  []any
	)
	for i, sq := range queries {
		filter, fargs := eventFilter(sq.Scope, sq.Query)
		// A compound SELECT may only ORDER BY at the very end, so each scope's
		// ordered/limited read is wrapped in its own subquery.
		part := fmt.Sprintf("SELECT qidx, event, rumor FROM (SELECT %d AS qidx, event, rumor FROM events WHERE %s%s", i, filter, orderClause(sq.Query))
		if sq.Query.Limit > 0 {
			part += " LIMIT ?"
			fargs = append(fargs, sq.Query.Limit)
		}
		part += ")"
		parts = append(parts, part)
		args = append(args, fargs...)
	}
	rows, err := db.QueryContext(ctx, strings.Join(parts, " UNION ALL "), args...)
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: query scopes: %w", err)
	}
	defer rows.Close()

	out := make([][]store.OpenedEvent, len(queries))
	for rows.Next() {
		// RawBytes: the fold reads every stored row of a scope, and a clone per
		// blob per row was a top allocation site. Both are decoded immediately.
		var (
			qidx  int
			raw   sql.RawBytes
			rumor sql.RawBytes
		)
		if err := rows.Scan(&qidx, &raw, &rumor); err != nil {
			return nil, fmt.Errorf("sqlitestore: scan opened: %w", err)
		}
		if qidx < 0 || qidx >= len(out) {
			return nil, fmt.Errorf("sqlitestore: opened row has bad scope index %d", qidx)
		}
		evt, err := decode(raw)
		if err != nil {
			return nil, err
		}
		opened := store.OpenedEvent{Event: evt}
		if len(rumor) > 0 {
			decoded, err := decode(rumor)
			if err != nil {
				return nil, err
			}
			opened.Rumor = decoded
			opened.HasRumor = true
		}
		out[qidx] = append(out[qidx], opened)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlitestore: opened rows: %w", err)
	}
	return out, nil
}

// openedStreamPageSize bounds how many rows QueryOpenedStream decodes at
// once. Each page's cursor is closed before its callbacks run, because the
// store's single database connection must stay free for the writes a fold
// makes per event (Put/PutRumors) — holding the cursor open across a
// callback would deadlock against that same connection.
const openedStreamPageSize = 256

// QueryOpenedStream implements store.OpenedStreamer. It pages through the
// matches in query order with a (created_at, id) keyset cursor, decoding and
// delivering one page of opened events at a time so a whole-scope fold on
// the Web worker never holds every wrap of the scope at once. Rows written
// behind the cursor during the stream are not delivered; rows ahead of it
// may be, which matches the read-your-writes expectations of the fold
// callers (they only rewrite rows they have just delivered).
func (s *Store) QueryOpenedStream(ctx context.Context, scope store.Scope, q store.Query, fn func(store.OpenedEvent) error) error {
	if fn == nil {
		return store.ErrNilStreamCallback
	}
	db, err := s.handle()
	if err != nil {
		return err
	}
	remaining := q.Limit // <= 0 means unbounded
	var (
		afterCreated int64
		afterID      []byte
		hasAfter     bool
	)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		pageLimit := openedStreamPageSize
		if remaining > 0 && remaining < pageLimit {
			pageLimit = remaining
		}
		filter, args := eventFilter(scope, q)
		if hasAfter {
			if q.Descending {
				filter += " AND (created_at < ? OR (created_at = ? AND id < ?))"
			} else {
				filter += " AND (created_at > ? OR (created_at = ? AND id > ?))"
			}
			args = append(args, afterCreated, afterCreated, afterID)
		}
		query := "SELECT id, created_at, event, rumor FROM events WHERE " + filter + orderClause(q) + " LIMIT ?"
		args = append(args, pageLimit)

		rows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("sqlitestore: query opened stream: %w", err)
		}
		var page []store.OpenedEvent
		var pageIDs [][]byte
		var pageCreated []int64
		for rows.Next() {
			// RawBytes as in Query: both blobs are decoded immediately and
			// nothing outlives the row. The id/created_at columns are the
			// keyset cursor, taken from the row itself rather than the
			// decoded event.
			var (
				id      []byte
				created int64
				raw     sql.RawBytes
				rumor   sql.RawBytes
			)
			if err := rows.Scan(&id, &created, &raw, &rumor); err != nil {
				rows.Close()
				return fmt.Errorf("sqlitestore: scan opened stream: %w", err)
			}
			evt, err := decode(raw)
			if err != nil {
				rows.Close()
				return err
			}
			opened := store.OpenedEvent{Event: evt}
			if len(rumor) > 0 {
				decoded, err := decode(rumor)
				if err != nil {
					rows.Close()
					return err
				}
				opened.Rumor = decoded
				opened.HasRumor = true
			}
			page = append(page, opened)
			pageIDs = append(pageIDs, append([]byte(nil), id...))
			pageCreated = append(pageCreated, created)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("sqlitestore: opened stream rows: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("sqlitestore: close opened stream rows: %w", err)
		}
		if len(page) == 0 {
			return nil
		}
		for _, opened := range page {
			if err := fn(opened); err != nil {
				return err
			}
			if remaining > 0 {
				remaining--
				if remaining == 0 {
					return nil
				}
			}
		}
		if len(page) < pageLimit {
			return nil
		}
		afterCreated = pageCreated[len(pageCreated)-1]
		afterID = pageIDs[len(pageIDs)-1]
		hasAfter = true
	}
}

// Cursor returns the scope's sync watermark.
func (s *Store) Cursor(ctx context.Context, scope store.Scope) (nostr.Timestamp, error) {
	db, err := s.handle()
	if err != nil {
		return 0, err
	}
	var cursor int64
	err = db.QueryRowContext(ctx,
		"SELECT cursor FROM cursors WHERE community = ? AND address = ?",
		scope.Community[:], scope.Address[:],
	).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("sqlitestore: cursor: %w", err)
	}
	return nostr.Timestamp(cursor), nil
}

// SetCursor records the sync watermark, never moving it backward.
func (s *Store) SetCursor(ctx context.Context, scope store.Scope, ts nostr.Timestamp) error {
	db, err := s.handle()
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO cursors (community, address, cursor)
        VALUES (?, ?, ?)
        ON CONFLICT(community, address) DO UPDATE SET cursor = excluded.cursor
        WHERE excluded.cursor > cursors.cursor`,
		scope.Community[:], scope.Address[:], int64(ts),
	); err != nil {
		return fmt.Errorf("sqlitestore: set cursor: %w", err)
	}
	return nil
}

// PutBlob writes an opaque value under a key.
func (s *Store) PutBlob(ctx context.Context, key string, value []byte) error {
	db, err := s.handle()
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx,
		"INSERT OR REPLACE INTO blobs (key, value) VALUES (?, ?)",
		key, value,
	); err != nil {
		return fmt.Errorf("sqlitestore: put blob: %w", err)
	}
	return nil
}

// Blob reads an opaque value.
func (s *Store) Blob(ctx context.Context, key string) ([]byte, bool, error) {
	db, err := s.handle()
	if err != nil {
		return nil, false, err
	}
	var value []byte
	err = db.QueryRowContext(ctx, "SELECT value FROM blobs WHERE key = ?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("sqlitestore: blob: %w", err)
	}
	return value, true, nil
}

// BlobSize implements store.BlobAt. It reads only the length, not the value.
func (s *Store) BlobSize(ctx context.Context, key string) (int64, bool, error) {
	db, err := s.handle()
	if err != nil {
		return 0, false, err
	}
	var size int64
	err = db.QueryRowContext(ctx, "SELECT length(value) FROM blobs WHERE key = ?", key).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("sqlitestore: blob size: %w", err)
	}
	return size, true, nil
}

// ReadBlobAt implements store.BlobAt with SQLite's substr(), so a media blob
// can be streamed to a Web Blob in bounded chunks instead of loading the whole
// value: on the worker the full copy is what raises the wasm high-water mark.
func (s *Store) ReadBlobAt(ctx context.Context, key string, off int64, p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	db, err := s.handle()
	if err != nil {
		return 0, err
	}
	// SQLite's substr(X, Y, Z) is 1-based and counts bytes for a BLOB.
	var chunk []byte
	err = db.QueryRowContext(ctx,
		"SELECT substr(value, ?, ?) FROM blobs WHERE key = ?",
		off+1, len(p), key,
	).Scan(&chunk)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, io.EOF
	}
	if err != nil {
		return 0, fmt.Errorf("sqlitestore: read blob at: %w", err)
	}
	n := copy(p, chunk)
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// blobReadChunk bounds how many keys one Blobs query binds at once, staying
// under SQLite's bound-variable limit.
const blobReadChunk = 500

// Blobs reads several opaque values in one call, omitting keys that are unset.
// It chunks the keys so a large batch cannot exceed SQLite's variable limit.
func (s *Store) Blobs(ctx context.Context, keys []string) (map[string][]byte, error) {
	db, err := s.handle()
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(keys))
	for start := 0; start < len(keys); start += blobReadChunk {
		end := start + blobReadChunk
		if end > len(keys) {
			end = len(keys)
		}
		chunk := keys[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, key := range chunk {
			placeholders[i] = "?"
			args[i] = key
		}
		rows, err := db.QueryContext(ctx,
			"SELECT key, value FROM blobs WHERE key IN ("+strings.Join(placeholders, ",")+")",
			args...,
		)
		if err != nil {
			return nil, fmt.Errorf("sqlitestore: blobs: %w", err)
		}
		for rows.Next() {
			var (
				key   string
				value []byte
			)
			if err := rows.Scan(&key, &value); err != nil {
				rows.Close()
				return nil, fmt.Errorf("sqlitestore: scan blob: %w", err)
			}
			out[key] = value
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("sqlitestore: blob rows: %w", err)
		}
		rows.Close()
	}
	return out, nil
}

// DeleteBlob removes an opaque value.
func (s *Store) DeleteBlob(ctx context.Context, key string) error {
	db, err := s.handle()
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM blobs WHERE key = ?", key); err != nil {
		return fmt.Errorf("sqlitestore: delete blob: %w", err)
	}
	return nil
}

// Close releases the database. It is idempotent.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

// decode reconstructs an event from its stored encoding (compact binary, or
// legacy canonical JSON; see pkg/store/codec).
func decode(raw []byte) (nostr.Event, error) {
	evt, err := codec.Decode(raw)
	if err != nil {
		return nostr.Event{}, fmt.Errorf("sqlitestore: decode event: %w", err)
	}
	return evt, nil
}
