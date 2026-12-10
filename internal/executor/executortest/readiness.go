package executortest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ReadinessTimeout returns a shell command and a timeout source. Execute the
// command after writing diagnostics. A completed marker write fires the
// timeout, and the child blocks on a FIFO until killed. The watcher polls a
// regular file so cleanup can cancel it even if the child exits early.
func ReadinessTimeout(t testing.TB) (string, func(time.Duration) <-chan struct{}) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ready")
	blocked := filepath.Join(t.TempDir(), "blocked")
	if out, err := exec.Command("mkfifo", blocked).CombinedOutput(); err != nil {
		t.Fatalf("create readiness FIFO: %v: %s", err, out)
	}
	fired := make(chan struct{})
	done := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() == 1 {
					close(fired)
					return
				}
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	command := "printf r > " + quote(path) + "\nread unused < " + quote(blocked) + "\n"
	return command, func(time.Duration) <-chan struct{} { return fired }
}
