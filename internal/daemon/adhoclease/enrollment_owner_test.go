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

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock"
	"wefthq.dev/weft/internal/testutil/adhoclegacy"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func ownerSource(t *testing.T) (*Store, Config) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "daemon.db")
	adhoclegacy.CreateJournal(t, path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &Store{db: db, authorityID: "legacy-authority", now: time.Now}
	if err = s.write(t.Context(), func(*sql.Conn) error { return enrollmentlock.Provision(path) }); err != nil {
		t.Fatal(err)
	}
	runtimeRoot := t.TempDir()
	if err := os.Chmod(runtimeRoot, 0700); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Resolve(runtimeRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	return s, Config{Path: path, Layout: layout, IssuerDirectory: filepath.Join(t.TempDir(), "issuer")}
}
func TestReceiptPublicationRequiresOwner(t *testing.T) {
	s, cfg := ownerSource(t)
	_, _, err := s.prepareIssuerEnrollment(t.Context(), cfg.Path)
	var n int
	readErr := s.db.QueryRow("SELECT count(*) FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'").Scan(&n)
	if readErr != nil || n != 0 {
		t.Fatal("unowned writer published receipt", n, readErr)
	}
	var kind interface{ ErrorKind() string }
	if !errors.As(err, &kind) || kind.ErrorKind() != "adhoc_enrollment_recovery_required" {
		t.Fatalf("unowned receipt publication was not refused: %v", err)
	}
	if err = WithEnrollmentPreparation(t.Context(), cfg, nil, func(context.Context) error { return nil }); err != nil {
		t.Fatal("owned preparation refused", err)
	}
}
func TestEnrollmentOwnerOutsideMaintenanceWriter(t *testing.T) {
	s, cfg := ownerSource(t)
	owner, err := acquireEnrollmentOwner(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.close()
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error("close source connection:", err)
		}
	}()
	if _, err = conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.ExecContext(t.Context(), "ROLLBACK") }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	attempt := make(chan struct{}, 1)
	ctx = context.WithValue(ctx, enrollmentOwnerAttemptObserverKey{}, func() { attempt <- struct{}{} })
	done := make(chan error, 1)
	called := false
	go func() {
		done <- WithMaintenanceQuiescence(ctx, cfg, func(MaintenanceQuiescence) error { called = true; return nil })
	}()
	select {
	case <-attempt:
		cancel()
		<-done
		t.Fatal("M0 requested owner exclusion while holding the source writer")
	case err := <-done:
		if err != nil || !called {
			t.Fatal("M0 failed outside its normal observation path", err)
		}
	}
}
func TestContinuityWaitDoesNotHoldSourceWriter(t *testing.T) {
	s, cfg := ownerSource(t)
	opened, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := opened.Close(); err != nil {
			t.Error("close authority store:", err)
		}
	}()
	f, err := os.OpenFile(filepath.Join(cfg.IssuerDirectory, "continuity.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error("close continuity descriptor:", err)
		}
	}()
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.Flock(int(f.Fd()), unix.LOCK_UN); err != nil {
			t.Error("unlock continuity descriptor:", err)
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waiting := make(chan struct{}, 1)
	ctx = context.WithValue(ctx, continuityWaitObserverKey{}, func() {
		select {
		case waiting <- struct{}{}:
		default:
		}
	})
	done := make(chan error, 1)
	go func() { _, err := EnrollIssuer(ctx, cfg, false); done <- err }()
	select {
	case <-waiting:
	case err := <-done:
		t.Fatal("owner did not reach continuity wait", err)
	}
	_, writerErr := s.db.ExecContext(t.Context(), "BEGIN IMMEDIATE")
	if writerErr == nil {
		_, _ = s.db.ExecContext(t.Context(), "ROLLBACK")
	}
	cancel()
	<-done
	if writerErr != nil {
		t.Fatal("continuity waiter retained source writer", writerErr)
	}
}

func TestEnrollmentOwnershipEnclosesCallbackCleanup(t *testing.T) {
	_, cfg := ownerSource(t)
	stop := errors.New("callback stopped")
	var retained *enrollmentOwnerScope
	err := WithEnrollmentOwnership(t.Context(), cfg, func(scoped context.Context) error {
		retained = enrollmentOwner(scoped, cfg)
		defer func() {
			if enrollmentOwner(scoped, cfg) == nil {
				t.Error("owner released before callback cleanup")
			}
		}()
		if retained == nil {
			t.Error("callback entered without native ownership")
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal("lost callback error", err)
	}
	if retained == nil || retained.active.Load() {
		t.Fatal("ownership outlived callback cleanup")
	}
}

func TestEnrollmentResolvesOnlyCandidateAuthorityRoot(t *testing.T) {
	s, cfg := ownerSource(t)
	ctx := t.Context()
	first, err := EnrollIssuer(ctx, cfg, false)
	if err != nil {
		t.Fatal(err)
	}

	parent := filepath.Dir(cfg.IssuerDirectory)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(filepath.Dir(parent), alias); err != nil {
		t.Fatal(err)
	}
	aliasedParent := filepath.Join(alias, filepath.Base(parent))
	cfg.IssuerDirectory = filepath.Join(aliasedParent, filepath.Base(cfg.IssuerDirectory))
	if replay, err := EnrollIssuer(ctx, cfg, false); err != nil || replay != first {
		t.Fatalf("replay through symlinked ancestor = %+v, %v, want %+v", replay, err, first)
	}

	// Only the physical spelling is valid in the journal, even if the
	// recorded alias would resolve to the same directory.
	if _, err := s.db.ExecContext(ctx, "UPDATE _dispatch_admission_meta SET value=? WHERE key=?", aliasedParent, AuthorityRootKey); err != nil {
		t.Fatal(err)
	}
	_, err = EnrollIssuer(ctx, cfg, false)
	var kind interface{ ErrorKind() string }
	if !errors.As(err, &kind) || kind.ErrorKind() != EnrollmentAuthorityRootMismatchKind {
		t.Fatalf("expected conflict for recorded alias, got %v", err)
	}
}
