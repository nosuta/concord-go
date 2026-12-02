//go:build js

package rpc

import (
	"context"
	"database/sql"
	"fmt"

	// Register the wasm SQLite driver directly so the OPFS open options below
	// are available regardless of how the frontend wraps it.
	_ "github.com/nosuta/go-wasmsqlite"
)

// openDatabase opens the OPFS database. It opts into opfs-unlock-asap so the
// OPFS VFS releases its synchronous access handle after every operation instead
// of holding it until the VFS goes idle: a page reload can otherwise race a
// held handle and fail to open the database (Chromium keeps a stale OPFS lock
// after reload; crbug.com/453704691). The trade-off is slower I/O.
var openDatabase = func(path string) (*sql.DB, error) {
	return sql.Open("wasmsqlite", "file="+path+"&unlock-asap=1")
}

// configureDatabase runs the Web-specific pragmas before the schema migration.
//
// The OPFS VFS is fastest in rollback-journal "truncate" mode (one journal file
// kept and truncated) rather than the default "delete" mode, which creates and
// unlinks a journal file on every transaction. That churn costs I/O and leaves
// deleted OPFS entries that inflate reported storage usage until the browser
// reclaims them.
func configureDatabase(db *sql.DB) error {
	var mode string
	if err := db.QueryRowContext(context.Background(), "PRAGMA journal_mode=TRUNCATE").Scan(&mode); err != nil {
		return fmt.Errorf("set journal mode: %w", err)
	}
	return nil
}
