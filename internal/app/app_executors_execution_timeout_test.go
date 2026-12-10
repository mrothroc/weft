package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// TestBuildDaemonToolDeps_ExecutionTimeoutFromDaemonYAML proves the daemon.yaml
// execution_timeout value reaches the MCP deps that are copied onto the
// enqueue/redispatch contract. Since the value is now re-read per dispatch, the
// assertion goes through the wired DispatchConfigSource (the boot-value field is
// only the fallback for callers with no source). The key is the per-attempt cap
// enforced by core/executor, distinct from session_timeout.
func TestBuildDaemonToolDeps_ExecutionTimeoutFromDaemonYAML(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // isolate mergeGlobalExecutors

	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yamlContent := "max_concurrent: 2\nsession_timeout: 5m\nexecution_timeout: 45s\nexecutors:\n  - name: claude\n    adapter: claude\n    max_concurrent: 1\n"
	if err := os.WriteFile(filepath.Join(weftDir, "daemon.yaml"), []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	deps, _, _ := buildDaemonToolDeps(root, "", mustExecutorRegistry(t), mcp.DispatchDeps{}, nil, nil, nil, nil, nil, runtimepath.Capture())

	if deps.DispatchConfigSource == nil {
		t.Fatal("DispatchConfigSource not wired; the timeout can no longer follow daemon.yaml")
	}
	snap, err := deps.DispatchConfigSource()
	if err != nil {
		t.Fatalf("DispatchConfigSource: %v", err)
	}
	if snap.ExecutionTimeout != 45*time.Second {
		t.Fatalf("snapshot ExecutionTimeout = %v, want 45s from daemon.yaml", snap.ExecutionTimeout)
	}
}

// TestBuildDaemonToolDeps_ExecutionTimeoutDefaultsWhenUnset pins that a project
// with no daemon.yaml still carries the documented positive cap rather than a
// zero that the tool would have to guess at. The default comes from
// daemon.DefaultConfig() through the same per-dispatch source.
func TestBuildDaemonToolDeps_ExecutionTimeoutDefaultsWhenUnset(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	deps, _, _ := buildDaemonToolDeps(t.TempDir(), "", mustExecutorRegistry(t), mcp.DispatchDeps{}, nil, nil, nil, nil, nil, runtimepath.Capture())

	snap, err := deps.DispatchConfigSource()
	if err != nil {
		t.Fatalf("DispatchConfigSource: %v", err)
	}
	if snap.ExecutionTimeout != 30*time.Minute {
		t.Fatalf("snapshot ExecutionTimeout = %v, want the 30m default", snap.ExecutionTimeout)
	}
}
