//go:build darwin || linux

package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

const captureFDProbeEnv = "WEFT_CAPTURE_FD_PROBE"

// captureFinalizerFlush runs two collections and waits, each time, for a sentinel's
// finalizer, so finalizers queued for unreachable os.File wrappers have run.
func captureFinalizerFlush() {
	for range 2 {
		done := make(chan struct{})
		func() {
			sentinel := new([64]byte) // large enough to avoid the tiny allocator
			runtime.SetFinalizer(sentinel, func(*[64]byte) { close(done) })
		}()
		runtime.GC()
		<-done
	}
}

// captureFinalizerProbe, when enabled, flushes finalizers and then records whether
// each inherited descriptor is still open. A descriptor closed here was closed by
// a collected wrapper while another owner still needed it.
func captureFinalizerProbe(site string, fds ...uintptr) {
	report := os.Getenv(captureFDProbeEnv)
	if report == "" {
		return
	}
	captureFinalizerFlush()
	var b strings.Builder
	for _, fd := range fds {
		state := "ok"
		if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0); errno == syscall.EBADF {
			state = "closed"
		}
		fmt.Fprintf(&b, "%s fd=%d %s\n", site, fd, state)
	}
	f, err := os.OpenFile(report, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600) // #nosec G304 G703 -- the parent test's private report path.
	if err != nil {
		panic(err)
	}
	_, err = f.WriteString(b.String())
	if err = errors.Join(err, f.Close()); err != nil {
		panic(err)
	}
}

func TestCaptureV2InheritedDescriptorsSurviveFinalizers(t *testing.T) {
	report := filepath.Join(t.TempDir(), "fd-probe.txt")
	t.Setenv(captureFDProbeEnv, report)
	for _, role := range []string{"ordinary-stall", "host-loss-sync"} {
		runCaptureLifecycle(t, role)
	}
	raw, err := os.ReadFile(report) // #nosec G304 -- this test's own report.
	if err != nil {
		t.Fatalf("finalizer probe never ran: %v", err)
	}
	// stall-release is not probed: in ordinary-stall the parent closes that pipe only
	// at teardown, so the collector's read never returns while the test observes it.
	// Its owner is covered by TestCaptureV2InheritedDescriptorsHaveOneOwner.
	for _, site := range []string{"sync-release", "capture-cue"} {
		if !bytes.Contains(raw, []byte(site+" fd=")) {
			t.Errorf("finalizer probe did not reach %s:\n%s", site, raw)
		}
	}
	if bytes.Contains(raw, []byte(" closed")) {
		t.Fatalf("a collected wrapper closed an inherited descriptor another owner still uses:\n%s", raw)
	}
}

// Every inherited descriptor in the capture fixtures goes through the one retained
// owner; a second constructor anywhere in the file would reopen the hazard.
func TestCaptureV2InheritedDescriptorsHaveOneOwner(t *testing.T) {
	raw, err := os.ReadFile("worker_capture_v2_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(raw, []byte("os.NewFile(")); n != 1 {
		t.Fatalf("os.NewFile constructors=%d, want exactly one, inside captureInheritedFile", n)
	}
	owner := raw[bytes.Index(raw, []byte("func captureInheritedFile(")):]
	owner = owner[:bytes.Index(owner, []byte("\n}\n"))]
	if !bytes.Contains(owner, []byte("os.NewFile(")) {
		t.Fatal("the only os.NewFile is outside captureInheritedFile")
	}
}
