// Package sqliteguardtest holds test helpers for stores opened through
// sqliteguard.
package sqliteguardtest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"
)

// ReplacePooledConnection makes database/sql discard the pool's idle
// connection the way a driver-reported failure does: Raw returning
// driver.ErrBadConn marks the connection bad, so it is closed on release and
// the next use opens a new one through the connector.
func ReplacePooledConnection(t testing.TB, db *sql.DB) {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(func(any) error { return driver.ErrBadConn }); err == nil {
		t.Fatal("Raw returning driver.ErrBadConn must surface an error")
	}
	_ = conn.Close()
	if got := db.Stats().OpenConnections; got != 0 {
		t.Fatalf("the bad connection must be discarded, %d still open", got)
	}
}

// PragmaInt reads one integer pragma from the pool.
func PragmaInt(t testing.TB, db *sql.DB, name string) int {
	t.Helper()
	var v int
	if err := db.QueryRow("PRAGMA " + name).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return v
}

// RequirePragmas asserts each named integer pragma on the pool.
func RequirePragmas(t testing.TB, db *sql.DB, want map[string]int) {
	t.Helper()
	for name, v := range want {
		if got := PragmaInt(t, db, name); got != v {
			t.Errorf("PRAGMA %s = %d, want %d", name, got, v)
		}
	}
}
