package adhoclease

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock"
	"wefthq.dev/weft/internal/testutil/adhoclegacy"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocReferenceEnrollmentCrashMatrix(t *testing.T) {
	for _, stage := range []string{"enrolling", "before_genesis_commit", "database_commit", "finalized"} {
		t.Run(stage, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "daemon.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			if _, err = db.Exec(`CREATE TABLE effects(id TEXT PRIMARY KEY)`); err != nil {
				t.Fatal(err)
			}
			nonce, err := randomReference()
			if err != nil {
				t.Fatal(err)
			}
			e := &continuityEnrollment{Anchor: nonce, Kind: "genesis", Commit: func(c *sql.Conn) error {
				_, err := c.ExecContext(t.Context(), `INSERT INTO effects VALUES('cutover')`)
				return err
			}, Checkpoint: func(at string) error {
				if at == stage {
					return context.Canceled
				}
				return nil
			}}
			directory := filepath.Join(root, "issuer")
			if _, err = openContinuity(t.Context(), db, directory, "issuer", path, e); !errors.Is(err, context.Canceled) {
				t.Fatalf("did not reach crash %s: %v", stage, err)
			}
			e.Checkpoint = nil
			w, err := openContinuity(t.Context(), db, directory, "issuer", path, e)
			if err != nil {
				t.Fatal("honest enrollment crash cannot resume:", err)
			}
			if err = w.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
			var count int
			if err = db.QueryRow(`SELECT count(*) FROM effects`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("cutover effects=%d %v", count, err)
			}
		})
	}
}

func TestAdhocReferenceLegacyOriginEnrollmentSerializedCutover(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon.db")
	adhoclegacy.CreateJournal(t, path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	s := &Store{db: db, authorityID: "legacy-authority", now: time.Now, issuerDirectory: filepath.Join(t.TempDir(), "issuer")}
	record, raw, err := prepareTestEnrollment(t, s, path)
	if err != nil {
		t.Fatal(err)
	}
	// A v1 writer wins after the preliminary proof but before the serialized
	// schema cutover. It must remain drainable by that writer, with no v2 key.
	if _, err = db.Exec(`UPDATE adhoc_grants SET state='active' WHERE lease_token='archival-token'`); err != nil {
		t.Fatal(err)
	}
	e := &continuityEnrollment{Anchor: record.Nonce, Kind: record.Kind, Commit: func(c *sql.Conn) error { return s.commitIssuerEnrollment(t.Context(), c, path, record, raw) }}
	_, err = openContinuity(t.Context(), db, s.issuerDirectory, s.authorityID, path, e)
	if err == nil || !strings.Contains(err.Error(), "drain with the previous host") {
		t.Fatalf("old writer was not rechecked inside cutover: %v", err)
	}
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='adhoc_issuer_epochs'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed cutover published schema: %d %v", count, err)
	}
	if _, err = os.Stat(filepath.Join(s.issuerDirectory, record.Nonce+".key")); !os.IsNotExist(err) {
		t.Fatalf("failed cutover published key: %v", err)
	}
}

func TestAdhocReferenceIssuerEnrollmentKeyCrashMatrix(t *testing.T) {
	for _, kind := range []string{"issuer_enrollment", "legacy_origin_enrollment"} {
		t.Run(kind, func(t *testing.T) {
			for _, stage := range []string{"enrolling", "before_genesis_commit", "database_commit", "finalized"} {
				t.Run(stage, func(t *testing.T) {
					path := filepath.Join(t.TempDir(), "daemon.db")
					adhoclegacy.CreateJournal(t, path)
					db, err := sql.Open("sqlite", path)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := db.Close(); err != nil {
							t.Error(err)
						}
					})
					directory := filepath.Join(t.TempDir(), "issuer")
					s := &Store{db: db, authorityID: "legacy-authority", now: time.Now, issuerDirectory: directory}
					if kind == "issuer_enrollment" {
						if err = s.write(t.Context(), func(c *sql.Conn) error { return InitializeAttachmentProvenance(t.Context(), c, path, s.authorityID) }); err != nil {
							t.Fatal(err)
						}
					}
					record, raw, err := prepareTestEnrollment(t, s, path)
					if err != nil {
						t.Fatal(err)
					}
					input, err := boundedContinuityDigest(record)
					if err != nil {
						t.Fatal(err)
					}
					e := &continuityEnrollment{Anchor: record.Nonce, Kind: record.Kind, Input: input, Commit: func(c *sql.Conn) error { return s.commitIssuerEnrollment(t.Context(), c, path, record, raw) }, Checkpoint: func(at string) error {
						if at == stage {
							return context.Canceled
						}
						return nil
					}}
					w, err := openContinuity(t.Context(), db, directory, s.authorityID, path, e)
					if w != nil || !errors.Is(err, context.Canceled) {
						t.Fatalf("cutover did not stop before context publication: %v", err)
					}
					keyPath := filepath.Join(directory, record.Nonce+".key")
					keyBefore, readErr := os.ReadFile(keyPath)
					if readErr != nil && !os.IsNotExist(readErr) {
						t.Fatal(readErr)
					}
					if stage == "enrolling" && len(keyBefore) != 0 {
						t.Fatal("key published before enrollment witness")
					}
					// Public Open resumes the exact capability and actual key, not a synthetic
					// continuation of this test's in-memory writer or fault port.
					runtime := filepath.Join(t.TempDir(), "runtime")
					if err = os.Mkdir(runtime, 0700); err != nil {
						t.Fatal(err)
					}
					layout, err := runtimepath.Resolve(runtime, "")
					if err != nil {
						t.Fatal(err)
					}
					reopened, err := Open(t.Context(), Config{Path: path, Layout: layout, IssuerDirectory: directory})
					if err != nil {
						t.Fatal("honest issuer cutover could not resume:", err)
					}
					t.Cleanup(func() {
						if err := reopened.Close(); err != nil {
							t.Error(err)
						}
					})
					bootstrap, err := reopened.ReferenceBootstrapForKey(t.Context(), "provider", "")
					if err != nil || len(bootstrap.Keys) != 1 {
						t.Fatalf("resumed public context unavailable: %v", err)
					}
					keyAfter, err := os.ReadFile(keyPath)
					if err != nil {
						t.Fatal(err)
					}
					if len(keyBefore) > 0 && !bytes.Equal(keyBefore, keyAfter) {
						t.Fatal("resumed cutover replaced unpublished signing key")
					}
				})
			}
		})
	}
}

// Fixture receipts obey the production exclusion contract, then deliberately
// release ownership so public actual-use recovery can inspect an abandoned one.
func prepareTestEnrollment(t *testing.T, s *Store, path string) (originEnrollment, []byte, error) {
	t.Helper()
	err := s.write(t.Context(), func(*sql.Conn) error { return enrollmentlock.Provision(path) })
	if err != nil {
		return originEnrollment{}, nil, err
	}
	owner, err := acquireEnrollmentOwner(t.Context(), Config{Path: path})
	if err != nil {
		return originEnrollment{}, nil, err
	}
	defer owner.close()
	return s.prepareIssuerEnrollment(owner.context, path)
}
