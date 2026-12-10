package pluginserver

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// newClearanceTestServer builds the PRODUCTION plugin shape: no injected
// store, so p.Store() is the lazy proxy over a temp project. A handler that
// asserts a store surface the lazy proxy does not implement fails here.
func newClearanceTestServer(t *testing.T) (*Registry, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "sdlc.db")
	provider, err := weftlocal.New(path, weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := provider.Close(); err != nil {
			t.Error(err)
		}
	})
	registry := NewRegistry()
	registerWorktreeClearance(registry, provider)
	return registry, root
}

func TestWorktreeClearanceHandlerRoundTrip(t *testing.T) {
	registry, root := newClearanceTestServer(t)
	worktree := filepath.Join(root, "tree")
	raw, err := json.Marshal(map[string]any{
		"version":        1,
		"hold_id":        "hold-1",
		"owner":          "owner-1",
		"task_id":        "task-1",
		"run_id":         "run-1",
		"workspace_path": worktree,
		"repo_root":      root,
		"ttl_ms":         60000,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := registry.HandleRequest(t.Context(), "contract", "daemon", daemonproto.MethodPoolWorktreeClearanceBegin, raw)
	if err != nil {
		t.Fatalf("begin handler: %v", err)
	}
	begin, err := daemonproto.DecodePoolWorktreeClearanceResult(result)
	if err != nil {
		t.Fatalf("decode begin result: %v", err)
	}
	if !begin.Clear || begin.Reason != "" || begin.ExpiresAt == "" {
		t.Fatalf("begin result = %+v, want clear with expiry", begin)
	}

	// A second begin for the same path under another hold id is refused while
	// the first hold is live.
	other, err := json.Marshal(map[string]any{
		"version":        1,
		"hold_id":        "hold-2",
		"owner":          "owner-2",
		"task_id":        "task-2",
		"run_id":         "run-2",
		"workspace_path": worktree,
		"repo_root":      root,
		"ttl_ms":         60000,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err = registry.HandleRequest(t.Context(), "contract", "daemon", daemonproto.MethodPoolWorktreeClearanceBegin, other)
	if err != nil {
		t.Fatalf("second begin handler: %v", err)
	}
	begin, err = daemonproto.DecodePoolWorktreeClearanceResult(result)
	if err != nil {
		t.Fatalf("decode second begin result: %v", err)
	}
	if begin.Clear || begin.Reason != "clearance-held" {
		t.Fatalf("second begin result = %+v, want clearance-held", begin)
	}

	// Ending with the wrong owner fails while the hold is live.
	if _, err := registry.HandleRequest(t.Context(), "contract", "daemon", daemonproto.MethodPoolWorktreeClearanceEnd, json.RawMessage(`{"version":1,"hold_id":"hold-1","owner":"other"}`)); err == nil {
		t.Fatal("wrong-owner end accepted")
	}

	endRaw := json.RawMessage(`{"version":1,"hold_id":"hold-1","owner":"owner-1"}`)
	if _, err := registry.HandleRequest(t.Context(), "contract", "daemon", daemonproto.MethodPoolWorktreeClearanceEnd, endRaw); err != nil {
		t.Fatalf("end handler: %v", err)
	}
}

func TestWorktreeClearanceHandlerRejectsUnknownVersion(t *testing.T) {
	registry, _ := newClearanceTestServer(t)
	if _, err := registry.HandleRequest(t.Context(), "contract", "daemon", daemonproto.MethodPoolWorktreeClearanceEnd, json.RawMessage(`{"version":9,"hold_id":"h","owner":"o"}`)); err == nil {
		t.Fatal("unknown version accepted")
	}
}
