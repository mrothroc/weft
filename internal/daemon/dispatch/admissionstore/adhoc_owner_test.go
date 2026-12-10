package admissionstore

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func bootstrapOwnerFixture(t *testing.T) (*Store, runtimepath.Layout, runtimepath.Inputs) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(base, "project")
	if err = os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	inputs := runtimepath.Inputs{RuntimeDir: filepath.Join(base, "runtime"), AuthorityDir: filepath.Join(base, "authority"), Home: base, TempDir: base}
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	return New(filepath.Join(project, ".weft", "daemon.db")), layout, inputs
}

func TestAdhocOwnerInfrastructureAfterMaintenanceAdmission(t *testing.T) {
	s, layout, inputs := bootstrapOwnerFixture(t)
	registry, err := maintenance.NewRegistry(filepath.Join(layout.Root, "maintenance"))
	if err != nil {
		t.Fatal(err)
	}
	intent, err := registry.Acquire(t.Context(), maintenance.Intent{ID: "pause-enrollment", Digest: "digest", Interests: []maintenance.Interest{{Root: filepath.Dir(filepath.Dir(s.path)), Sources: []string{"certified-source"}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := intent.Close(); err != nil {
			t.Error("close maintenance intent:", err)
		}
	}()
	if err = intent.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, err = s.EnrollAdhocAuthority(t.Context(), layout, inputs, false)
	var refusal *maintenance.Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("visible intent did not deny startup: %v", err)
	}
	if _, err = os.Lstat(filepath.Dir(s.path)); !os.IsNotExist(err) {
		t.Fatalf("source infrastructure created before admission: %v", err)
	}
}

func TestAdhocOwnerUnavailableProbeWithoutPair(t *testing.T) {
	for _, mode := range []string{"busy", "unreadable"} {
		t.Run(mode, func(t *testing.T) {
			s, layout, inputs := bootstrapOwnerFixture(t)
			if err := s.Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
			if mode == "busy" {
				db, err := sql.Open("sqlite", s.path)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := db.Close(); err != nil {
						t.Error("close external writer:", err)
					}
				}()
				if _, err = db.Exec("PRAGMA journal_mode=DELETE; BEGIN EXCLUSIVE"); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if _, err := db.Exec("ROLLBACK"); err != nil {
						t.Error("roll back external writer:", err)
					}
				}()
			} else {
				if err := os.Chmod(s.path, 0000); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := os.Chmod(s.path, 0600); err != nil {
						t.Error("restore journal permissions:", err)
					}
				}()
				if f, err := os.Open(s.path); err == nil {
					if closeErr := f.Close(); closeErr != nil {
						t.Error("close permission control descriptor:", closeErr)
					}
					t.Fatal("permission control did not refuse")
				}
			}
			_, err := s.EnrollAdhocAuthority(t.Context(), layout, inputs, false)
			var kind interface{ ErrorKind() string }
			if !errors.As(err, &kind) || kind.ErrorKind() != "adhoc_enrollment_unavailable" {
				t.Fatalf("probe refusal=%v", err)
			}
			for _, name := range []string{enrollmentlock.Name(s.path), enrollmentlock.Name(s.path) + ".anchor"} {
				if _, err := os.Lstat(filepath.Join(filepath.Dir(s.path), name)); !os.IsNotExist(err) {
					t.Fatalf("unknown source provisioned %s: %v", name, err)
				}
			}
		})
	}
}

func TestAdhocInitializerRequiresOwnerBeforeOpen(t *testing.T) {
	s, _, _ := bootstrapOwnerFixture(t)
	if err := os.Mkdir(filepath.Dir(s.path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	identity, err := os.Lstat(s.path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := s.initializeAdhocAttached(t.Context(), identity)
	if db != nil {
		if closeErr := db.Close(); closeErr != nil {
			t.Error("close unexpected initializer attachment:", closeErr)
		}
		t.Fatal("unowned initializer returned a writable attachment")
	}
	if err == nil {
		t.Fatal("unowned initializer was admitted")
	}
	info, err := os.Lstat(s.path)
	if err != nil || info.Size() != 0 {
		t.Fatal("unowned initializer changed source", err)
	}
}

func TestAdhocOwnerUnsafePairKeepsRecoveryClassification(t *testing.T) {
	for _, shape := range []string{"anchor-only", "mismatch", "symlink"} {
		t.Run(shape, func(t *testing.T) {
			s, layout, inputs := bootstrapOwnerFixture(t)
			if err := os.Mkdir(filepath.Dir(s.path), 0700); err != nil {
				t.Fatal(err)
			}
			leaf := filepath.Join(filepath.Dir(s.path), enrollmentlock.Name(s.path))
			anchor := leaf + ".anchor"
			if err := os.WriteFile(anchor, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if shape == "mismatch" {
				if err := os.WriteFile(leaf, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if shape == "symlink" {
				if err := os.Symlink(anchor, leaf); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Lstat(anchor)
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.EnrollAdhocAuthority(t.Context(), layout, inputs, false)
			var kind interface{ ErrorKind() string }
			if !errors.As(err, &kind) || kind.ErrorKind() != "adhoc_enrollment_recovery_required" {
				t.Fatal("unsafe pair lost recovery classification", err)
			}
			after, err := os.Lstat(anchor)
			if err != nil || !os.SameFile(before, after) {
				t.Fatal("unsafe anchor replaced", err)
			}
			if _, err = os.Lstat(s.path); !os.IsNotExist(err) {
				t.Fatal("unsafe pair created database", err)
			}
			if shape == "anchor-only" {
				if _, err = os.Lstat(leaf); !os.IsNotExist(err) {
					t.Fatal("unsafe pair created owner file", err)
				}
			}
		})
	}
}
