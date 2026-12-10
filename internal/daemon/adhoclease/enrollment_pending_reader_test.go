//go:build unix

package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/adhoclegacy"
)

func TestEnrollmentPendingReaderWaitsAndRechecks(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "cancel"}[cancel], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "daemon.db")
			adhoclegacy.CreateJournal(t, path)
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			}()
			directory := t.TempDir()
			if err = os.Chmod(directory, 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(directory, "continuity.lock"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.Link(filepath.Join(directory, "continuity.lock"), filepath.Join(directory, "continuity.lock.anchor")); err != nil {
				t.Fatal(err)
			}
			s := &Store{db: db, authorityID: "legacy-authority", issuerDirectory: directory, now: time.Now}
			record, raw, err := prepareTestEnrollment(t, s, path)
			if err != nil {
				t.Fatal(err)
			}
			input, err := boundedContinuityDigest(record)
			if err != nil {
				t.Fatal(err)
			}
			owner, err := acquireEnrollmentOwner(t.Context(), Config{Path: path})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(owner.close)
			held, release := make(chan struct{}), make(chan struct{})
			ownerDone := make(chan error, 1)
			go func() {
				_, e := withContinuityValidation(owner.context, continuityRequest{mode: continuityEstablish, store: s, existing: true, action: func(scoped context.Context, _ continuityHead) error {
					close(held)
					<-release
					if cancel {
						return nil
					}
					_, e := openContinuity(scoped, db, directory, s.authorityID, path, &continuityEnrollment{Anchor: record.Nonce, Kind: record.Kind, Input: input, Commit: func(c *sql.Conn) error { return s.commitIssuerEnrollment(scoped, c, path, record, raw) }})
					return e
				}})
				owner.close()
				ownerDone <- e
			}()
			select {
			case <-held:
			case e := <-ownerDone:
				t.Fatalf("continuity owner failed before wait: %v", e)
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			waited := make(chan struct{}, 1)
			// Observe the attempt; native blocking and cancellation are tested in enrollmentlock.
			ctx = context.WithValue(ctx, enrollmentOwnerAttemptObserverKey{}, func() {
				select {
				case waited <- struct{}{}:
				default:
				}
			})
			done := make(chan error, 1)
			go func() {
				done <- WithEnrollmentReader(ctx, Config{Path: path, IssuerDirectory: directory}, func(eligible bool) error {
					if eligible {
						return errors.New("pending reader adopted incomplete enrollment")
					}
					return nil
				})
			}()
			select {
			case <-waited:
			case e := <-done:
				close(release)
				<-ownerDone
				t.Fatalf("pending reader refused before owner exclusion acquisition: %v", e)
			}
			if cancel {
				stop()
				e := <-done
				var state interface{ EnrollmentState() string }
				if !errors.As(e, &state) || state.EnrollmentState() != "ENROLLING" || !errors.Is(e, context.Canceled) {
					t.Errorf("pending wait lost typed cancellation: %v", e)
				}
			}
			close(release)
			if e := <-ownerDone; e != nil {
				t.Fatal(e)
			}
			if cancel {
				var original []byte
				if err := db.QueryRow(`SELECT value FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&original); err != nil || string(original) != string(raw) {
					t.Fatalf("read-only pending wait changed original receipt: %v", err)
				}
			}
			if !cancel {
				if e := <-done; e != nil {
					t.Fatalf("pending reader did not recheck committed enrollment: %v", e)
				}
			}
		})
	}
}
