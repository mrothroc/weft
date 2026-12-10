//go:build darwin || linux

package cli_singleshot

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A read of a credential FIFO requires a matching writer. This witness releases
// the reader with invalid fixture data and records the attempt, rather than
// relying on unchanged file mtime as an absence oracle.
func (f *singleShotFixture) credentialWitness(t *testing.T) *atomic.Int64 {
	t.Helper()
	catPath, err := exec.LookPath("cat")
	if err != nil {
		t.Fatalf("credential read witness requires cat on PATH: %v", err)
	}
	paths := []string{filepath.Join(f.home, ".weft", "auth.json"), filepath.Join(f.home, ".weft", "session.json"), filepath.Join(f.home, ".weft", "workers", ".default-worker-id")}
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := unix.Mkfifo(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	count := &atomic.Int64{}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTicker(5 * time.Millisecond)
		defer timer.Stop()
		for {
			for _, path := range paths {
				fd, err := unix.Open(path, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
				if err == nil {
					count.Add(1)
					_, _ = unix.Write(fd, []byte("fixture-invalid\n"))
					_ = unix.Close(fd)
				}
			}
			select {
			case <-stop:
				return
			case <-timer.C:
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
	for _, path := range paths {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		cmd := exec.CommandContext(ctx, catPath, path)
		cmd.WaitDelay = time.Second
		raw, err := cmd.CombinedOutput()
		cancel()
		if err != nil || !strings.Contains(string(raw), "fixture-invalid") {
			t.Fatalf("credential read witness positive control: %v %s", err, raw)
		}
	}
	if count.Swap(0) < 3 {
		t.Fatal("credential read witness missed its positive controls")
	}
	return count
}

func TestCLISingleShotPromptWithoutSDLC(t *testing.T) {
	f := newSingleShotFixture(t, false)
	before := singleShotGit(t, f.root, "rev-parse", "HEAD")
	reads := f.credentialWitness(t)
	out, stderr, code := f.run(t, "tasks", "dispatch", "--placement", "adhoc", "--executor", "pi", "--model", "fixture-model", "--prompt", "fixture investigation", "--root", f.root)
	if code != 0 {
		t.Fatalf("taskless run exit=%d:\n%s\n%s", code, out, stderr)
	}
	f.assertResult(t, out, before, 1)
	if !strings.Contains(out, `mode="no-workflow" gates=[]`) {
		t.Fatalf("absence disclosure: %s", out)
	}
	if reads.Load() != 0 {
		t.Fatalf("taskless credential reads=%d", reads.Load())
	}
	if _, err := os.Stat(f.db); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("taskless run created SDLC store: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.evidence, "credential-or-notifier")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("credential helper invoked: %v", err)
	}
}
