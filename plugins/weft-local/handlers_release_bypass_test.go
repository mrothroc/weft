package weftlocal

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/embeddedstorage"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

// newBypassTestPlugin boots a plugin over a temp SQLite store and creates a
// project + release, returning the release and task IDs.
func newBypassTestPlugin(t *testing.T) (*Plugin, string, string) {
	t.Helper()
	dir := t.TempDir()
	p, err := New(initializeLazyStoreRoot(t, dir), WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	p.SetReleaseTransitionGate(func(ctx context.Context, releaseID, from, to string, intent service.ReleaseTransitionIntent) error {
		return embeddedstorage.RunReleaseTransitionGate(ctx, p.Store(), releaseID, from, to, intent)
	})

	ctx := context.Background()
	res, err := p.HandleRequest(ctx, "projects", json.RawMessage(`{"action":"create","name":"bypass-proj"}`))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	var proj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res, &proj); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}

	res, err = p.HandleRequest(ctx, "releases", json.RawMessage(`{"action":"create","project_id":"`+proj.ID+`","name":"r1"}`))
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	var rel struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res, &rel); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}

	res, err = p.HandleRequest(ctx, "tasks", json.RawMessage(`{"action":"create","project_id":"`+proj.ID+`","release_id":"`+rel.ID+`","name":"release gate task","description":"Wire release deploy gate.","acceptance_criteria":"Release deploy is gated.","priority":"medium"}`))
	if err != nil {
		t.Fatalf("create release task: %v", err)
	}
	var task struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res, &task); err != nil {
		t.Fatalf("unmarshal task: %v", err)
	}

	if _, err := p.HandleRequest(ctx, "releases", json.RawMessage(`{"action":"update","id":"`+rel.ID+`","status":"in_progress"}`)); err != nil {
		t.Fatalf("planned->in_progress: %v", err)
	}
	return p, rel.ID, task.ID
}

func completeBypassReleaseTask(t *testing.T, p *Plugin, taskID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := p.HandleRequest(ctx, "tasks", json.RawMessage(`{"action":"claim","id":"`+taskID+`","agent_id":"release-gate-test"}`)); err != nil {
		t.Fatalf("claim release task: %v", err)
	}
	liveCall(t, p, "tasks", map[string]any{"action": "update", "task_id": taskID, "status": "in_progress"})
	if _, err := p.HandleRequest(ctx, "tasks", json.RawMessage(`{"action":"complete","id":"`+taskID+`","agent_id":"release-gate-test","summary":"release task complete"}`)); err != nil {
		t.Fatalf("complete release task: %v", err)
	}
}

func withCleanPushedGitCwdForBypass(t *testing.T, p *Plugin, releaseID string) {
	t.Helper()
	remote := t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}

	local := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = local
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "--initial-branch=main")
	run("config", "user.email", "t@t.test")
	run("config", "user.name", "tester")
	run("commit", "--allow-empty", "-m", "init")
	run("remote", "add", "origin", remote)
	run("push", "-u", "origin", "main")
	t.Chdir(local)
	if _, err := p.HandleRequest(context.Background(), "releases",
		json.RawMessage(`{"action":"update","id":"`+releaseID+`","labels":["repo:`+filepath.Base(local)+`"]}`)); err != nil {
		t.Fatalf("set release repo label: %v", err)
	}
}

func TestStdioReleaseUpdateInProcessDeployBlockedWithoutReview(t *testing.T) {
	p, relID, taskID := newBypassTestPlugin(t)
	withCleanPushedGitCwdForBypass(t, p, relID)
	completeBypassReleaseTask(t, p, taskID)

	_, err := p.HandleRequest(context.Background(), "releases",
		json.RawMessage(`{"action":"update","id":"`+relID+`","status":"deployed"}`))
	if err == nil {
		t.Fatal("in-process releases update must reject deploy with no code review")
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "code_review") && !strings.Contains(msg, "code-review") && !strings.Contains(msg, "code review") {
		t.Fatalf("rejection should reference code review, got: %v", err)
	}
	if !strings.Contains(msg, "release_shipped") && !strings.Contains(msg, "gate") {
		t.Fatalf("rejection should reference the release gate, got: %v", err)
	}
}

// TestStdioReleaseUpdateBareForceDeployRejected is the fail-closed proof on
// the production stdio tools path: a bare force=true on in_progress->deployed
// is REJECTED at the service boundary. Before this change these arguments
// were silently dropped by updateReleaseParams, so a bare force "succeeded"
// by accident of being ignored; the explicit ReleaseTransitionIntent now
// flows and the shared fail-closed predicate fires.
func TestStdioReleaseUpdateBareForceDeployRejected(t *testing.T) {
	p, relID, taskID := newBypassTestPlugin(t)
	withCleanPushedGitCwdForBypass(t, p, relID)
	completeBypassReleaseTask(t, p, taskID)

	_, err := p.HandleRequest(context.Background(), "releases",
		json.RawMessage(`{"action":"update","id":"`+relID+`","status":"deployed","force":true}`))
	if err == nil {
		t.Fatal("bare force=true in_progress->deployed must be rejected on the stdio tools path")
	}
	if !strings.Contains(err.Error(), "allow_skip_code_review") {
		t.Fatalf("rejection should steer the operator to the explicit bypass, got: %v", err)
	}
}

// TestStdioReleaseUpdateExplicitSkipIntentAccepted verifies the explicit
// operator escape hatch still works end-to-end through the stdio tools path
// (intent parsed, audit path exercised, update applied).
func TestStdioReleaseUpdateExplicitSkipIntentAccepted(t *testing.T) {
	p, relID, taskID := newBypassTestPlugin(t)
	withCleanPushedGitCwdForBypass(t, p, relID)
	completeBypassReleaseTask(t, p, taskID)

	res, err := p.HandleRequest(context.Background(), "releases",
		json.RawMessage(`{"action":"update","id":"`+relID+`","status":"deployed","force":true,"allow_skip_code_review":true,"operator":"op-1","bypass_reason":"test escape hatch"}`))
	if err != nil {
		t.Fatalf("explicit skip intent rejected: %v", err)
	}
	var rel model.Release
	if err := json.Unmarshal(res, &rel); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}
	if rel.Status != string(model.ReleaseStatusDeployed) {
		t.Fatalf("status = %q, want deployed", rel.Status)
	}
}

// TestStdioReleaseUpdateNormalPathUnchanged pins byte-equivalence for the
// normal (no-bypass) path: a plain status update without bypass arguments
// behaves exactly as before the explicit-intent plumbing landed.
func TestStdioReleaseUpdateNormalPathUnchanged(t *testing.T) {
	p, relID, _ := newBypassTestPlugin(t)

	res, err := p.HandleRequest(context.Background(), "releases",
		json.RawMessage(`{"action":"update","id":"`+relID+`","status":"planned"}`))
	if err != nil {
		t.Fatalf("normal status update failed: %v", err)
	}
	var rel model.Release
	if err := json.Unmarshal(res, &rel); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}
	if rel.Status != string(model.ReleaseStatusPlanned) {
		t.Fatalf("status = %q, want planned", rel.Status)
	}
}
