package admissionstore

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocReferenceJournalCreationPinsAttachment(t *testing.T) {
	for _, kind := range []string{"initialize", "resolve", "provider-preparation", "compensation"} {
		t.Run(kind, func(t *testing.T) {
			s := New(filepath.Join(t.TempDir(), "daemon.db"))
			switch kind {
			case "initialize":
				if err := s.Initialize(t.Context()); err != nil {
					t.Fatal(err)
				}
			case "provider-preparation":
				if err := s.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), prepRequest(t, "origin-preparation"), time.Now()); err != nil {
					t.Fatal(err)
				}
			case "compensation":
				if _, err := s.DeleteIfRunMatches(t.Context(), Record{}); err != nil {
					t.Fatal(err)
				}
			default:
				if _, _, err := s.Resolve(t.Context(), candidate(), func() string { return "run" }); err != nil {
					t.Fatal(err)
				}
			}
			db, err := s.open(t.Context(), false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			var provenance string
			if err := db.QueryRow("SELECT value FROM _dispatch_admission_meta WHERE key='attachment_provenance'").Scan(&provenance); err != nil || provenance == "" {
				t.Fatalf("journal committed without attachment provenance: %q %v", provenance, err)
			}
			if err := s.Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
			var again string
			if err := db.QueryRow("SELECT value FROM _dispatch_admission_meta WHERE key='attachment_provenance'").Scan(&again); err != nil || again != provenance {
				t.Fatalf("provenance changed: %q %v", again, err)
			}
		})
	}
}

func TestAdhocReferencePreEnrollmentCloneActivatesFirst(t *testing.T) {
	original := filepath.Join(t.TempDir(), "daemon.db")
	if err := New(original).Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", original)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(t.TempDir(), "daemon.db")
	destination, err := os.OpenRoot(filepath.Dir(clone))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := destination.Close(); err != nil {
			t.Error(err)
		}
	})
	file, err := destination.OpenFile(filepath.Base(clone), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write(raw)
	if err = errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	runtime := t.TempDir()
	if err := os.Chmod(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Resolve(runtime, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(t.TempDir(), "issuer")
	open := func(path string) error {
		authority, err := adhoclease.Open(t.Context(), adhoclease.Config{Path: path, Layout: layout, IssuerDirectory: directory})
		if authority != nil {
			err = errors.Join(err, authority.Close())
		}
		return err
	}
	if err := open(clone); err == nil {
		t.Fatal("pre-enrollment clone claimed original issuer")
	}
	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Fatalf("clone allocated issuer state: %v", err)
	}
	if err := open(original); err != nil {
		t.Fatalf("original cannot enroll after refused clone: %v", err)
	}
}

func TestAdhocReferenceJournalProvenanceTransactionRollback(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	stopped := errors.New("stop before transaction commit")
	err := s.immediate(t.Context(), func(c *sql.Conn) error {
		if err := initialize(t.Context(), c, s.path); err != nil {
			return err
		}
		return stopped
	})
	if !errors.Is(err, stopped) {
		t.Fatal(err)
	}
	db, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='_dispatch_admission_meta'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed journal creation committed partial provenance: %d %v", count, err)
	}
}
