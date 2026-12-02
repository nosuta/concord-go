//go:build !js

package sqlitestore

// Register the pure-Go SQLite driver for native targets. On the web it is
// provided by the frontend instead (godash's sqlite abstraction uses
// go-wasmsqlite + OPFS), so this file is excluded there.
import _ "modernc.org/sqlite"
