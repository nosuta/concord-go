//go:build js

package sqlitestore

// On the web the SQLite driver is registered by the frontend (godash's sqlite
// abstraction imports go-wasmsqlite + OPFS), so this package intentionally
// registers nothing. Use OpenDB with the database handle the frontend opens.
