package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	transportproto "wefthq.dev/weft/core/plugin/transport"
)

func TestLifecycle_MissingBinary(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "missing-plugin")
	transport := NewStdioTransportNamed(binary, "missing-plugin")

	err := transport.StartWithTimeout(100 * time.Millisecond)
	if err == nil {
		t.Fatal("expected missing binary error")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error = %v, want os.ErrNotExist", err)
	}
}

func TestLifecycle_HandshakeTimeout(t *testing.T) {
	binary := buildLifecyclePlugin(t, `package main

import (
	"bufio"
	"os"
	"time"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		time.Sleep(time.Hour)
	}
}
`)
	transport := startLifecycleTransport(t, binary, "handshake-timeout")

	_, err := ExchangeHandshake(transport, slog.Default(), 100*time.Millisecond)
	if err == nil {
		t.Fatal("expected handshake timeout")
	}
	if !errors.Is(err, ErrHandshakeTimeout) {
		t.Fatalf("error = %v, want ErrHandshakeTimeout", err)
	}
	assertStdoutClosed(t, transport)
}

func TestLifecycle_CrashDuringHandshake(t *testing.T) {
	binary := buildLifecyclePlugin(t, `package main

import "os"

func main() {
	os.Exit(1)
}
`)
	transport := startLifecycleTransport(t, binary, "handshake-crash")

	_, err := ExchangeHandshake(transport, slog.Default(), 5*time.Second)
	if err == nil {
		t.Fatal("expected handshake crash")
	}
	if !errors.Is(err, ErrPluginEOF) {
		t.Fatalf("error = %v, want ErrPluginEOF", err)
	}
}

// TestLifecycle_CrashDuringActiveCommand verifies that a plugin crash while a
// request is in flight surfaces as PLUGIN_CRASHED without a restart. The fake
// plugin completes the handshake, then blocks reading the host's next command
// before crashing, so the handshake phase is deterministic (the crash cannot
// race the handshake read) — see the fixture's phase comments.
func TestLifecycle_CrashDuringActiveCommand(t *testing.T) {
	binary := buildLifecyclePlugin(t, `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	// Phase 1 — handshake: read the init request, reply with init_response.
	if !scanner.Scan() {
		return
	}
	resp := map[string]any{
		"type":             "init_response",
		"name":             "active-crash",
		"version":          "1.0.0",
		"components":       []string{"meta"},
		"protocol_version": "1.0",
	}
	data, _ := json.Marshal(resp)
	fmt.Fprintln(os.Stdout, string(data))

	// Phase 2 — crash DURING an active command. Block until the host writes its
	// next request on the established command channel. The host only sends that
	// request after ExchangeHandshake has consumed the init_response above, so
	// reaching this point proves the handshake completed: the crash can no longer
	// race the handshake read. Exit without answering to simulate a mid-command
	// crash — the host's in-flight Send then observes PLUGIN_CRASHED.
	if !scanner.Scan() {
		return
	}
	os.Exit(1)
}
`)
	rt := NewRecoverableTransport(binary, RecoveryConfig{
		RequestTimeout: 500 * time.Millisecond,
		MaxRestarts:    3,
		BaseDelay:      10 * time.Millisecond,
	})
	cleanupRecoverableTransport(t, rt)

	if err := rt.StartForHandshake(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := ExchangeHandshake(rt.CurrentTransport(), slog.Default(), 5*time.Second); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	rt.StartReadLoop()

	_, err := rt.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "meta",
		Method:    "status",
		RequestID: "active-crash",
	})
	if err == nil {
		t.Fatal("expected active command crash")
	}
	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("error = %T %v, want ProtocolError", err, err)
	}
	if pe.Code != "PLUGIN_CRASHED" {
		t.Fatalf("code = %q, want PLUGIN_CRASHED", pe.Code)
	}
	if rt.restartCount != 0 {
		t.Fatalf("restartCount = %d, want 0", rt.restartCount)
	}
}

// TestDeadlineMeansCrash_ClassifiesByReaperSignal pins the deterministic
// crash-vs-timeout classifier that fixes the residual
// TestLifecycle_CrashDuringActiveCommand flake. When a request deadline elapses,
// Send must classify the cause as PLUGIN_CRASHED iff the plugin process is gone.
//
// The previous classifier probed processAlive(Signal(0)) at the deadline, which
// returns a false "alive" for an exited-but-not-yet-reaped zombie. Under
// scheduler starvation the read-loop crash-failover goroutine could lose the
// request-timeout race AND the reaper could be momentarily unscheduled, so the
// zombie false-positive misclassified a real crash as a plain timeout
// (context.DeadlineExceeded instead of PLUGIN_CRASHED). deadlineMeansCrash now
// gates on the read-loop's exited flag or the reaper's waitDone close — both
// authoritative, scheduling-independent signals — never on processAlive.
//
// This is a pure, subprocess-free unit test of that classifier, so it carries
// zero timing windows and cannot flake under load.
func TestDeadlineMeansCrash_ClassifiesByReaperSignal(t *testing.T) {
	// proc is nil throughout so the processAlive fast path is skipped and the
	// reaper-signal classification (the part that fixes the flake) is exercised
	// directly.
	t.Run("read loop observed exit", func(t *testing.T) {
		var transport StdioTransport
		// waitDone open (reaper not done) but exited=true must already classify
		// as a crash, with no wait.
		if !transport.deadlineMeansCrash(true, make(chan struct{}), nil) {
			t.Fatal("deadlineMeansCrash(exited=true) = false, want true")
		}
	})

	t.Run("reaper confirmed exit", func(t *testing.T) {
		var transport StdioTransport
		waitDone := make(chan struct{})
		close(waitDone) // reaper's cmd.Wait() returned: process provably gone
		if !transport.deadlineMeansCrash(false, waitDone, nil) {
			t.Fatal("deadlineMeansCrash(exited=false, reaped) = false, want true")
		}
	})

	t.Run("alive plugin is a timeout not a crash", func(t *testing.T) {
		var transport StdioTransport
		waitDone := make(chan struct{}) // never closed: process still running
		start := time.Now()
		if transport.deadlineMeansCrash(false, waitDone, nil) {
			t.Fatal("deadlineMeansCrash(alive) = true, want false (genuine timeout)")
		}
		// It must give up after crashConfirmWindow, not hang or return early.
		if elapsed := time.Since(start); elapsed < crashConfirmWindow {
			t.Fatalf("returned after %s, want >= crashConfirmWindow %s", elapsed, crashConfirmWindow)
		}
	})

	t.Run("nil waitDone is not a crash", func(t *testing.T) {
		var transport StdioTransport
		if transport.deadlineMeansCrash(false, nil, nil) {
			t.Fatal("deadlineMeansCrash(nil waitDone) = true, want false")
		}
	})
}

func TestLifecycle_CrashDuringIdle(t *testing.T) {
	binary := buildLifecyclePlugin(t, `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		return
	}
	initResp := map[string]any{
		"type":             "init_response",
		"name":             "idle-crash",
		"version":          "1.0.0",
		"components":       []string{"meta"},
		"protocol_version": "1.0",
	}
	initData, _ := json.Marshal(initResp)
	fmt.Fprintln(os.Stdout, string(initData))

	if !scanner.Scan() {
		return
	}
	var req map[string]any
	_ = json.Unmarshal(scanner.Bytes(), &req)
	resp := map[string]any{
		"type":       "response",
		"request_id": req["request_id"],
		"result":     map[string]bool{"ok": true},
	}
	respData, _ := json.Marshal(resp)
	fmt.Fprintln(os.Stdout, string(respData))
}
`)
	rt := NewRecoverableTransport(binary, RecoveryConfig{
		RequestTimeout: 500 * time.Millisecond,
		MaxRestarts:    3,
		BaseDelay:      10 * time.Millisecond,
	})
	cleanupRecoverableTransport(t, rt)

	if err := rt.StartForHandshake(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := ExchangeHandshake(rt.CurrentTransport(), slog.Default(), 5*time.Second); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	first := rt.CurrentTransport()
	firstPID := first.cmd.Process.Pid
	rt.StartReadLoop()

	resp, err := rt.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "meta",
		Method:    "status",
		RequestID: "idle-crash",
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	var result map[string]bool
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if !result["ok"] {
		t.Fatalf("result[ok] = false, want true")
	}

	select {
	case <-first.waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first plugin process to exit")
	}

	policy := NewIdleRestartPolicy(rt, "idle-crash", slog.Default())
	policy.OnPluginUnhealthy("idle-crash")

	restarted := rt.CurrentTransport()
	if restarted == nil {
		t.Fatal("current transport is nil after idle restart")
	}
	if restarted == first {
		t.Fatal("idle restart reused the previous transport")
	}
	if restarted.cmd.Process == nil {
		t.Fatal("restarted transport has no process")
	}
	if restarted.cmd.Process.Pid == firstPID {
		t.Fatalf("pid = %d, want different process", restarted.cmd.Process.Pid)
	}
	if rt.failed {
		t.Fatal("transport marked failed after idle restart")
	}
	// A successful restart handshake proves the plugin is ready and resets
	// the restart budget.
	if rt.restartCount != 0 {
		t.Fatalf("restartCount = %d, want 0", rt.restartCount)
	}
}

func TestLifecycle_VersionMismatch(t *testing.T) {
	binary := buildLifecyclePlugin(t, `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		return
	}
	resp := map[string]any{
		"type":             "init_response",
		"name":             "version-mismatch",
		"version":          "1.0.0",
		"components":       []string{"meta"},
		"protocol_version": "99.0",
	}
	data, _ := json.Marshal(resp)
	fmt.Fprintln(os.Stdout, string(data))
}
`)
	transport := startLifecycleTransport(t, binary, "version-mismatch")

	_, err := ExchangeHandshake(transport, slog.Default(), 5*time.Second)
	if err == nil {
		t.Fatal("ExchangeHandshake error = nil, want ErrVersionMismatch")
	}
	if !errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("error = %v, want ErrVersionMismatch", err)
	}
	if !errors.Is(err, transportproto.ErrIncompatibleMajorVersion) {
		t.Fatalf("error = %v, want ErrIncompatibleMajorVersion", err)
	}
}

// TestLifecycle_VersionMismatchAfterExit forces the child and cmd.Wait to
// finish before the first stdout read. StdoutPipe loses the buffered response
// in this ordering; a host-owned pipe must retain it until the reader drains it.
func TestLifecycle_VersionMismatchAfterExit(t *testing.T) {
	binary := buildLifecyclePlugin(t, `package main

import "fmt"

func main() {
	fmt.Println(`+"`"+`{"type":"init_response","name":"version-mismatch-after-exit","version":"1.0.0","components":["meta"],"protocol_version":"99.0"}`+"`"+`)
}
`)
	transport := startLifecycleTransport(t, binary, "version-mismatch-after-exit")

	select {
	case <-transport.waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for plugin process to be reaped")
	}
	if transport.waitErr != nil {
		t.Fatalf("plugin exit = %v, want successful response write and exit", transport.waitErr)
	}

	_, err := readInitResponse(transport, slog.Default(), 5*time.Second)
	if !errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("error = %v, want ErrVersionMismatch", err)
	}
	if !errors.Is(err, transportproto.ErrIncompatibleMajorVersion) {
		t.Fatalf("error = %v, want ErrIncompatibleMajorVersion", err)
	}
}

func TestLifecycle_StderrCapture(t *testing.T) {
	const stderrLine = "known stderr lifecycle line"
	binary := buildLifecyclePlugin(t, `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "`+stderrLine+`")
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var msg map[string]any
		_ = json.Unmarshal(scanner.Bytes(), &msg)
		if msg["type"] == "shutdown" {
			return
		}
		resp := map[string]any{
			"type":             "init_response",
			"name":             "stderr-capture",
			"version":          "1.0.0",
			"components":       []string{"meta"},
			"protocol_version": "1.0",
		}
		data, _ := json.Marshal(resp)
		fmt.Fprintln(os.Stdout, string(data))
	}
}
`)
	transport := startLifecycleTransport(t, binary, "stderr-capture")

	if _, err := ExchangeHandshake(transport, slog.Default(), 5*time.Second); err != nil {
		t.Fatalf("handshake: %v", err)
	}

	waitForLifecycleCondition(t, stderrCaptureWaitTimeout, func() bool {
		return strings.Contains(string(transport.Stderr()), stderrLine)
	})

	captured := string(transport.Stderr())
	if !strings.Contains(captured, stderrLine) {
		t.Fatalf("captured stderr = %q, want it to contain %q", captured, stderrLine)
	}
}

func TestStdioTransportClose_AlreadyExitedProcessReturnsNil(t *testing.T) {
	binary := buildLifecyclePlugin(t, `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		return
	}
	resp := map[string]any{
		"type":             "init_response",
		"name":             "already-exited-close",
		"version":          "1.0.0",
		"components":       []string{"meta"},
		"protocol_version": "1.0",
	}
	data, _ := json.Marshal(resp)
	fmt.Fprintln(os.Stdout, string(data))
	select {}
}
`)
	transport := startLifecycleTransport(t, binary, "already-exited-close")

	if _, err := ExchangeHandshake(transport, slog.Default(), 5*time.Second); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if err := transport.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill plugin: %v", err)
	}
	select {
	case <-transport.waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for plugin process to exit")
	}
	transport.mu.Lock()
	waitErr := transport.waitErr
	transport.mu.Unlock()
	if waitErr == nil {
		t.Fatal("waitErr = nil, want non-nil precondition after direct kill")
	}
	if err := transport.Close(); err != nil {
		t.Fatalf("Close() = %v, want nil for already-exited process", err)
	}
	assertStdoutClosed(t, transport)
}

func TestStdioTransportClose_ShutdownExitErrorStillPropagates(t *testing.T) {
	binary := buildLifecyclePlugin(t, `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var msg map[string]any
		_ = json.Unmarshal(scanner.Bytes(), &msg)
		switch msg["type"] {
		case "init":
			resp := map[string]any{
				"type":             "init_response",
				"name":             "shutdown-exit-error",
				"version":          "1.0.0",
				"components":       []string{"meta"},
				"protocol_version": "1.0",
			}
			data, _ := json.Marshal(resp)
			fmt.Fprintln(os.Stdout, string(data))
		case "shutdown":
			os.Exit(7)
		}
	}
}
`)
	transport := startLifecycleTransport(t, binary, "shutdown-exit-error")

	if _, err := ExchangeHandshake(transport, slog.Default(), 5*time.Second); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if err := transport.Close(); err == nil {
		t.Fatal("Close() = nil, want non-nil shutdown exit error")
	}
	assertStdoutClosed(t, transport)
}

func buildLifecyclePlugin(t *testing.T, program string) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	bin := filepath.Join(dir, "plugin")

	if err := os.WriteFile(src, []byte(program), 0o644); err != nil {
		t.Fatalf("write plugin source: %v", err)
	}
	cmd := exec.Command("go", "build", "-o", bin, src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build plugin: %v\n%s", err, out)
	}

	// Warm up the binary with one throwaway execution. On macOS the FIRST
	// exec of a freshly built unsigned binary can stall for seconds while
	// syspolicyd/XProtect scans it (measured >4s under load), which blows
	// handshake deadlines inside the tests and makes the TestLifecycle_*
	// family flake under -count=N. Every helper program exits promptly once
	// stdin reaches EOF (exec defaults stdin to /dev/null), so this run only
	// pays the scan cost — outside any handshake window. The scan verdict is
	// cached per binary, so subsequent execs (including in-test restarts)
	// start in milliseconds.
	warmCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = exec.CommandContext(warmCtx, bin).Run() // exit status is irrelevant
	return bin
}

func startLifecycleTransport(t *testing.T, binary, pluginName string) *StdioTransport {
	t.Helper()
	transport := NewStdioTransportNamed(binary, pluginName)
	if err := transport.StartWithTimeout(500 * time.Millisecond); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		if transport.cmd != nil && transport.cmd.Process != nil {
			_ = transport.cmd.Process.Kill()
		}
		_ = transport.Close()
	})
	return transport
}

func cleanupRecoverableTransport(t *testing.T, rt *RecoverableTransport) {
	t.Helper()
	t.Cleanup(func() {
		if current := rt.CurrentTransport(); current != nil && current.cmd != nil && current.cmd.Process != nil {
			_ = current.cmd.Process.Kill()
		}
		_ = rt.Close()
	})
}

// stderrCaptureWaitTimeout has one consumer: the long-running stderr-capture
// lifecycle test. The other two consumers now synchronize on the stderrDone
// edge, so this constant no longer keeps a class of sites consistent. This
// ceiling is not calibrated against any environment reproducible today: the
// release pipeline named by its previous rationale was deleted from this
// repository on 2026-06-29, and CI now runs in GitHub Actions.
//
// At the remaining site this is a give-up bound on a genuine failure—stderr
// capture never producing the expected line—so the test fails instead of
// hanging until the package timeout. It is not a budget spent by the healthy
// path. In five runs at load average 30, the condition was satisfied on the
// first poll in 792ns–1.8µs: the test waits only after ExchangeHandshake has
// completed, and that round trip already implies the plugin started and wrote
// its stderr line. Sixty seconds is therefore roughly seven orders of magnitude
// above the observed need; it is a conservative choice, not a measured one.
const stderrCaptureWaitTimeout = 60 * time.Second

func waitForLifecycleCondition(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}
