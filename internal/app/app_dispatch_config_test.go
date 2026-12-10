package app

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// TestBuildDispatchConfigSource_ReReadsDaemonYAML is the app-side AC: the source
// wired into the daemon re-reads daemon.yaml on EVERY call, so an edit made
// after boot governs the next dispatch with no restart.
func TestBuildDispatchConfigSource_ReReadsDaemonYAML(t *testing.T) {
	dir := t.TempDir()
	writeDaemonYAML(t, dir, "worker:\n  allow_cross_directory: false\nexecution_timeout: 90s\n")

	source := buildDispatchConfigSource(dir)

	first, err := source()
	if err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	if first.AllowCrossDirectory {
		t.Error("first snapshot AllowCrossDirectory = true, want false from the file")
	}
	if first.ExecutionTimeout != 90*time.Second {
		t.Errorf("first snapshot ExecutionTimeout = %v, want 90s", first.ExecutionTimeout)
	}

	// Rewrite the file AFTER the first read: no restart, same source.
	writeDaemonYAML(t, dir, "worker:\n  allow_cross_directory: true\nexecution_timeout: 7m\n")

	second, err := source()
	if err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	if !second.AllowCrossDirectory {
		t.Error("second snapshot AllowCrossDirectory = false, want the rewritten true")
	}
	if second.ExecutionTimeout != 7*time.Minute {
		t.Errorf("second snapshot ExecutionTimeout = %v, want the rewritten 7m", second.ExecutionTimeout)
	}
}

// TestBuildDispatchConfigSource_EndToEndAcrossDiskEdit is the end-to-end AC at
// the app layer: a tool built with NewDaemonToolWithDeps and the REAL
// buildDispatchConfigSource wired through DaemonToolDeps (not poked directly on
// the dispatch state) enqueues with 1m30s, then 7m0s after daemon.yaml is
// rewritten on disk mid-session. The enqueuer is supplied directly in the deps
// (buildDaemonToolDeps wires the full runtime, so injecting a capture there is
// not practical); the source under test is the real one from buildDaemonToolDeps.
func TestBuildDispatchConfigSource_EndToEndAcrossDiskEdit(t *testing.T) {
	dir := t.TempDir()
	writeDaemonYAML(t, dir, "execution_timeout: 90s\n")

	enqueuer := newReceiptCaptureEnqueuer(t, dir)
	tool := mcp.NewDaemonToolWithDeps(mustExecutorRegistry(t), mcp.DaemonToolDeps{
		ProjectRoot:          dir,
		Enqueuer:             enqueuer,
		LocalEnqueuer:        enqueuer,
		DispatchDeps:         &mcp.DispatchDeps{Hydrator: appStubHydrator{}},
		DispatchConfigSource: buildDispatchConfigSource(dir),
		ProcessResolver:      fixtureresolver.New(t),
	})

	ordinal := 0
	call := func() {
		ordinal++
		t.Helper()
		req := gomcp.CallToolRequest{}
		req.Params.Name = "daemon"
		req.Params.Arguments = map[string]any{
			"action": "enqueue", "task_id": fmt.Sprintf("task-e2e-%d", ordinal), "executor": "claude",
			"workflow": "simple-pipeline",
		}
		result, err := tool.Handle(context.Background(), req)
		if err != nil {
			t.Fatalf("Handle: %v", err)
		}
		if result.IsError {
			t.Fatalf("enqueue refused: %v", result.Content)
		}
	}

	call()
	if got := enqueuer.lastReq.Contract.ExecutionTimeout; got != "1m30s" {
		t.Fatalf("first contract execution_timeout = %q, want 1m30s", got)
	}

	writeDaemonYAML(t, dir, "execution_timeout: 7m\n")
	call()
	if got := enqueuer.lastReq.Contract.ExecutionTimeout; got != "7m0s" {
		t.Fatalf("second contract execution_timeout = %q, want 7m0s (the on-disk edit must govern)", got)
	}
}

// appCaptureEnqueuer records the last EnqueueRequest as a TaskEnqueuer.
type appCaptureEnqueuer struct {
	receipts *mcp.ProtocolEnqueuer
	lastReq  mcp.EnqueueRequest
}

func (m *appCaptureEnqueuer) SubmitTask(_ context.Context, req mcp.EnqueueRequest) error {
	m.lastReq = req
	return nil
}

// appStubHydrator yields a minimal quest for the task-based enqueue path.
type appStubHydrator struct{}

func (appStubHydrator) Hydrate(_ context.Context, contextMap map[string]any) (*executor.Quest, error) {
	taskID, _ := contextMap["task_id"].(string)
	return &executor.Quest{Task: executor.TaskIdentity{ID: taskID, Title: "e2e"}}, nil
}

// TestBuildDispatchConfigSource_MalformedYAMLRefuses proves the source does NOT
// paper over a bad file with the permissive default: a malformed daemon.yaml
// returns an error (which the handler turns into a refusal), and in particular
// does NOT report allow_cross_directory=true.
func TestBuildDispatchConfigSource_MalformedYAMLRefuses(t *testing.T) {
	dir := t.TempDir()
	writeDaemonYAML(t, dir, "worker:\n  allow_cross_directory: :::not yaml\n")

	source := buildDispatchConfigSource(dir)
	snap, err := source()
	if err == nil {
		t.Fatalf("malformed daemon.yaml returned no error; snapshot = %+v (must refuse, not permit)", snap)
	}
	if snap.AllowCrossDirectory {
		t.Error("a failed re-read reported AllowCrossDirectory=true; that is the permissive default the fix removes")
	}
	if !strings.Contains(err.Error(), "yaml") && !strings.Contains(err.Error(), "unmarshal") {
		t.Logf("note: parse error text did not mention yaml/unmarshal: %v", err)
	}
}
