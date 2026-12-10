package cliartifact

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFixtureGoMetadata(t *testing.T) {
	const gateEnv = "GO_WEFT_CLI_GO_LOCK"
	t.Setenv(gateEnv, "")
	env := os.Environ()
	cache := t.TempDir()
	query := func(args ...string) *exec.Cmd {
		cmd := OwnedGoCommand(t, t.Context(), args...)
		cmd.Env = replaceEnv(replaceEnv(env, "GOMODCACHE", filepath.Join(cache, "mod")), "GOCACHE", filepath.Join(cache, "build"))
		return cmd
	}
	t.Run("outside_compile_lock", func(t *testing.T) {
		compileLog.Lock()
		before := len(compileLog.records)
		compileLog.Unlock()
		compiles := proofMetrics.compiles.Load()
		cmds := []*exec.Cmd{query("env", "GOMODCACHE"), query("env", "GOCACHE")}
		want := []string{filepath.Join(cache, "mod"), filepath.Join(cache, "build")}
		artifacts.compileMu.Lock()
		defer artifacts.compileMu.Unlock()
		for i, cmd := range cmds {
			type result struct {
				raw []byte
				err error
			}
			done := make(chan result, 1)
			go func() {
				raw, err := RunFixtureGoOutput(cmd)
				done <- result{raw, err}
			}()
			select {
			case got := <-done:
				if got.err != nil || strings.TrimSpace(string(got.raw)) != want[i] {
					t.Fatalf("%v: got %q, %v, want %q", cmd.Args[1:], got.raw, got.err, want[i])
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("%v blocked while compileMu was held", cmd.Args[1:])
			}
		}
		compileLog.Lock()
		after := len(compileLog.records)
		compileLog.Unlock()
		if proofMetrics.compiles.Load() != compiles || after != before {
			t.Fatal("cache metadata recorded a compile or compile-lock event")
		}
	})
	t.Run("refused_before_launch", func(t *testing.T) {
		for _, args := range [][]string{
			{"test", "-c", "./internal/cli"},
			{"env", "-w", "GOCACHE=" + filepath.Join(cache, "forbidden")},
			{"env", "GOCACHE", "GOMODCACHE"},
			{"env", "GOROOT"},
		} {
			cmd := query(args...)
			if _, err := RunFixtureGoOutput(cmd); err == nil || !strings.Contains(err.Error(), "requires env GOMODCACHE or env GOCACHE") || cmd.Process != nil {
				t.Fatalf("%v was not refused before launch: %v", args, err)
			}
		}
		cmd := exec.CommandContext(t.Context(), filepath.Join(cache, "foreign"), "env", "GOCACHE")
		if _, err := RunFixtureGoOutput(cmd); err == nil || !strings.Contains(err.Error(), "foreign Go command program") || cmd.Process != nil {
			t.Fatalf("foreign query was not refused before launch: %v", err)
		}
	})
	t.Run("operator_gate_before_launch", func(t *testing.T) {
		gate := filepath.Join(t.TempDir(), "go.lock")
		if err := os.WriteFile(gate, []byte("MALFORMED"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(gateEnv, gate)
		cmd := query("env", "GOCACHE")
		if _, err := RunFixtureGoOutput(cmd); err == nil || !strings.Contains(err.Error(), "unknown M1 lock state") || cmd.Process != nil {
			t.Fatalf("gate did not refuse before launch: %v", err)
		}
	})
}
