//go:build darwin || linux

package processtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMCPTimeoutDumpHelper is the child half of
// TestMCPTimeoutDiagnosticsDumpsBlockedHost. It runs only when re-exec'd with
// the sentinel env; an ordinary `go test` run skips it. In "host" mode it
// starts one sleeping grandchild and blocks forever, so the parent's diagnostic
// can enumerate a direct child that never answers. In "grandchild" mode it just
// blocks, to be reaped by the parent.
func TestMCPTimeoutDumpHelper(t *testing.T) {
	mode := os.Getenv("WEFT_MCP_TIMEOUT_DUMP_CHILD")
	if mode == "" {
		t.Skip("child-only helper; driven by TestMCPTimeoutDiagnosticsDumpsBlockedHost")
	}
	if mode == "grandchild" {
		blockForever()
	}
	exe, err := os.Executable()
	if err != nil {
		os.Exit(3)
	}
	child := exec.Command(exe, "-test.run=^TestMCPTimeoutDumpHelper$")
	child.Env = append(os.Environ(), "WEFT_MCP_TIMEOUT_DUMP_CHILD=grandchild")
	if err := child.Start(); err != nil {
		os.Exit(4)
	}
	// Evidence written before the dump: the diagnostic must keep it even though
	// the dump capture resets the sink. Emit it before the pid file so a parent
	// that has seen the grandchild has also seen this line.
	fmt.Fprintln(os.Stderr, mcpPreDumpStderrLine)
	dir := os.Getenv("WEFT_MCP_TIMEOUT_DUMP_DIR")
	if err := os.WriteFile(filepath.Join(dir, "grandchild.pid"), []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil { // #nosec G703 -- The directory is the parent test's temporary directory.
		os.Exit(5)
	}
	blockForever()
}

// mcpPreDumpStderrLine is written by the helper host before it blocks, so the
// timeout diagnostic can prove it retained pre-signal stderr content.
const mcpPreDumpStderrLine = "HOST-STDERR-BEFORE-TIMEOUT"

// blockForever parks the calling goroutine without letting Go's deadlock
// detector fire: a pending timer keeps the runtime from concluding that every
// goroutine is asleep. SIGQUIT (or a parent kill) still ends the process.
func blockForever() {
	for {
		time.Sleep(time.Hour)
	}
}

// TestMCPTimeoutDiagnosticsDumpsBlockedHost proves a timed-out host yields a
// goroutine dump but that the diagnostic never waits on a child that cannot be
// read. It re-execs this test binary as the host so the dump reaches the
// caller-owned capture rather than a weft plugin.
func TestMCPTimeoutDiagnosticsDumpsBlockedHost(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	capture := newMCPStderrCapture(1 << 20)
	host := exec.Command(exe, "-test.run=^TestMCPTimeoutDumpHelper$")
	host.Env = append(os.Environ(), "WEFT_MCP_TIMEOUT_DUMP_CHILD=host", "WEFT_MCP_TIMEOUT_DUMP_DIR="+dir)
	host.Stdout = io.Discard
	host.Stderr = capture
	// A private process group lets cleanup reap the host and its grandchild
	// together even if the test fails before the grandchild pid is published.
	host.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-host.Process.Pid, syscall.SIGKILL)
		_ = host.Wait()
	})
	grandchild := waitForGrandchildPID(t, dir)
	t.Cleanup(func() {
		_ = syscall.Kill(grandchild, syscall.SIGKILL)
	})
	waitForCapturedLine(t, capture, mcpPreDumpStderrLine)
	text := mcpTimeoutDiagnostics(host, capture)
	if !goroutineHeader.MatchString(text) {
		t.Fatalf("host goroutine dump missing from diagnostic:\n%s", text)
	}
	if !strings.Contains(text, mcpPreDumpStderrLine) {
		t.Fatalf("pre-dump stderr evidence missing from diagnostic:\n%s", text)
	}
	if !strings.Contains(text, "--- MCP host stderr before the dump (tail) ---") {
		t.Fatalf("pre-dump stderr section missing from diagnostic:\n%s", text)
	}
	if !strings.Contains(text, "goroutine dump unavailable") {
		t.Fatalf("child unavailable line missing from diagnostic:\n%s", text)
	}
}

func waitForGrandchildPID(t *testing.T, dir string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(filepath.Join(dir, "grandchild.pid"))
		if err == nil {
			pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
			if convErr == nil && pid > 1 {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("helper host did not publish its grandchild pid")
	return 0
}

// waitForCapturedLine blocks until the capture has seen a line, or fails. It is
// the parent side of the helper's pre-dump stderr write; a pipe copy may lag the
// pid file by a scheduling slice.
func waitForCapturedLine(t *testing.T, capture *mcpStderrCapture, line string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(capture.String(), line) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("captured stderr never contained %q", line)
}

// mcpStderrTailBytes bounds the pre-dump stderr evidence kept in a timeout
// diagnostic. The dump section is separate, so capping this tail cannot hide it.
const mcpStderrTailBytes = 64 * 1024

// mcpTimeoutDiagnostics is called only on an MCP timeout. It keeps the tail of
// whatever the host wrote to stderr before the timeout (handshake failures,
// slog errors), then terminates the host and captures the runtime goroutine dump
// SIGQUIT writes to stderr, then names every direct child whose own dump is not
// reachable from that capture. The host's plugin transport owns each child's
// stderr on a private pipe and re-emits it only through slog at debug level, so
// the child dump cannot be recovered without changing what the sessions log; the
// explicit line records that instead. Every wait is bounded so a diagnostic
// never hangs a failing test.
func mcpTimeoutDiagnostics(cmd *exec.Cmd, capture *mcpStderrCapture) string {
	var b strings.Builder
	if capture == nil {
		b.WriteString("--- MCP host goroutine dump ---\n")
		b.WriteString("host stderr was not captured; no goroutine dump available\n")
		return b.String()
	}
	// Keep the pre-signal stderr before reset() discards it. The tail is the
	// evidence nearest the timeout; the beginning of a long session's stderr is
	// the least likely to explain it.
	before := capture.String()
	if len(before) > mcpStderrTailBytes {
		before = before[len(before)-mcpStderrTailBytes:]
	}
	if before != "" {
		b.WriteString("--- MCP host stderr before the dump (tail) ---\n")
		b.WriteString(before)
		if !strings.HasSuffix(before, "\n") {
			b.WriteByte('\n')
		}
	}

	// Snapshot direct children before signalling the host: once it exits they
	// are reparented and no longer enumerable as its children.
	children, childErr := directChildPIDs(cmd.Process.Pid)

	capture.reset()
	b.WriteString("--- MCP host goroutine dump ---\n")
	if err := cmd.Process.Signal(syscall.SIGQUIT); err != nil {
		fmt.Fprintf(&b, "could not signal host %d for a goroutine dump: %v\n", cmd.Process.Pid, err)
	} else {
		waitForGoroutineDump(capture, 2*time.Second)
	}
	dump := capture.String()
	if dump == "" {
		b.WriteString("host produced no goroutine dump within 2s\n")
	} else {
		b.WriteString(dump)
		if !strings.HasSuffix(dump, "\n") {
			b.WriteByte('\n')
		}
	}

	b.WriteString("--- MCP direct child goroutine dumps ---\n")
	if childErr != nil {
		fmt.Fprintf(&b, "could not enumerate direct children of host %d: %v\n", cmd.Process.Pid, childErr)
	}
	if len(children) == 0 {
		b.WriteString(mcpChildDumpUnavailableLine(0))
	} else {
		for _, pid := range children {
			b.WriteString(mcpChildDumpUnavailableLine(pid))
		}
	}
	return b.String()
}

// mcpChildDumpUnavailableLine names the one reason a direct child's dump is not
// in the host's captured stderr. A zero pid yields the un-attributed form used
// when no child could be enumerated.
func mcpChildDumpUnavailableLine(pid int) string {
	const reason = "the host's plugin transport owns its stderr on a private pipe and re-emits it only through slog at debug level (WEFT_LOG_LEVEL=DEBUG)"
	if pid > 0 {
		return fmt.Sprintf("child %d goroutine dump unavailable: %s\n", pid, reason)
	}
	return "direct child goroutine dump unavailable: " + reason + "\n"
}

// goroutineHeader matches a runtime goroutine header across Go versions: older
// runtimes print "goroutine 1 [running]:" while Go 1.27 inserts scheduler
// fields, "goroutine 1 gp=... m=nil [chan receive]:". Either is a dump.
var goroutineHeader = regexp.MustCompile(`goroutine 1 [^\n]*\[`)

// waitForGoroutineDump polls capture until the host's goroutine header appears
// and the stream has stopped growing, or limit elapses. It never blocks past
// limit.
func waitForGoroutineDump(capture *mcpStderrCapture, limit time.Duration) {
	deadline := time.Now().Add(limit)
	lastSize := -1
	stable := 0
	for time.Now().Before(deadline) {
		text := capture.String()
		size := len(text)
		if goroutineHeader.MatchString(text) && size == lastSize {
			if stable++; stable >= 5 {
				return
			}
		} else {
			stable = 0
		}
		lastSize = size
		time.Sleep(10 * time.Millisecond)
	}
}

// directChildPIDs returns the direct children of pid. Linux reads the process
// table; Darwin asks pgrep. Enumeration is best-effort: a diagnostic reports
// the failure rather than guessing at children.
func directChildPIDs(pid int) ([]int, error) {
	switch runtime.GOOS {
	case "linux":
		return linuxChildPIDs(pid)
	case "darwin":
		return pgrepChildPIDs(pid)
	default:
		return nil, fmt.Errorf("child enumeration unsupported on %s", runtime.GOOS)
	}
}

func linuxChildPIDs(pid int) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		child, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", child))
		if err != nil {
			continue
		}
		// "pid (comm) state ppid": comm may contain spaces and parentheses.
		end := bytes.LastIndexByte(stat, ')')
		if end < 0 || end+2 >= len(stat) {
			continue
		}
		fields := strings.Fields(string(stat[end+2:]))
		if len(fields) < 2 {
			continue
		}
		ppid, err := strconv.Atoi(fields[1])
		if err == nil && ppid == pid {
			pids = append(pids, child)
		}
	}
	return pids, nil
}

func pgrepChildPIDs(pid int) ([]int, error) {
	// Bound the lookup too: enumeration must not turn a bounded diagnostic into
	// a hang if pgrep never returns.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "pgrep", "-P", strconv.Itoa(pid)).Output()
	if err != nil {
		// pgrep exits 1 when there are no matches; that is not an error.
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return nil, nil
		}
		return nil, err
	}
	var pids []int
	for _, field := range strings.Fields(string(out)) {
		if child, err := strconv.Atoi(field); err == nil {
			pids = append(pids, child)
		}
	}
	return pids, nil
}
