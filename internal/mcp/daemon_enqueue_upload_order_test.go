package mcp_test

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

// countingUploader records how many times Upload was invoked, so an arm can
// prove the upload never ran at all (count 0) rather than merely that its
// result was unused.
type countingUploader struct {
	calls int
}

func (u *countingUploader) Upload(_ context.Context, _, _ string) (*daemonproto.WorkspaceUploadResult, error) {
	u.calls++
	return &daemonproto.WorkspaceUploadResult{ArtifactURI: "artifact://t3.tar.gz", SHA256: "t3sha"}, nil
}

// cloudWorkflowTool wires a task-id enqueue against the REAL foreign-vocabulary
// process resolver with cloud dispatch, a counting uploader and the given
// start-state resolver. It deliberately leaves the target "cloud" so the
// upload block is reachable.
func cloudWorkflowTool(t *testing.T, enqueuer mcp.TaskEnqueuer, uploader mcp.WorkspaceUploader, resolver mcp.WorkflowStartStateResolver) *mcp.DaemonTool {
	t.Helper()
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})
	dispatchDeps := mcp.DispatchDeps{
		Hydrator:  &mockHydrator{},
		Lifecycle: &mockLifecycle{status: "processing"},
	}
	return mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:                   enqueuer,
		LocalEnqueuer:              enqueuer,
		DispatchDeps:               &dispatchDeps,
		ProcessResolver:            newForeignVocabResolver(t),
		PrerequisitePolicy:         allowPrerequisitePolicy,
		WorkspaceUploader:          uploader,
		WorkflowStartStateResolver: resolver,
	})
}

// TestEnqueueCloudWorkflowDeclinePaysNoUpload pins the ORDERING fix for T3: the
// workflow is resolved and the plugin asked BEFORE the workspace upload, so a
// dispatch the plugin declines pays no upload.
//
// The observable is the counting uploader's call count, not a log line: on the
// pre-fix order the decline is returned from applyPluginStartState AFTER
// uploadWithRetry has already run, so count is 1; after the hoist the refusal
// happens first and count is 0.
func TestEnqueueCloudWorkflowDeclinePaysNoUpload(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	uploader := &countingUploader{}
	fake := &fakeStartStateResolver{err: &transport.ProtocolError{
		Code:    daemonproto.CodeWorkflowStartDeclined,
		Message: "status is not owned by this plugin",
		Details: map[string]any{
			daemonproto.ErrorKindDetailKey: daemonproto.ErrorKindWorkflowStartDeclined,
		},
	}}
	tool := cloudWorkflowTool(t, enqueuer, uploader, fake)

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "t3-decline",
		"workflow": "simple-pipeline",
		"target":   "cloud",
		"executor": "test-exec",
	})
	if !result.IsError {
		t.Fatalf("expected the plugin decline to refuse the enqueue; got success: %s", daemonResultText(t, result))
	}
	text := daemonResultText(t, result)
	if !startStateTextHasAll(text, "workflow_start_state declined", "t3-decline") {
		t.Errorf("error %q must name the decline and the task", text)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("a lease was submitted (task %q) despite the decline", enqueuer.lastReq.TaskID)
	}
	if uploader.calls != 0 {
		t.Fatalf("workspace Upload was called %d time(s) on a dispatch the plugin DECLINED; want 0 — the workflow must be resolved and the plugin asked BEFORE the upload so a refused dispatch pays no upload", uploader.calls)
	}
}

// TestEnqueueCloudBadWorkflowPaysNoUpload is the second discriminating arm: the
// workflow NAME does not resolve (no such process), so resolveWorkflowSpec fails
// before any start-state ask. That refusal must also precede the upload.
func TestEnqueueCloudBadWorkflowPaysNoUpload(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	uploader := &countingUploader{}
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{StartState: "pending", ProcessName: "simple-pipeline"}}
	tool := cloudWorkflowTool(t, enqueuer, uploader, fake)

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "t3-bad-workflow",
		"workflow": "no-such-process",
		"target":   "cloud",
		"executor": "test-exec",
	})
	if !result.IsError {
		t.Fatalf("expected an unresolvable workflow to refuse the enqueue; got success: %s", daemonResultText(t, result))
	}
	text := daemonResultText(t, result)
	if !startStateTextHasAll(text, "failed to resolve workflow", "no-such-process") {
		t.Errorf("error %q must name the resolution failure and the workflow", text)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("a lease was submitted (task %q) despite the resolution failure", enqueuer.lastReq.TaskID)
	}
	if fake.calls != 0 {
		t.Errorf("the start-state resolver was asked %d time(s) after a failed resolution; want 0", fake.calls)
	}
	if uploader.calls != 0 {
		t.Fatalf("workspace Upload was called %d time(s) for a workflow that does not resolve; want 0 — the workflow must be resolved and the plugin asked BEFORE the upload so a refused dispatch pays no upload", uploader.calls)
	}
}

// countingEnqueuer wraps mockEnqueuer to count SubmitTask calls, so the success
// arm can pin "exactly one submission" alongside the payload it received.
type countingEnqueuer struct {
	mockEnqueuer
	submits int
}

func (e *countingEnqueuer) SubmitTask(ctx context.Context, req mcp.EnqueueRequest) error {
	e.submits++
	return e.mockEnqueuer.SubmitTask(ctx, req)
}

// failingUploader always fails with a non-retryable error, so uploadWithRetry
// bails on the first attempt.
type failingUploader struct{ err error }

func (u *failingUploader) Upload(_ context.Context, _, _ string) (*daemonproto.WorkspaceUploadResult, error) {
	return nil, u.err
}

// TestEnqueueCloudWorkflowSuccessPayloadUnchanged is the AC 2 guard: hoisting
// the workflow block above the upload must change NOTHING on the success path.
// It asserts the complete payload the queue receives and MUST PASS BOTH before
// and after the move — the recorded pre-move green is what proves the reordering
// did not move the spec, the labels, or the contract.
func TestEnqueueCloudWorkflowSuccessPayloadUnchanged(t *testing.T) {
	enqueuer := &countingEnqueuer{}
	uploader := &countingUploader{}
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
		StartState:  "processing",
		Source:      daemonproto.WorkflowStartSourceStatusMatch,
		ProcessName: "simple-pipeline",
	}}
	tool := cloudWorkflowTool(t, enqueuer, uploader, fake)

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "t3-success",
		"workflow": "simple-pipeline",
		"target":   "cloud",
		"executor": "test-exec",
	})
	if result.IsError {
		t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
	}

	if uploader.calls != 1 {
		t.Errorf("workspace Upload calls = %d, want exactly 1 on the success path", uploader.calls)
	}
	if enqueuer.submits != 1 {
		t.Errorf("SubmitTask calls = %d, want exactly 1", enqueuer.submits)
	}

	req := enqueuer.lastReq
	if req.TaskID != "t3-success" {
		t.Errorf("TaskID = %q, want %q", req.TaskID, "t3-success")
	}
	if got := req.Labels["dispatch_mode"]; got != "push" {
		t.Errorf("Labels[dispatch_mode] = %q, want %q", got, "push")
	}
	// Guarded enqueue acceptance: routing root is frozen alongside the existing dispatch mode.
	if len(req.Labels) != 2 || req.Labels["project_root"] == "" {
		t.Errorf("Labels = %v, want exactly dispatch_mode=push and the frozen project_root", req.Labels)
	}

	c := req.Contract
	if c.WorkspaceMode != "tarball" {
		t.Errorf("WorkspaceMode = %q, want %q", c.WorkspaceMode, "tarball")
	}
	if c.WorkspaceURI != "artifact://t3.tar.gz" {
		t.Errorf("WorkspaceURI = %q, want the uploader's ArtifactURI", c.WorkspaceURI)
	}
	if c.WorkspaceSHA256 != "t3sha" {
		t.Errorf("WorkspaceSHA256 = %q, want the uploader's SHA256", c.WorkspaceSHA256)
	}
	if c.RevisionBudget != 10 {
		t.Errorf("RevisionBudget = %d, want 10", c.RevisionBudget)
	}
	if c.ExecutionTimeout == "" {
		t.Error("ExecutionTimeout is empty; want the dispatch config's timeout")
	}
	if c.GateNames != nil {
		t.Errorf("GateNames = %v, want nil", c.GateNames)
	}

	if req.Workflow == nil {
		t.Fatal("Workflow is nil; want the resolved workflow spec")
	}
	if req.Workflow.ProcessName != "simple-pipeline" {
		t.Errorf("Workflow.ProcessName = %q, want %q", req.Workflow.ProcessName, "simple-pipeline")
	}
	if req.Workflow.StartState != "processing" {
		t.Errorf("Workflow.StartState = %q, want the plugin's answer %q", req.Workflow.StartState, "processing")
	}
	if req.Workflow.TargetState != "done" {
		t.Errorf("Workflow.TargetState = %q, want the definition's terminal %q", req.Workflow.TargetState, "done")
	}
	if req.Workflow.ProcessYAML == "" {
		t.Error("Workflow.ProcessYAML is empty; want the resolved definition embedded")
	}
}

// TestEnqueueCloudDoublyBadPrefersWorkflowError pins the ONE failure-semantics
// change the reordering introduces. Before the move the upload ran first, so a
// request that was bad in BOTH ways (unresolvable workflow AND a failing upload)
// reported the upload error. After the move the workflow error wins because the
// workflow block runs first. This arm is RED before the move and GREEN after;
// the change is acceptable (the workflow error names the real authoring mistake,
// an unresolvable process) and this test states it explicitly rather than
// leaving it implicit.
func TestEnqueueCloudDoublyBadPrefersWorkflowError(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	uploader := &failingUploader{err: context.DeadlineExceeded}
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{StartState: "pending", ProcessName: "simple-pipeline"}}
	tool := cloudWorkflowTool(t, enqueuer, uploader, fake)

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "t3-doubly-bad",
		"workflow": "no-such-process",
		"target":   "cloud",
		"executor": "test-exec",
	})
	if !result.IsError {
		t.Fatalf("expected a refusal; got success: %s", daemonResultText(t, result))
	}
	text := daemonResultText(t, result)
	if !startStateTextHasAll(text, "failed to resolve workflow", "no-such-process") {
		t.Errorf("error %q must be the WORKFLOW error: the workflow block now runs before the upload, so a doubly-bad request reports the unresolvable workflow rather than the upload failure", text)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("a lease was submitted (task %q) despite the refusal", enqueuer.lastReq.TaskID)
	}
}
