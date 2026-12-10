package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestM0ProviderPostCommitExportFenced(t *testing.T) {
	s := newTestStore(t)
	calls := 0
	tail := func(context.Context, *sql.Conn) error { calls++; return nil }
	if err := withCapturedExportEffect(s.db, s.dbPath, tail); err != nil || calls != 1 {
		t.Fatal("unclaimed export refused", err, calls)
	}
	owner := any(s).(storage.DecisionMigrationOwner)
	if _, err := owner.BeginDecisionMigration(t.Context(), migrationPlan(t, s)); err != nil {
		t.Fatal(err)
	}
	for _, db := range []bool{true, false} {
		var err error
		if db {
			err = withCapturedExportEffect(s.db, s.dbPath, tail)
		} else {
			err = withCapturedExportEffect(nil, s.dbPath, tail)
		}
		var refusal *sqliteguard.MaintenanceError
		if !errors.As(err, &refusal) || calls != 1 {
			t.Fatal("post-commit export crossed source fence", err, calls)
		}
	}
}
func TestM0ProviderMirrorAliasRefused(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "daemon.db")
	before := []byte("SQLite format 3\x00retained")
	if err := os.WriteFile(target, before, 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, ".weft", "tasks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "item.json")); err != nil {
		t.Fatal(err)
	}
	for _, effect := range []func() error{func() error { return exportEntity(root, "tasks", "item", map[string]string{"value": "changed"}) }, func() error { return removeExportedEntity(root, "tasks", "item") }} {
		if err := effect(); err == nil {
			t.Fatal("protected mirror admitted")
		}
		after, err := os.ReadFile(target)
		if err != nil || string(after) != string(before) {
			t.Fatal("protected mirror changed", err)
		}
	}
}

func TestM0ProviderModeSwitchPreservesBusyHandler(t *testing.T) {
	s := newTestStore(t)
	var got int
	if err := s.db.QueryRow(`PRAGMA busy_timeout`).Scan(&got); err != nil || got != 5000 {
		t.Fatal("mode switch lost busy handler", got, err)
	}
}
