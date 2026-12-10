package weftlocal

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// liveLaneSnapshot builds a WorkerLaneSnapshot from the REAL host worker-listing
// path (project daemon.yaml -> LocalWorkerLister -> SnapshotFromWorkers), proving
// production sourcing rather than a hand-constructed struct. The lane hint
// reflects the project's CONFIGURED executors, so no worker process needs to be
// running for the snapshot to be non-empty.
func liveLaneSnapshot(t *testing.T, engines ...string) mcp.WorkerLaneSnapshot {
	t.Helper()
	root := t.TempDir()
	var b strings.Builder
	b.WriteString("max_concurrent: 1\nexecutors:\n")
	for _, e := range engines {
		fmt.Fprintf(&b, "  - name: %s\n    adapter: %s\n    max_concurrent: 1\n", e, e)
	}
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "daemon.yaml"), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write daemon.yaml: %v", err)
	}
	lister := mcp.NewLocalWorkerListerWithSources(
		root,
		func() ([]runtimeregistry.Entry, error) { return nil, nil },
		nil,
	)
	workers, err := lister.ListWorkers(context.Background())
	if err != nil {
		t.Fatalf("ListWorkers: %v", err)
	}
	snap := mcp.SnapshotFromWorkers(workers)
	if snap.Empty() {
		t.Fatal("precondition: configured-executor snapshot should be non-empty")
	}
	return snap
}

// newLaneTestPlugin boots a plugin over a temp store with a project + release
// and returns the plugin, release ID, and project ID.
func newLaneTestPlugin(t *testing.T) (*Plugin, string, string) {
	t.Helper()
	dir := t.TempDir()
	p, err := New(initializeLazyStoreRoot(t, dir), WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	ctx := context.Background()
	res, err := p.HandleRequest(ctx, "projects", json.RawMessage(`{"action":"create","name":"lane-proj"}`))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	var proj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res, &proj); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}

	res, err = p.HandleRequest(ctx, "releases", json.RawMessage(`{"action":"create","project_id":"`+proj.ID+`","name":"lane-rel"}`))
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	var rel struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res, &rel); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}
	return p, rel.ID, proj.ID
}

// guidanceText extracts pattern_guidance.guidance from a wire response, or ""
// when no guidance is present.
func guidanceText(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var env struct {
		PatternGuidance struct {
			Guidance        string `json:"guidance"`
			RequiredActions []struct {
				Command string `json:"command"`
			} `json:"required_actions"`
		} `json:"pattern_guidance"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal response: %v\nraw: %s", err, raw)
	}
	return env.PatternGuidance.Guidance
}

func responseHasAction(t *testing.T, raw json.RawMessage, substr string) bool {
	t.Helper()
	var env struct {
		PatternGuidance struct {
			RequiredActions []struct {
				Command string `json:"command"`
			} `json:"required_actions"`
		} `json:"pattern_guidance"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	for _, a := range env.PatternGuidance.RequiredActions {
		if strings.Contains(a.Command, substr) {
			return true
		}
	}
	return false
}

// transitionInProgress moves the release to in_progress (no _worker_lanes, so no
// lane text on the transition response itself).
func transitionInProgress(t *testing.T, p *Plugin, relID string) {
	t.Helper()
	if _, err := p.HandleRequest(context.Background(), "releases",
		json.RawMessage(`{"action":"update","id":"`+relID+`","status":"in_progress"}`)); err != nil {
		t.Fatalf("planned->in_progress: %v", err)
	}
}

// TestTasksListWorkerHint_LiveSnapshot proves a tasks.list response for an
// in_progress release carries the worker-availability hint when the host pushes
// a non-empty LIVE snapshot through the _worker_lanes argument.
func TestTasksListWorkerHint_LiveSnapshot(t *testing.T) {
	p, relID, _ := newLaneTestPlugin(t)
	transitionInProgress(t, p, relID)

	lanes := liveLaneSnapshot(t, "codex")
	laneJSON, err := json.Marshal(lanes)
	if err != nil {
		t.Fatalf("marshal lanes: %v", err)
	}
	params := json.RawMessage(`{"action":"list","all_projects":true,"release_id":"` + relID + `","_worker_lanes":` + string(laneJSON) + `}`)

	res, err := p.HandleRequest(context.Background(), "tasks", params)
	if err != nil {
		t.Fatalf("tasks list: %v", err)
	}
	guidance := guidanceText(t, res)
	if !strings.Contains(guidance, "Local engines: codex.") {
		t.Fatalf("expected lane summary in guidance, got: %q", guidance)
	}
	if !responseHasAction(t, res, "worker action=list view=execution") {
		t.Fatalf("expected worker action=list view=execution step; response: %s", res)
	}
}

// TestTasksListWorkerHint_RemoteInjectsEnqueue proves the enqueue step is added
// when an async lane (remote) is available.
func TestTasksListWorkerHint_RemoteInjectsEnqueue(t *testing.T) {
	p, relID, _ := newLaneTestPlugin(t)
	transitionInProgress(t, p, relID)

	// Remote-online snapshot derived from the live grouping function.
	lanes := mcp.SnapshotFromWorkers([]mcp.WorkerInfo{{WorkerID: "r1", Source: "remote", Status: "online"}})
	laneJSON, _ := json.Marshal(lanes)
	params := json.RawMessage(`{"action":"list","all_projects":true,"release_id":"` + relID + `","_worker_lanes":` + string(laneJSON) + `}`)

	res, err := p.HandleRequest(context.Background(), "tasks", params)
	if err != nil {
		t.Fatalf("tasks list: %v", err)
	}
	if !responseHasAction(t, res, "daemon action=enqueue") {
		t.Fatalf("expected enqueue step for remote lane; response: %s", res)
	}
}

// TestTasksListWorkerHint_PlannedReleaseNoHint proves the hint is NOT emitted
// for a release that is not in_progress, even with a non-empty snapshot.
func TestTasksListWorkerHint_PlannedReleaseNoHint(t *testing.T) {
	p, relID, _ := newLaneTestPlugin(t) // release left in planned

	lanes := liveLaneSnapshot(t, "codex")
	laneJSON, _ := json.Marshal(lanes)
	params := json.RawMessage(`{"action":"list","all_projects":true,"release_id":"` + relID + `","_worker_lanes":` + string(laneJSON) + `}`)

	res, err := p.HandleRequest(context.Background(), "tasks", params)
	if err != nil {
		t.Fatalf("tasks list: %v", err)
	}
	if g := guidanceText(t, res); strings.Contains(g, "Local engines") {
		t.Fatalf("planned release should not carry worker hint, got: %q", g)
	}
}

// TestTasksListWorkerHint_EmptySnapshotNoHint proves no hint when the host
// pushed no snapshot (the common case when no executors are registered).
func TestTasksListWorkerHint_EmptySnapshotNoHint(t *testing.T) {
	p, relID, _ := newLaneTestPlugin(t)
	transitionInProgress(t, p, relID)

	params := json.RawMessage(`{"action":"list","all_projects":true,"release_id":"` + relID + `"}`)
	res, err := p.HandleRequest(context.Background(), "tasks", params)
	if err != nil {
		t.Fatalf("tasks list: %v", err)
	}
	if g := guidanceText(t, res); strings.Contains(g, "Local engines") {
		t.Fatalf("no snapshot should yield no worker hint, got: %q", g)
	}
}

// TestReleaseUpdateInProgressWorkerHint_LiveSnapshot proves the in_progress
// transition response carries the lane summary + usage guidance when the host
// pushes a LIVE snapshot.
func TestReleaseUpdateInProgressWorkerHint_LiveSnapshot(t *testing.T) {
	p, relID, _ := newLaneTestPlugin(t)

	lanes := liveLaneSnapshot(t, "claude", "codex")
	laneJSON, _ := json.Marshal(lanes)
	params := json.RawMessage(`{"action":"update","id":"` + relID + `","status":"in_progress","_worker_lanes":` + string(laneJSON) + `}`)

	res, err := p.HandleRequest(context.Background(), "releases", params)
	if err != nil {
		t.Fatalf("release update: %v", err)
	}
	guidance := guidanceText(t, res)
	if !strings.Contains(guidance, "Local engines: claude, codex.") {
		t.Fatalf("expected lane summary in release status guidance, got: %q", guidance)
	}
	if !strings.Contains(guidance, "Use local engines for quick tasks") {
		t.Fatalf("expected lane usage guidance, got: %q", guidance)
	}
}

// TestReleaseCreateGuidance_NoLaneTextWhenPlanned proves a freshly created
// (planned) release carries no lane text even when a snapshot is pushed (lanes
// render only for the in_progress branch).
func TestReleaseCreateGuidance_NoLaneTextWhenPlanned(t *testing.T) {
	dir := t.TempDir()
	p, err := New(initializeLazyStoreRoot(t, dir), WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	ctx := context.Background()
	res, err := p.HandleRequest(ctx, "projects", json.RawMessage(`{"action":"create","name":"p"}`))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	var proj struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(res, &proj)

	lanes := liveLaneSnapshot(t, "codex")
	laneJSON, _ := json.Marshal(lanes)
	createParams := json.RawMessage(`{"action":"create","project_id":"` + proj.ID + `","name":"r","_worker_lanes":` + string(laneJSON) + `}`)
	res, err = p.HandleRequest(ctx, "releases", createParams)
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	if g := guidanceText(t, res); strings.Contains(g, "Local engines") {
		t.Fatalf("planned create should not render lanes, got: %q", g)
	}
}
