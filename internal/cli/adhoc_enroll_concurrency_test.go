//go:build unix

package cli

import (
	"context"
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocEnrollLockContentionUnavailable(t *testing.T) {
	f := newEnrollmentFixture(t)
	cfg := f.seed(t)
	lock, err := os.OpenFile(filepath.Join(cfg.IssuerDirectory, "continuity.lock"), os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	fd := int(lock.Fd()) // #nosec G115 -- A live Unix file descriptor fits in int.
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Flock(fd, unix.LOCK_UN); err != nil {
			t.Error(err)
		}
	})
	before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err = admissionstore.New(cfg.Path).EnrollAdhocAuthority(ctx, cfg.Layout, runtimepath.Capture(), false)
	if !errors.Is(err, context.DeadlineExceeded) || safeEnrollmentError(err).ErrorKind() != "adhoc_enrollment_unavailable" {
		t.Fatalf("lock contention lost its cancellation cause or unavailable classification: err=%v kind=%q", err, safeEnrollmentError(err).ErrorKind())
	}
	if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
		t.Fatal("contended read-only enrollment changed authority")
	}
}
