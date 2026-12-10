package e2eutil

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	mcpStderrHelperEnv    = "GO_WANT_MCP_STDERR_HELPER"
	mcpStderrHelperBinary = "GO_WANT_MCP_STDERR_HELPER_BINARY"
)

// TestMCPStderrCaptureHelperProcess is the child body for the stderr-capture
// tests (the TestHelperProcess pattern). With the sentinel unset it is a no-op
// ordinary test; the parent re-execs this same test binary with -test.run
// selecting it, so the child can panic exactly as a real MCP host would.
func TestMCPStderrCaptureHelperProcess(t *testing.T) {
	mode := os.Getenv(mcpStderrHelperEnv)
	if mode == "" {
		return
	}

	reader := bufio.NewReader(os.Stdin)
	if _, err := reader.ReadString('\n'); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "helper: read initialize: %v\n", err)
		os.Exit(3)
	}
	// Answer Initialize with the serverInfo MCPSession asserts.
	if _, err := fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"stderr-helper","version":"0.0.1"}}}`); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "helper: write initialize response: %v\n", err)
		os.Exit(3)
	}

	// Keep reading until stdin closes, like a host serving notifications.
	for {
		if _, err := reader.ReadString('\n'); err != nil {
			break
		}
	}

	if mode == "exit0" {
		os.Exit(0)
	}
	panic("mcp-stderr-helper-panic-marker")
}

// writeStderrHelperServer writes an executable that execs this test binary as
// the helper process. Going through a launcher keeps the test on the existing
// StartMCPWithBinary surface, so the same test also compiles against the code
// before per-session stderr capture existed.
func writeStderrHelperServer(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stderr-helper-mcp.sh")
	script := `#!/bin/sh
exec "$` + mcpStderrHelperBinary + `" -test.run=^TestMCPStderrCaptureHelperProcess$
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatalf("write stderr helper server: %v", err)
	}
	return path
}

func startStderrHelperSession(t *testing.T, mode string) *MCPSession {
	t.Helper()
	helper, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test binary: %v", err)
	}
	server := writeStderrHelperServer(t)
	return StartMCPWithBinary(t, server, filepath.Join(t.TempDir(), "stderr.db"), t.TempDir(),
		mcpStderrHelperEnv+"="+mode, mcpStderrHelperBinary+"="+helper)
}

// TestMCPReapErrorCarriesChildStderr proves the diagnostic gap is closed: a
// child that panics after its stdin closes dies with exit status 2, and the
// join error names the panic and message instead of carrying only the status.
func TestMCPReapErrorCarriesChildStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the helper launcher is a /bin/sh script")
	}
	s := startStderrHelperSession(t, "panic")
	if err := s.Stdin.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}

	err := s.reap(10 * time.Second)
	if err == nil {
		t.Fatal("reap returned nil for a child that panicked")
	}
	for _, want := range []string{"panic:", "mcp-stderr-helper-panic-marker", "exit status 2"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("reap error does not contain %q:\n%v", want, err)
		}
	}
}

// TestMCPReapErrorOmitsEmptyStderrTail is the positive control: a child that
// exits 0 produces no join error and no stderr tail.
func TestMCPReapErrorOmitsEmptyStderrTail(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the helper launcher is a /bin/sh script")
	}
	s := startStderrHelperSession(t, "exit0")
	if err := s.Stdin.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}

	if err := s.reap(10 * time.Second); err != nil {
		t.Fatalf("reap returned an error for a clean child: %v", err)
	}
}
