package profiletest

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
)

// CheckIsolation keeps both fixture allocations live for the entire observation.
func CheckIsolation(t *testing.T) {
	t.Helper()
	first, second := newFixtureRoot(t), newFixtureRoot(t)
	aRoot, err := os.Stat(first)
	if err != nil {
		t.Fatal(err)
	}
	bRoot, err := os.Stat(second)
	if err != nil {
		t.Fatal(err)
	}
	if first == second || os.SameFile(aRoot, bRoot) {
		t.Fatal("fixture scopes share a temp directory")
	}

	a := newOwnerProfileFixtureIn(t, false, first)
	b := newOwnerProfileFixtureIn(t, false, second)
	seen := map[string]bool{}
	for _, scope := range []*ownerProfileFixture{a, b} {
		for _, path := range []string{scope.Native.Path, scope.Selected.DBPath} {
			canonical, err := filepath.EvalSymlinks(path)
			if err != nil {
				t.Fatal(err)
			}
			if !filepath.IsLocal(mustRelative(t, scope.Native.Root, canonical)) {
				t.Fatal("fixture database escaped its canonical root", canonical)
			}
			identity, err := sqliteguard.FileIdentity(canonical)
			if err != nil {
				t.Fatal(err)
			}
			if seen[identity] {
				t.Fatal("fixture scopes share a database inode", canonical)
			}
			seen[identity] = true
		}
	}
	if a.Selected.Namespace == "" || b.Selected.Namespace == "" || a.Selected.Namespace == b.Selected.Namespace {
		t.Fatal("fixture scopes share a provider namespace")
	}
	checkSentinel(t, a.Native.Path, b.Native.Path)
	checkSentinel(t, a.Selected.DBPath, b.Selected.DBPath)
}

func mustRelative(t *testing.T, root, path string) string {
	t.Helper()
	relative, err := filepath.Rel(root, path)
	if err != nil {
		t.Fatal(err)
	}
	return relative
}

func checkSentinel(t *testing.T, first, second string) {
	t.Helper()
	ctx := t.Context()
	open := func(path string) *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=rw"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		return db
	}
	a, b := open(first), open(second)
	if _, err := a.ExecContext(ctx, "CREATE TABLE fixture_isolation_probe(value TEXT); INSERT INTO fixture_isolation_probe VALUES('first')"); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := a.QueryRowContext(ctx, "SELECT value FROM fixture_isolation_probe").Scan(&value); err != nil || value != "first" {
		t.Fatal("fixture sentinel was not written", value, err)
	}
	err := b.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE name='fixture_isolation_probe'").Scan(&value)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("fixture sentinel was visible across allocations", err)
	}
}
