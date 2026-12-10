package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSnapshotDirectorySyncFailureRemovesOwnLink(t *testing.T) {
	for _, caller := range []string{"m0", "migration"} {
		for _, replaced := range []bool{false, true} {
			name := caller + "/owned"
			if replaced {
				name = caller + "/replaced"
			}
			t.Run(name, func(t *testing.T) {
				var attempted string
				ctx := context.WithValue(t.Context(), snapshotDirectorySyncKey{}, func(path string) error {
					attempted = path
					if _, err := os.Stat(path); err != nil {
						t.Fatalf("directory sync ran without published link: %v", err)
					}
					if replaced {
						if err := os.Remove(path); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, []byte("foreign"), 0600); err != nil {
							t.Fatal(err)
						}
					}
					return syscall.ENOSPC
				})

				if caller == "m0" {
					owner, plan, begin := maintenanceSessionFixture(t)
					owner.config.SourcePath = filepath.Join(plan.RepoRoot, "owner.db")
					if _, err := owner.db.Exec("CREATE TABLE source_rows(id TEXT)"); err != nil {
						t.Fatal(err)
					}
					session, err := owner.BeginSession(t.Context(), plan, begin)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := session.SnapshotArtifact(ctx, []string{"source_rows"}, "backup"); !errors.Is(err, syscall.ENOSPC) {
						t.Fatalf("M0 snapshot error = %v, want ENOSPC", err)
					}
					var receipts int
					if err := owner.db.QueryRow("SELECT count(*) FROM receipts WHERE step_id LIKE 'maintenance:artifact:%'").Scan(&receipts); err != nil || receipts != 0 {
						t.Fatalf("failed M0 publication has %d receipts: %v", receipts, err)
					}
				} else {
					dir := t.TempDir()
					source := filepath.Join(dir, "source.db")
					db, err := sql.Open("sqlite", source)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = db.Close() })
					if _, err := db.Exec("CREATE TABLE source_rows(id TEXT)"); err != nil {
						t.Fatal(err)
					}
					path, err := BackupBeforeMigration(ctx, source, 39)
					var typed *MigrationBackupError
					if path != "" || !errors.As(err, &typed) || !errors.Is(err, syscall.ENOSPC) || !strings.Contains(err.Error(), "disk space exhausted") {
						t.Fatalf("migration backup = %q, %v", path, err)
					}
				}
				if attempted == "" {
					t.Fatal("directory sync failure was not injected")
				}
				got, err := os.ReadFile(attempted)
				if replaced {
					if err != nil || string(got) != "foreign" {
						t.Fatalf("replacement was removed or modified: %q, %v", got, err)
					}
				} else if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("directory sync failed but this attempt's final link remains: %s (%v)", attempted, err)
				}
				stages, err := filepath.Glob(filepath.Join(filepath.Dir(attempted), ".store-backup-*"))
				if err != nil || len(stages) != 0 {
					t.Fatalf("staging leftovers = %v, %v", stages, err)
				}
			})
		}
	}
}

func TestSnapshotPublicationDoesNotRemoveCompetingLeaf(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("CREATE TABLE source_rows(id TEXT)"); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	const leaf = "snapshot.backup"
	err = backupSnapshotInRoot(t.Context(), conn, root, leaf, func() error {
		return os.WriteFile(filepath.Join(dir, leaf), []byte("preexisting"), 0600)
	})
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("backup collision = %v, want EEXIST", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, leaf))
	if err != nil || string(got) != "preexisting" {
		t.Fatalf("competing leaf changed: %q, %v", got, err)
	}
}

// Err is first checked by the copy loop immediately before the first batch.
// Cancel on the next check so no timer or filesystem speed determines the arm.
type cancelDuringSnapshotCopy struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (c *cancelDuringSnapshotCopy) Err() error {
	c.checks++
	if c.checks == 2 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestSnapshotCancellationBetweenPageBatches(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("CREATE TABLE source_rows(value BLOB); INSERT INTO source_rows VALUES (zeroblob(4194304))"); err != nil {
		t.Fatal(err)
	}
	var pages int
	if err := db.QueryRow("PRAGMA page_count").Scan(&pages); err != nil || pages <= 128 {
		t.Fatalf("multi-batch fixture has %d pages: %v", pages, err)
	}
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fault := &cancelDuringSnapshotCopy{Context: ctx, cancel: cancel}
	err = backupSnapshotInRoot(fault, conn, root, "snapshot.backup", func() error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled backup = %v", err)
	}
	if _, err := root.Lstat("snapshot.backup"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled backup published a final link: %v", err)
	}
	files, err := filepath.Glob(filepath.Join(dir, ".store-backup-*"))
	if err != nil || len(files) != 0 {
		t.Fatalf("canceled stage leftovers %v: %v", files, err)
	}
}
