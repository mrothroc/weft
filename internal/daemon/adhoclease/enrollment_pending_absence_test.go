//go:build unix

package adhoclease

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock"
	"wefthq.dev/weft/internal/testutil/adhoclegacy"
)

func TestEnrollmentPendingAbsentWaiterKeepsRecoveryClassification(t *testing.T) {
	for _, shape := range []string{"absent_directory", "absent_lock", "absent_anchor", "absent_owner_pair"} {
		t.Run(shape, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "daemon.db")
			adhoclegacy.CreateJournal(t, path)
			directory := filepath.Join(t.TempDir(), "issuer")
			if shape != "absent_directory" {
				if err := os.Mkdir(directory, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if shape == "absent_anchor" {
				if err := os.WriteFile(filepath.Join(directory, "continuity.lock"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			s := &Store{db: db, authorityID: "legacy-authority", issuerDirectory: directory, now: time.Now}
			_, _, err = prepareTestEnrollment(t, s, path)
			if err = errors.Join(err, db.Close()); err != nil {
				t.Fatal(err)
			}
			if shape == "absent_owner_pair" {
				for _, name := range []string{enrollmentlock.Name(path), enrollmentlock.Name(path) + ".anchor"} {
					if e := os.Remove(filepath.Join(filepath.Dir(path), name)); e != nil {
						t.Fatal(e)
					}
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			called := false
			err = WithEnrollmentReader(t.Context(), Config{Path: path, IssuerDirectory: directory}, func(bool) error { called = true; return nil })
			var kind interface{ ErrorKind() string }
			var state interface{ EnrollmentState() string }
			if called || !errors.As(err, &kind) || kind.ErrorKind() != "adhoc_enrollment_recovery_required" || !errors.As(err, &state) || state.EnrollmentState() != "ENROLLING" {
				t.Fatalf("unavailable pending waiter masked recovery refusal: %v", err)
			}
			after, e := os.ReadFile(path)
			if e != nil {
				t.Fatal(e)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("unavailable pending waiter changed source")
			}
			if shape == "absent_directory" {
				if _, e = os.Lstat(directory); !errors.Is(e, os.ErrNotExist) {
					t.Fatalf("pending observation created directory: %v", e)
				}
			} else {
				entries, e := os.ReadDir(directory)
				if e != nil {
					t.Fatal(e)
				}
				want := 0
				if shape == "absent_anchor" {
					want = 1
				}
				if len(entries) != want {
					t.Fatalf("pending observation created continuity material: %v", entries)
				}
			}
		})
	}
}
