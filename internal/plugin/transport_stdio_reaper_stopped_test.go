//go:build darwin || linux

package plugin

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

// TestPluginReaperKeepsStoppedPluginStderr proves a paused plugin is not taken
// for an exited one. Darwin's waitid reports a stopped child even when asked
// only for exits; treating that as exit closes stderr under a live plugin, whose
// next diagnostic then kills it.
func TestPluginReaperKeepsStoppedPluginStderr(t *testing.T) {
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	survived := filepath.Join(dir, "survived")
	binary := filepath.Join(dir, "plugin")
	script := fmt.Sprintf(`#!/bin/sh
: > %q
while [ ! -e %q ]; do sleep 0.05; done
echo resumed >&2 && : > %q
`, started, release, survived)
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	exists := func(path string) func() bool {
		return func() bool { _, err := os.Stat(path); return err == nil }
	}

	transport := startLifecycleTransport(t, binary, "stopped-plugin")
	waitForLifecycleCondition(t, 10*time.Second, exists(started))
	pid := transport.cmd.Process.Pid
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	// Stay paused past the stderr bound, so a false exit has time to close it.
	time.Sleep(execproc.StdioWaitDelay + time.Second)
	if exited, err := pluginProcessExited(pid); err != nil || exited {
		t.Errorf("paused plugin: exited=%v err=%v, want a live plugin", exited, err)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}

	select {
	case <-transport.waitDone:
	case <-time.After(10 * time.Second):
		t.Fatal("reaper did not observe the resumed plugin exit")
	}
	if transport.waitErr != nil || !exists(survived)() {
		t.Fatalf("resumed plugin could not write stderr: waitErr=%v", transport.waitErr)
	}
}
