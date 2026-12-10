package e2eutil

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// writeFakeMCPServer writes a /bin/sh MCP server that answers exactly one
// initialize request (id 1, with serverInfo so MCPSession.Initialize parses it)
// and then reads until stdin closes, at which point it exits.
func writeFakeMCPServer(t *testing.T) string {
	t.Helper()
	return writeFakeMCPScript(t, "while read -r line; do :; done\n")
}

// writeStuckMCPServer answers initialize and then ignores stdin entirely, so
// only the reap timeout plus Kill can collect it.
func writeStuckMCPServer(t *testing.T) string {
	t.Helper()
	return writeFakeMCPScript(t, "while :; do sleep 1; done\n")
}

// writeFakeMCPScript writes the shared fake server with the given post-read tail.
func writeFakeMCPScript(t *testing.T, tail string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-mcp.sh")
	// The initialize reply carries serverInfo, which MCPSession.Initialize asserts.
	script := `#!/bin/sh
read -r line
printf '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"fake-mcp","version":"0.0.1"}}}\n'
` + tail
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake mcp server: %v", err)
	}
	return path
}

// envMapOf flattens an environment slice so two environments can be compared
// without depending on ordering.
func envMapOf(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok {
			m[k] = v
		}
	}
	return m
}

// TestMCPLaunchInputsMatchEntryPoints pins what each entry point computes for
// the shared launch: the binary, the working directory, and an environment
// equal to BuildTestEnv(dir, dbPath, envPairs...). It spawns nothing, so it
// runs on every OS.
func TestMCPLaunchInputsMatchEntryPoints(t *testing.T) {
	const dbPath = "pinned.db"

	t.Run("StartMCP", func(t *testing.T) {
		spec := newMCPLaunch(t, dbPath)
		if spec.binary != BinaryPath {
			t.Fatalf("binary = %q, want %q", spec.binary, BinaryPath)
		}
		if spec.dir == "" {
			t.Fatal("StartMCP must compute its own temp dir")
		}
		// StartMCP's dir carries the ungated process file, as before the refactor.
		if _, err := os.Stat(filepath.Join(spec.dir, ".weft", "process.yaml")); err != nil {
			t.Fatalf("StartMCP dir lacks the ungated process file: %v", err)
		}
		assertEnvEquals(t, spec.env, BuildTestEnv(spec.dir, dbPath))
	})

	t.Run("StartMCPInDir", func(t *testing.T) {
		dir := t.TempDir()
		spec := mcpLaunchInDir(BinaryPath, dbPath, dir)
		if spec.binary != BinaryPath {
			t.Fatalf("binary = %q, want %q", spec.binary, BinaryPath)
		}
		if spec.dir != dir {
			t.Fatalf("dir = %q, want caller dir %q", spec.dir, dir)
		}
		assertEnvEquals(t, spec.env, BuildTestEnv(dir, dbPath))
	})

	t.Run("StartMCPWithBinary", func(t *testing.T) {
		dir := t.TempDir()
		extra := []string{"WEFT_API_URL=http://example.invalid"}
		spec := mcpLaunchWithBinary("/custom/weft", dbPath, dir, extra...)
		if spec.binary != "/custom/weft" {
			t.Fatalf("binary = %q, want the caller-selected binary", spec.binary)
		}
		if spec.dir != dir {
			t.Fatalf("dir = %q, want caller dir %q", spec.dir, dir)
		}
		assertEnvEquals(t, spec.env, BuildTestEnv(dir, dbPath, extra...))
		// The extra env pair must actually reach the child's environment.
		if got := envMapOf(spec.env)["WEFT_API_URL"]; got != "http://example.invalid" {
			t.Fatalf("extra env pair lost: WEFT_API_URL = %q", got)
		}
	})
}

func assertEnvEquals(t *testing.T, got, want []string) {
	t.Helper()
	gotMap, wantMap := envMapOf(got), envMapOf(want)
	for k, v := range wantMap {
		if gotMap[k] != v {
			t.Fatalf("env[%s] = %q, want %q", k, gotMap[k], v)
		}
	}
	if len(gotMap) != len(wantMap) {
		t.Fatalf("env size %d != %d: %v", len(gotMap), len(wantMap), got)
	}
}

// TestStartMCPSessionLifecycleReapsChild proves the shared teardown for all
// three entry points: closing the session's stdin ends the child, and the
// t.Cleanup registered by the shared launch reaps it. The subtest body only
// closes stdin; the reap assertion runs AFTER t.Run returns, so what it proves
// is the cleanup's own reap, not a reap the test performed itself.
func TestStartMCPSessionLifecycleReapsChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake MCP server is a /bin/sh script")
	}
	fake := writeFakeMCPServer(t)
	dbPath := filepath.Join(t.TempDir(), "lifecycle.db")

	// StartMCP and StartMCPInDir both resolve BinaryPath, so point it at the
	// fake for the duration of the test.
	previous := BinaryPath
	BinaryPath = fake
	t.Cleanup(func() { BinaryPath = previous })

	launches := []struct {
		name   string
		launch func(t *testing.T) *MCPSession
	}{
		{"StartMCP", func(t *testing.T) *MCPSession { return StartMCP(t, dbPath) }},
		{"StartMCPInDir", func(t *testing.T) *MCPSession { return StartMCPInDir(t, dbPath, t.TempDir()) }},
		{"StartMCPWithBinary", func(t *testing.T) *MCPSession { return StartMCPWithBinary(t, fake, dbPath, t.TempDir()) }},
	}
	for _, tc := range launches {
		name, launch := tc.name, tc.launch
		var s *MCPSession
		t.Run(name, func(t *testing.T) {
			s = launch(t)
			// Initialize ran inside the shared launch, so the fake answered and
			// is still alive waiting on stdin. Kill(pid, 0) cannot tell a running
			// child from a zombie, so assert on the state reap actually observes.
			if s.reaped() {
				t.Fatal("child already reaped before teardown; nothing to prove")
			}
			if err := s.Stdin.Close(); err != nil {
				t.Fatalf("close stdin: %v", err)
			}
		})
		// t.Run returned, so the subtest's cleanup has run.
		if s == nil {
			t.Fatalf("%s: launch did not return a session", name)
		}
		if !s.reaped() {
			t.Fatalf("%s: t.Cleanup did not reap the child\n", name)
		}
		if err := s.reap(0); err != nil {
			t.Fatalf("%s: cleanup reap recorded an error: %v", name, err)
		}
	}
}

// TestReapKillsChildThatIgnoresEOF proves the timeout arm of the shared
// teardown: a child that never exits on its own is killed and collected, and
// the bounded second wait returns instead of hanging teardown.
func TestReapKillsChildThatIgnoresEOF(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake MCP server is a /bin/sh script")
	}
	stuck := writeStuckMCPServer(t)
	s := StartMCPWithBinary(t, stuck, filepath.Join(t.TempDir(), "stuck.db"), t.TempDir())
	if s.reaped() {
		t.Fatal("stuck child was reaped before teardown")
	}
	_ = s.Stdin.Close()

	start := time.Now()
	err := s.reap(200 * time.Millisecond)
	elapsed := time.Since(start)
	if !s.reaped() {
		t.Fatal("reap did not record an outcome for the killed child")
	}
	// The kill must have been bounded; two 200ms waits plus slack is plenty.
	if elapsed > 3*time.Second {
		t.Fatalf("reap took %s; the kill path is not bounded", elapsed)
	}
	// A killed child exits with a signal, so an exit error is the CORRECT
	// outcome here; the bounded-timeout error is the failure to avoid.
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("reap error = %v, want the killed child's exit error", err)
	}
	if strings.Contains(err.Error(), "did not exit within") {
		t.Fatalf("reap hit its bounded timeout instead of collecting the killed child: %v", err)
	}
}
