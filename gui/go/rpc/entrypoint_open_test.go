package rpc

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/nosuta/concord-go/pkg/store/sqlitestore"
)

// TestOpenAppStoreRecoversDriverPanic covers the Web reload failure: the SQLite
// OPFS driver raises a failed open as a syscall/js panic, not an error, so an
// unguarded open kills the worker. openAppStore must recover it, retry, and
// surface a normal error instead.
func TestOpenAppStoreRecoversDriverPanic(t *testing.T) {
	origOpen, origDelay := openDatabase, openRetryDelay
	t.Cleanup(func() {
		openDatabase, openRetryDelay = origOpen, origDelay
	})
	openRetryDelay = 0

	attempts := 0
	openDatabase = func(string) (*sql.DB, error) {
		attempts++
		panic("JavaScript error: SQLITE_IOERR: disk I/O error")
	}

	raw, st, err := openAppStore("/database.db")
	if err == nil {
		t.Fatal("openAppStore succeeded despite a persistent panic")
	}
	if raw != nil || st != nil {
		t.Fatalf("openAppStore returned raw=%v st=%v, want nils", raw, st)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if !strings.Contains(err.Error(), "SQLITE_IOERR") {
		t.Fatalf("err = %v, want the driver panic text", err)
	}
}

// TestOpenAppStoreStorageBusyMessage covers the unrecoverable OPFS conflict:
// another context (another tab, a leftover Worker, or a handle left in the
// browser process by devtools "clear site data") holds the database, so no
// amount of retrying helps. The retry budget is short and the returned error
// tells the user what only they can do.
func TestOpenAppStoreStorageBusyMessage(t *testing.T) {
	origOpen, origDelay := openDatabase, openRetryDelay
	t.Cleanup(func() {
		openDatabase, openRetryDelay = origOpen, origDelay
	})
	openRetryDelay = 0

	attempts := 0
	openDatabase = func(string) (*sql.DB, error) {
		attempts++
		return nil, errors.New(
			"failed to open database: SQLITE_BUSY: sqlite3 result code 5: database is locked")
	}

	_, _, err := openAppStore("/database.db")
	if !errors.Is(err, errAppStorageBusy) {
		t.Fatalf("err = %v, want errAppStorageBusy", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if !strings.Contains(err.Error(), "Close other tabs") {
		t.Fatalf("err = %v, want the user-facing instruction", err)
	}
	// The raw driver detail stays available for diagnosis.
	if !strings.Contains(err.Error(), "SQLITE_BUSY") {
		t.Fatalf("err = %v, want the driver detail", err)
	}
}

// TestOpenAppStoreRetriesTransientFailure covers the reload path this retry
// exists for: the first open loses the race with the OPFS access handle a
// previous page still holds (crbug.com/453704691), the retry then opens the
// database normally. On Web every attempt is a new connection, so the driver
// must let a second connection reuse the worker's SQLite JS module.
func TestOpenAppStoreRetriesTransientFailure(t *testing.T) {
	origOpen, origDelay, origMigrate := openDatabase, openRetryDelay, migrateStore
	t.Cleanup(func() {
		openDatabase, openRetryDelay, migrateStore = origOpen, origDelay, origMigrate
	})
	openRetryDelay = 0
	migrateStore = func(*sql.DB) (*sqlitestore.Store, error) { return nil, nil }

	attempts := 0
	openDatabase = func(string) (*sql.DB, error) {
		attempts++
		if attempts == 1 {
			panic("JavaScript error: Access Handles cannot be created")
		}
		return new(sql.DB), nil
	}

	raw, _, err := openAppStore("/database.db")
	if err != nil {
		t.Fatalf("openAppStore: %v", err)
	}
	if raw == nil {
		t.Fatal("openAppStore returned no handle")
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
}
