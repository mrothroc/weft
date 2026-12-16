//go:build darwin || linux

package plugin

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

// TestPluginReaperStderrHeldByDescendantIsBounded pins the reaper's stderr
// bound after a plugin exits. The fixture deliberately outlives StdioWaitDelay
// before exiting so an implementation that starts its bound at launch would
// close stderr while the plugin is still alive; only a bound anchored at plugin
// exit is safe. A descendant holds the stderr write end after the plugin exits.
func TestPluginReaperStderrHeldByDescendantIsBounded(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "release")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	// Opening both ends lets the plugin open its read descriptor before
	// starting the holder. Closing our descriptor then supplies EOF even if
	// the holder has yet to be scheduled.
	writer, err := os.OpenFile(fifo, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	releaseHolder := sync.OnceFunc(func() {
		if err := writer.Close(); err != nil {
			t.Errorf("release stderr holder: %v", err)
		}
	})
	defer releaseHolder()

	pluginExiting := filepath.Join(dir, "plugin-exiting")
	holderExited := filepath.Join(dir, "holder-exited")
	binary := filepath.Join(dir, "plugin")
	script := fmt.Sprintf(`#!/bin/sh
exec 3< %q || exit 1
( read -r _ <&3; : > %q ) >/dev/null </dev/null &
sleep %.3f
printf 'late plugin stderr\n' >&2 || exit 1
: > %q
exit 0
`, fifo, holderExited, (execproc.StdioWaitDelay + time.Second).Seconds(), pluginExiting)
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	transport := startLifecycleTransport(t, binary, "stderr-holder")
	waitForLifecycleCondition(t, 10*time.Second, func() bool {
		_, err := os.Stat(pluginExiting)
		return err == nil
	})
	if elapsed := time.Since(started); elapsed <= execproc.StdioWaitDelay {
		t.Fatalf("fixture exited after %s, want longer than StdioWaitDelay %s", elapsed, execproc.StdioWaitDelay)
	}

	// The plugin has now exited with its descendant still holding stderr. The
	// reaper must bound the remaining drain by StdioWaitDelay; the slack is
	// scheduling margin, not a second timeout.
	exitedAt := time.Now()
	const slack = 5 * time.Second
	select {
	case <-transport.waitDone:
		if transport.waitErr != nil {
			t.Fatalf("plugin exit: %v", transport.waitErr)
		}
	case <-time.After(execproc.StdioWaitDelay + slack):
		t.Errorf("plugin reaper did not observe exit within %s of plugin exit while a descendant held stderr", execproc.StdioWaitDelay+slack)
		releaseHolder()
		select {
		case <-transport.waitDone:
		case <-time.After(20 * time.Second):
			t.Fatal("plugin reaper cleanup failed")
		}
	}
	if elapsed := time.Since(exitedAt); elapsed > execproc.StdioWaitDelay+slack {
		t.Errorf("reaper observed plugin exit after %s from plugin exit, want within %s", elapsed, execproc.StdioWaitDelay+slack)
	}

	// Release the holder and confirm the fixture descendant actually exited.
	releaseHolder()
	waitForLifecycleCondition(t, 10*time.Second, func() bool {
		_, err := os.Stat(holderExited)
		return err == nil
	})
}
