//go:build !js

package rpc

import (
	"database/sql"

	godashsqlite "github.com/nosuta/godash/v2/sqlite"
)

// openDatabase opens the native database via godash's driver selection
// (modernc SQLite).
var openDatabase = func(path string) (*sql.DB, error) { return godashsqlite.Open(path) }

// configureDatabase is a no-op off Web; there is no OPFS journal churn to avoid.
func configureDatabase(*sql.DB) error { return nil }
