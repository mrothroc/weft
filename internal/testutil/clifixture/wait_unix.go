//go:build darwin || linux

package clifixture

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type WaitChild struct {
	Cmd         *exec.Cmd
	out, stderr bytes.Buffer
	done        chan struct{}
	err         error
	readyPath   string
}

func LaunchWait(t *testing.T, exe, root, id string, args ...string) *WaitChild {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	argv := []string{"-test.run=^TestDisabledPluginCLIChild$", "--", "--disabled-policy-cli", "run", "wait", id, "--root", root}
	c := &WaitChild{Cmd: exec.CommandContext(ctx, exe, append(argv, args...)...), done: make(chan struct{}), readyPath: filepath.Join(t.TempDir(), "ready")}
	c.Cmd.Dir = root
	c.Cmd.Env = append(os.Environ(), RunWaitReadyTrace+"="+c.readyPath)
	c.Cmd.Stdout = &c.out
	c.Cmd.Stderr = &c.stderr
	if err := c.Cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	go func() { c.err = c.Cmd.Wait(); close(c.done) }()
	t.Cleanup(func() { cancel(); <-c.done })
	return c
}

// blocked waits for the child to prove its signal handler is installed. The
// wait is bounded by the child's own lifetime: exec.CommandContext kills it at
// its 8s context deadline, closing done, so a child that exits first fails with
// its captured output instead of hanging.
func (c *WaitChild) Blocked(t *testing.T) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(c.readyPath); err == nil {
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case <-c.done:
			t.Fatalf("wait exited before its handler was ready: %v %s %s", c.err, c.out.String(), c.stderr.String())
		case <-tick.C:
		}
	}
}

func (c *WaitChild) Check(t *testing.T, code int, line, reason string) {
	t.Helper()
	<-c.done
	var exit *exec.ExitError
	if c.Cmd.ProcessState.ExitCode() != code || c.err != nil && !errors.As(c.err, &exit) || c.out.String() != line || !strings.Contains(c.stderr.String(), reason) {
		t.Fatalf("want exit %d stdout %q reason %q, got %v stdout %q stderr %q", code, line, reason, c.err, c.out.String(), c.stderr.String())
	}
}
