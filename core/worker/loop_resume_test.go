package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// --- resume-specific mock checkpoint store ---

type resumeMockCheckpointStore struct {
	mu          sync.Mutex
	checkpoints map[string]*executor.GateCheckpoint
	runs        map[executor.LeaseRef]executor.RunBinding
	deleteCount int
	listErr     error
}

func newResumeMockCheckpointStore() *resumeMockCheckpointStore {
	return &resumeMockCheckpointStore{
		checkpoints: make(map[string]*executor.GateCheckpoint), runs: map[executor.LeaseRef]executor.RunBinding{},
	}
}

func (m *resumeMockCheckpointStore) SaveCheckpoint(_ context.Context, cp executor.GateCheckpoint) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	stored := cp
	m.checkpoints[cp.TaskID] = &stored
	ref := executor.LeaseRef{Token: cp.LeaseToken, Generation: cp.LeaseGeneration}
	if _, ok := m.runs[ref]; !ok && ref.Token != "" && ref.Generation != "" {
		m.runs[ref] = fixtureRun(ref.Token, ref.Generation)
	}
	return nil
}

func (m *resumeMockCheckpointStore) LoadCheckpoint(_ context.Context, taskID string) (*executor.GateCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp, ok := m.checkpoints[taskID]
	if !ok {
		return nil, errors.New("not found")
	}
	return cp, nil
}

func (m *resumeMockCheckpointStore) DeleteCheckpoint(_ context.Context, taskID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleteCount++
	delete(m.checkpoints, taskID)
	return nil
}

func (m *resumeMockCheckpointStore) ListCheckpoints(_ context.Context) ([]executor.GateCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listErr != nil {
		return nil, m.listErr
	}
	var result []executor.GateCheckpoint
	for _, cp := range m.checkpoints {
		result = append(result, *cp)
	}
	return result, nil
}

func (m *resumeMockCheckpointStore) add(cp executor.GateCheckpoint) {
	m.mu.Lock()
	defer m.mu.Unlock()
	stored := cp
	m.checkpoints[cp.TaskID] = &stored
	ref := executor.LeaseRef{Token: cp.LeaseToken, Generation: cp.LeaseGeneration}
	if _, ok := m.runs[ref]; !ok && ref.Token != "" && ref.Generation != "" {
		m.runs[ref] = fixtureRun(ref.Token, ref.Generation)
	}
}

func (m *resumeMockCheckpointStore) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.checkpoints)
}

// --- resume-specific mock backend ---

type resumeMockBackend struct {
	mu                 sync.Mutex
	completeCalls      []string
	escalateCalls      []resumeEscalateCall
	failCalls          []string
	lastCompleteResult executor.RunResult
}

type resumeEscalateCall struct {
	leaseToken string
	event      executor.EscalationEvent
}

func (m *resumeMockBackend) AckTask(_ context.Context, _ string) error { return nil }
func (m *resumeMockBackend) Progress(_ context.Context, _ string, _ int, _ string) error {
	return nil
}
func (m *resumeMockBackend) Complete(_ context.Context, leaseToken string, result executor.RunResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.completeCalls = append(m.completeCalls, leaseToken)
	m.lastCompleteResult = result
	return nil
}
func (m *resumeMockBackend) Fail(_ context.Context, leaseToken string, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failCalls = append(m.failCalls, leaseToken)
	return nil
}
func (m *resumeMockBackend) Escalate(_ context.Context, leaseToken string, event executor.EscalationEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.escalateCalls = append(m.escalateCalls, resumeEscalateCall{leaseToken, event})
	return nil
}

type resumeCaptureGateRunner struct {
	mu      sync.Mutex
	calls   []string
	outputs []gate.StageOutput
	fn      func(ctx context.Context, gateNames []string, output gate.StageOutput) (*gate.RunResult, error)
}

func (m *resumeCaptureGateRunner) RunGates(ctx context.Context, gateNames []string, output gate.StageOutput) (*gate.RunResult, error) {
	m.mu.Lock()
	m.calls = append(m.calls, gateNames...)
	m.outputs = append(m.outputs, output)
	m.mu.Unlock()
	if m.fn != nil {
		return m.fn(ctx, gateNames, output)
	}
	return approveResult(gateNames[0]), nil
}

func (m *resumeCaptureGateRunner) onlyOutput(t *testing.T) gate.StageOutput {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.outputs) != 1 {
		t.Fatalf("expected 1 gate output, got %d", len(m.outputs))
	}
	return m.outputs[0]
}

// --- helpers ---

func newWorkerLoopForResume(
	reporter executor.TaskSource,
	gateRunner executor.GateRunnerIface,
	store executor.CheckpointStore,
) *WorkerLoop {
	wl := newTestWorkerLoop(
		resumeGrantLeaser{store: store}, // explicit saved-grant provider fixture
		reporter,
		nil, // lifecycle
		nil, // engineFactory
		nil, // provisioner
		gateRunner,
		WorkerIdentity{WorkerID: "test-worker"},
		1,
		0,
		0,
	)
	wl.SetCheckpointStore(store)
	// The recording-store fixture uses this explicitly declared saved grant.
	if _, ok := store.(RunBindingResolver); !ok {
		wl.leaser.(*fixtureRenewalLeaser).savedRun = fixtureRun("lease-resume-1", "1")
	}
	return wl
}

func validCheckpoint(t *testing.T) executor.GateCheckpoint {
	t.Helper()
	// Create a real temporary directory for the workspace.
	tmpDir := t.TempDir()
	return executor.GateCheckpoint{
		CommandID:       "stored-command",
		TaskID:          "task-resume-1",
		LeaseToken:      "lease-resume-1",
		LeaseGeneration: "1",
		ExecutionID:     "resume-execution",
		WorkspacePath:   tmpDir,
		RequiredEngine:  "codex",
		Model:           "gpt-5",
		PassedGates: []gate.GateResult{
			{Passed: true, GateName: "verification"},
		},
		StageOutput: json.RawMessage(`{}`),
		RetryCount:  0,
		GateNames:   []string{"verification", "code_review"},
		CreatedAt:   time.Now().Add(-1 * time.Hour),
		ExpiresAt:   time.Now().Add(23 * time.Hour),
	}
}

func resumeWithCapturedGateData(t *testing.T, cp executor.GateCheckpoint) (any, *resumeMockBackend, *resumeMockCheckpointStore) {
	t.Helper()
	store := newResumeMockCheckpointStore()
	backend := &resumeEvidenceBackend{}
	gateRunner := &resumeCaptureGateRunner{}
	wl := newWorkerLoopForResume(backend, gateRunner, store)

	store.add(cp)
	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(backend.completeCalls) != 1 {
		t.Fatalf("expected 1 complete call, got %d", len(backend.completeCalls))
	}
	if store.count() != 0 {
		t.Fatalf("expected checkpoint to be deleted after successful resume")
	}
	return gateRunner.onlyOutput(t).Data, &backend.resumeMockBackend, store
}

func marshalResumeStageOutput(t *testing.T, data any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal stage output: %v", err)
	}
	return raw
}

// --- tests ---

func TestWorkerLoop_ResumeFromCheckpoint(t *testing.T) {
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}

	// Gate runner that approves all gates.
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)

	cp := validCheckpoint(t)
	store.add(cp)

	// Run resume.
	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Task should be completed.
	if len(backend.completeCalls) != 1 {
		t.Fatalf("expected 1 complete call, got %d", len(backend.completeCalls))
	}
	if backend.completeCalls[0] != "lease-resume-1" {
		t.Errorf("completed with lease token %q, want %q", backend.completeCalls[0], "lease-resume-1")
	}

	// Checkpoint should be deleted.
	if store.count() != 0 {
		t.Error("expected checkpoint to be deleted after successful resume")
	}

	// The remaining gate (code_review) should have been evaluated.
	if len(gateRunner.calls) == 0 {
		t.Error("expected gate runner to be called for remaining gates")
	}
	found := false
	for _, c := range gateRunner.calls {
		if c == "code_review" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected code_review gate to be evaluated, got calls: %v", gateRunner.calls)
	}

	// The completion payload must carry BOTH the pre-checkpoint gate
	// (verification) and the gate evaluated on resume (code_review) — not
	// just cp.PassedGates. Otherwise resumed gates complete without durable
	// evidence.
	gotGates := map[string]bool{}
	for _, gr := range backend.lastCompleteResult.GateResults {
		gotGates[gr.GateName] = true
	}
	if !gotGates["verification"] {
		t.Errorf("completion GateResults missing pre-checkpoint gate 'verification': %+v", backend.lastCompleteResult.GateResults)
	}
	if !gotGates["code_review"] {
		t.Errorf("completion GateResults missing resumed gate 'code_review': %+v", backend.lastCompleteResult.GateResults)
	}
}

func TestWorkerLoop_ResumeGateDataWorkflowInputOverridesRoot(t *testing.T) {
	cp := validCheckpoint(t)
	cp.StageOutput = marshalResumeStageOutput(t, workflowCheckpointOutput{
		WorkflowGateInput: WorkflowGateInput{
			Root:        "/stale/workspace",
			TaskID:      cp.TaskID,
			Title:       "Implement resume",
			Description: "Restore checkpoint data",
			Acceptance:  "Preserve gate context",
		},
		CompletionEvidence: completionCheckpoint{Version: completionCheckpointVersion, EvaluatedPass: new(true)},
	})

	data, _, _ := resumeWithCapturedGateData(t, cp)
	got, ok := data.(WorkflowGateInput)
	if !ok {
		t.Fatalf("gate data type = %T, want WorkflowGateInput", data)
	}
	if got.Root != cp.WorkspacePath {
		t.Errorf("Root = %q, want %q", got.Root, cp.WorkspacePath)
	}
	if got.TaskID != "task-resume-1" {
		t.Errorf("TaskID = %q, want %q", got.TaskID, "task-resume-1")
	}
	if got.Title != "Implement resume" {
		t.Errorf("Title = %q, want %q", got.Title, "Implement resume")
	}
	if got.Description != "Restore checkpoint data" {
		t.Errorf("Description = %q, want %q", got.Description, "Restore checkpoint data")
	}
	if got.Acceptance != "Preserve gate context" {
		t.Errorf("Acceptance = %q, want %q", got.Acceptance, "Preserve gate context")
	}
}

func TestWorkerLoop_ResumeGateDataStringPayload(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cp := validCheckpoint(t)
	cp.StageOutput = json.RawMessage(`"evidence content blob"`)

	data, _, _ := resumeWithCapturedGateData(t, cp)
	got, ok := data.(WorkflowGateInput)
	if !ok {
		t.Fatalf("gate data type = %T, want WorkflowGateInput", data)
	}
	if got.Root != cp.WorkspacePath || got.TaskID != cp.TaskID || got.Artifact != "evidence content blob" {
		t.Errorf("gate data = %+v, want rooted artifact %q", got, "evidence content blob")
	}
}

func TestWorkerLoop_ResumeGateDataFallsBackToWorkspacePath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tests := []struct {
		name        string
		stageOutput json.RawMessage
	}{
		{name: "nil"},
		{name: "empty", stageOutput: json.RawMessage{}},
		{name: "null", stageOutput: json.RawMessage(`null`)},
		{name: "empty object", stageOutput: json.RawMessage(`{}`)},
		{name: "foreign object", stageOutput: json.RawMessage(`{"Evidence":[]}`)},
		{name: "invalid json", stageOutput: json.RawMessage(`{not-json`)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cp := validCheckpoint(t)
			cp.StageOutput = tt.stageOutput

			data, _, _ := resumeWithCapturedGateData(t, cp)
			got, ok := data.(WorkflowGateInput)
			if !ok {
				t.Fatalf("gate data type = %T, want WorkflowGateInput", data)
			}
			if got.Root != cp.WorkspacePath || got.TaskID != cp.TaskID {
				t.Errorf("gate data = %+v, want workspace path %q", got, cp.WorkspacePath)
			}
		})
	}
}

// recordingCheckpointStore captures a snapshot of every SaveCheckpoint call so
// tests can assert the intermediate resume-progress checkpoints, not just the
// final stored state (the upsert store overwrites by task ID).
type recordingCheckpointStore struct {
	mu     sync.Mutex
	saves  []executor.GateCheckpoint
	latest map[string]*executor.GateCheckpoint
}

func newRecordingCheckpointStore() *recordingCheckpointStore {
	return &recordingCheckpointStore{latest: make(map[string]*executor.GateCheckpoint)}
}

func (m *recordingCheckpointStore) SaveCheckpoint(_ context.Context, cp executor.GateCheckpoint) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saves = append(m.saves, cp)
	stored := cp
	m.latest[cp.TaskID] = &stored
	return nil
}

func (m *recordingCheckpointStore) LoadCheckpoint(_ context.Context, taskID string) (*executor.GateCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp, ok := m.latest[taskID]
	if !ok {
		return nil, errors.New("not found")
	}
	return cp, nil
}

func (m *recordingCheckpointStore) DeleteCheckpoint(_ context.Context, taskID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.latest, taskID)
	return nil
}

func (m *recordingCheckpointStore) ListCheckpoints(_ context.Context) ([]executor.GateCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []executor.GateCheckpoint
	for _, cp := range m.latest {
		out = append(out, *cp)
	}
	return out, nil
}

func (m *recordingCheckpointStore) snapshots() []executor.GateCheckpoint {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]executor.GateCheckpoint(nil), m.saves...)
}

// TestWorkerLoop_ResumeCheckpointsProgressPerGate verifies that resume persists
// progress after each accepted gate (CL5 R4 item 13b). Previously
// resumeGateEvaluation never re-saved the checkpoint, so a crash mid-resume
// re-ran every remaining gate (and re-rehydrated) from scratch. We drive a
// checkpoint with two remaining gates whose SECOND gate errors out; the resume
// must have already persisted a checkpoint recording the first remaining gate
// as passed.
func TestWorkerLoop_ResumeCheckpointsProgressPerGate(t *testing.T) {
	store := newRecordingCheckpointStore()
	backend := &resumeMockBackend{}

	// gate1 ("code_review") passes; gate2 ("integration") errors so resume
	// aborts before completion — leaving the checkpoint in place for a later
	// retry that must skip the already-passed gate1.
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		switch names[0] {
		case "code_review":
			return approveResult("code_review"), nil
		case "integration":
			return nil, errors.New("transient gate runner failure")
		default:
			return approveResult(names[0]), nil
		}
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)

	cp := validCheckpoint(t)
	cp.GateNames = []string{"verification", "code_review", "integration"}
	cp.PassedGates = []gate.GateResult{{Passed: true, GateName: "verification"}}
	// Seed the resume queue via SaveCheckpoint (recording store has no add()).
	_ = store.SaveCheckpoint(context.Background(), cp)

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	// The task must NOT complete (gate2 errored).
	if len(backend.completeCalls) != 0 {
		t.Fatalf("expected no completion when a resumed gate errors, got %d", len(backend.completeCalls))
	}

	// At least one SaveCheckpoint snapshot must record code_review as passed,
	// proving progress was persisted before the failing gate.
	snaps := store.snapshots()
	foundProgress := false
	for _, s := range snaps {
		names := map[string]bool{}
		for _, gr := range s.PassedGates {
			if gr.Passed {
				names[gr.GateName] = true
			}
		}
		if names["verification"] && names["code_review"] {
			foundProgress = true
			break
		}
	}
	if !foundProgress {
		t.Fatalf("expected a resume checkpoint recording code_review as passed; saves=%+v", snaps)
	}
}

// TestWorkerLoop_ResumeCheckpointsWorkspacePath verifies the rehydrated/initial
// workspace path is persisted before any resumed gate runs, so a crash on the
// first gate does not lose the path (CL5 R4 item 13b).
func TestWorkerLoop_ResumeCheckpointsWorkspacePath(t *testing.T) {
	store := newRecordingCheckpointStore()
	backend := &resumeMockBackend{}
	// First (and only) remaining gate errors immediately.
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return nil, errors.New("immediate gate failure")
	}}
	wl := newWorkerLoopForResume(backend, gateRunner, store)

	cp := validCheckpoint(t)
	cp.GateNames = []string{"verification", "code_review"}
	cp.PassedGates = []gate.GateResult{{Passed: true, GateName: "verification"}}
	_ = store.SaveCheckpoint(context.Background(), cp)

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	snaps := store.snapshots()
	// The first save is our seed; resume must add at least one more recording
	// the workspace path before the gate ran.
	if len(snaps) < 2 {
		t.Fatalf("expected resume to persist a pre-gate checkpoint, saves=%d", len(snaps))
	}
	if snaps[len(snaps)-1].WorkspacePath != cp.WorkspacePath {
		t.Fatalf("resume checkpoint WorkspacePath = %q, want %q", snaps[len(snaps)-1].WorkspacePath, cp.WorkspacePath)
	}
}

func TestWorkerLoop_ResumeExpiredCheckpoint(t *testing.T) {
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate runner should not be called for expired checkpoint")
		return nil, nil
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)

	cp := validCheckpoint(t)
	cp.ExpiresAt = time.Now().Add(-1 * time.Hour) // expired
	store.add(cp)

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Checkpoint should be deleted.
	if store.count() != 0 {
		t.Error("expected expired checkpoint to be deleted")
	}

	// Task should be escalated with CHECKPOINT_EXPIRED.
	if len(backend.escalateCalls) != 1 {
		t.Fatalf("expected 1 escalate call, got %d", len(backend.escalateCalls))
	}
	if backend.escalateCalls[0].event.Reason != "CHECKPOINT_EXPIRED" {
		t.Errorf("escalation reason = %q, want %q", backend.escalateCalls[0].event.Reason, "CHECKPOINT_EXPIRED")
	}
	assertCheckpointEscalationEngineModel(t, backend, cp)

	// No completion.
	if len(backend.completeCalls) != 0 {
		t.Error("expired checkpoint should not lead to task completion")
	}
}

func TestWorkerLoop_ResumeCorruptedCheckpoint_EmptyWorkspacePath(t *testing.T) {
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate runner should not be called for corrupted checkpoint")
		return nil, nil
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)

	cp := validCheckpoint(t)
	cp.WorkspacePath = "" // corrupted: empty workspace path
	store.add(cp)

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Checkpoint should be deleted.
	if store.count() != 0 {
		t.Error("expected corrupted checkpoint to be deleted")
	}

	// Task should be escalated with CHECKPOINT_CORRUPTED.
	if len(backend.escalateCalls) != 1 {
		t.Fatalf("expected 1 escalate call, got %d", len(backend.escalateCalls))
	}
	if backend.escalateCalls[0].event.Reason != "CHECKPOINT_CORRUPTED" {
		t.Errorf("escalation reason = %q, want %q", backend.escalateCalls[0].event.Reason, "CHECKPOINT_CORRUPTED")
	}
	assertCheckpointEscalationEngineModel(t, backend, cp)
}

func TestWorkerLoop_ResumeCorruptedCheckpoint_EmptyGateNames(t *testing.T) {
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate runner should not be called for corrupted checkpoint")
		return nil, nil
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)

	cp := validCheckpoint(t)
	cp.GateNames = nil // corrupted: no gate names
	store.add(cp)

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Checkpoint should be deleted.
	if store.count() != 0 {
		t.Error("expected corrupted checkpoint to be deleted")
	}

	// Task should be escalated with CHECKPOINT_CORRUPTED.
	if len(backend.escalateCalls) != 1 {
		t.Fatalf("expected 1 escalate call, got %d", len(backend.escalateCalls))
	}
	if backend.escalateCalls[0].event.Reason != "CHECKPOINT_CORRUPTED" {
		t.Errorf("escalation reason = %q, want %q", backend.escalateCalls[0].event.Reason, "CHECKPOINT_CORRUPTED")
	}
	assertCheckpointEscalationEngineModel(t, backend, cp)
}

func TestWorkerLoop_ResumeMissingWorkspace(t *testing.T) {
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate runner should not be called for missing workspace")
		return nil, nil
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)

	cp := validCheckpoint(t)
	cp.WorkspacePath = filepath.Join(os.TempDir(), "nonexistent-workspace-"+t.Name())
	store.add(cp)

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Checkpoint should be deleted.
	if store.count() != 0 {
		t.Error("expected checkpoint to be deleted for missing workspace")
	}

	// Task should be escalated with WORKSPACE_MISSING.
	if len(backend.escalateCalls) != 1 {
		t.Fatalf("expected 1 escalate call, got %d", len(backend.escalateCalls))
	}
	if backend.escalateCalls[0].event.Reason != "WORKSPACE_MISSING" {
		t.Errorf("escalation reason = %q, want %q", backend.escalateCalls[0].event.Reason, "WORKSPACE_MISSING")
	}
	assertCheckpointEscalationEngineModel(t, backend, cp)
}

// stubWorkspaceRehydrator is a test WorkspaceRehydrator. When rehydrateTo is
// set it returns that path; when err is set it fails. It records its calls.
type stubWorkspaceRehydrator struct {
	rehydrateTo string
	err         error
	calls       []stubRehydrateCall
}

type stubRehydrateCall struct {
	uri    string
	taskID string
}

func (s *stubWorkspaceRehydrator) Rehydrate(_ context.Context, uri, taskID string) (string, error) {
	s.calls = append(s.calls, stubRehydrateCall{uri: uri, taskID: taskID})
	if s.err != nil {
		return "", s.err
	}
	return s.rehydrateTo, nil
}

// TestWorkerLoop_ResumeMissingWorkspace_RehydrateSuccess verifies that when the
// local workspace path is gone but the checkpoint carries a workspace URI and a
// rehydrator is configured, the worker rehydrates and resumes (rather than
// escalating WORKSPACE_MISSING).
func TestWorkerLoop_ResumeMissingWorkspace_RehydrateSuccess(t *testing.T) {
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)

	// Rehydrate into a real directory so the resumed pipeline has a valid path.
	rehydratedDir := t.TempDir()
	rehydrator := &stubWorkspaceRehydrator{rehydrateTo: rehydratedDir}
	wl.SetWorkspaceRehydrator(rehydrator)

	cp := validCheckpoint(t)
	cp.WorkspacePath = filepath.Join(os.TempDir(), "gone-workspace-"+t.Name())
	cp.WorkspaceURI = "gs://bucket/task-resume-1/workspace.tar.gz"
	store.add(cp)

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Rehydrator must have been called with the checkpoint's URI + task id.
	if len(rehydrator.calls) != 1 {
		t.Fatalf("expected 1 rehydrate call, got %d", len(rehydrator.calls))
	}
	if rehydrator.calls[0].uri != cp.WorkspaceURI {
		t.Errorf("rehydrate uri = %q, want %q", rehydrator.calls[0].uri, cp.WorkspaceURI)
	}

	// Task should have resumed and completed; no WORKSPACE_MISSING escalation.
	if len(backend.completeCalls) != 1 {
		t.Fatalf("expected 1 complete call after rehydrate, got %d", len(backend.completeCalls))
	}
	for _, e := range backend.escalateCalls {
		if e.event.Reason == "WORKSPACE_MISSING" {
			t.Errorf("did not expect WORKSPACE_MISSING escalation after successful rehydrate")
		}
	}
}

// TestWorkerLoop_ResumeMissingWorkspace_NoURI verifies that a missing workspace
// with no workspace URI escalates WORKSPACE_MISSING even when a rehydrator is
// configured (nothing to rehydrate from).
func TestWorkerLoop_ResumeMissingWorkspace_NoURI(t *testing.T) {
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate runner should not be called when workspace cannot be rehydrated")
		return nil, nil
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)
	rehydrator := &stubWorkspaceRehydrator{rehydrateTo: t.TempDir()}
	wl.SetWorkspaceRehydrator(rehydrator)

	cp := validCheckpoint(t)
	cp.WorkspacePath = filepath.Join(os.TempDir(), "gone-workspace-nouri-"+t.Name())
	cp.WorkspaceURI = "" // no durable URI
	store.add(cp)

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(rehydrator.calls) != 0 {
		t.Errorf("rehydrator should not be called without a workspace URI, got %d calls", len(rehydrator.calls))
	}
	if len(backend.escalateCalls) != 1 || backend.escalateCalls[0].event.Reason != "WORKSPACE_MISSING" {
		t.Fatalf("expected WORKSPACE_MISSING escalation, got %+v", backend.escalateCalls)
	}
	if store.count() != 0 {
		t.Error("expected checkpoint to be deleted on WORKSPACE_MISSING")
	}
}

// TestWorkerLoop_ResumeMissingWorkspace_RehydrateFailure verifies that a
// rehydrator failure preserves the WORKSPACE_MISSING escalation path.
func TestWorkerLoop_ResumeMissingWorkspace_RehydrateFailure(t *testing.T) {
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate runner should not be called when rehydrate fails")
		return nil, nil
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)
	rehydrator := &stubWorkspaceRehydrator{err: errors.New("download failed")}
	wl.SetWorkspaceRehydrator(rehydrator)

	cp := validCheckpoint(t)
	cp.WorkspacePath = filepath.Join(os.TempDir(), "gone-workspace-fail-"+t.Name())
	cp.WorkspaceURI = "gs://bucket/task-resume-1/workspace.tar.gz"
	store.add(cp)

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(rehydrator.calls) != 1 {
		t.Fatalf("expected 1 rehydrate attempt, got %d", len(rehydrator.calls))
	}
	if len(backend.escalateCalls) != 1 || backend.escalateCalls[0].event.Reason != "WORKSPACE_MISSING" {
		t.Fatalf("expected WORKSPACE_MISSING escalation after rehydrate failure, got %+v", backend.escalateCalls)
	}
	if len(backend.completeCalls) != 0 {
		t.Error("rehydrate failure should not complete the task")
	}
}

func TestWorkerLoop_ResumeNoCheckpoints(t *testing.T) {
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate runner should not be called when no checkpoints")
		return nil, nil
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)

	// No checkpoints added.
	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	// No escalations, completions, or failures.
	if len(backend.escalateCalls) != 0 {
		t.Error("expected no escalations when no checkpoints")
	}
	if len(backend.completeCalls) != 0 {
		t.Error("expected no completions when no checkpoints")
	}
}

func TestWorkerLoop_ResumeListError(t *testing.T) {
	store := newResumeMockCheckpointStore()
	store.listErr = errors.New("database locked")
	backend := &resumeMockBackend{}
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate runner should not be called on list error")
		return nil, nil
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)

	// A failed enumeration stops startup visibly rather than polling blind.
	if err := wl.resumePendingCheckpoints(context.Background()); !errors.Is(err, store.listErr) {
		t.Fatalf("startup with a failed list = %v, want the list failure", err)
	}

	// No escalations or completions.
	if len(backend.escalateCalls) != 0 {
		t.Error("expected no escalations on list error")
	}
	if len(backend.completeCalls) != 0 {
		t.Error("expected no completions on list error")
	}
}

func TestWorkerLoop_ResumeNilCheckpointStore(t *testing.T) {
	wl := newTestWorkerLoop(nil, nil, nil, nil, nil, nil, WorkerIdentity{}, 1, 0, 0)
	// No SetCheckpointStore — should not panic.
	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerLoop_ResumeAllGatesAlreadyPassed(t *testing.T) {
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate runner should not be called when all gates already passed")
		return nil, nil
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)

	cp := validCheckpoint(t)
	// All gates are already passed.
	cp.PassedGates = []gate.GateResult{
		{Passed: true, GateName: "verification"},
		{Passed: true, GateName: "code_review"},
	}
	cp.GateNames = []string{"verification", "code_review"}
	store.add(cp)

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Task should be completed immediately.
	if len(backend.completeCalls) != 1 {
		t.Fatalf("expected 1 complete call, got %d", len(backend.completeCalls))
	}

	// Checkpoint should be cleaned up.
	if store.count() != 0 {
		t.Error("expected checkpoint to be deleted after all gates passed")
	}
}

// ctxCancelObservingStore returns ctx.Err() from DeleteCheckpoint when the
// context is already cancelled — modelling the SQLite store's behaviour and
// reproducing the cleanupCheckpoint race that can leave stale checkpoints.
type ctxCancelObservingStore struct {
	resumeMockCheckpointStore
}

func (s *ctxCancelObservingStore) DeleteCheckpoint(ctx context.Context, taskID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.resumeMockCheckpointStore.DeleteCheckpoint(ctx, taskID)
}

type deleteFailingCheckpointStore struct {
	resumeMockCheckpointStore
	err error
}

func (s *deleteFailingCheckpointStore) DeleteCheckpoint(context.Context, string) error {
	return s.err
}

func TestWorkerLoop_CleanupCheckpointMetrics(t *testing.T) {
	originalDeleteTotal := executor.GlobalCheckpointMetrics.DeleteTotal.Load()
	executor.GlobalCheckpointMetrics.DeleteTotal.Store(0)
	t.Cleanup(func() {
		executor.GlobalCheckpointMetrics.DeleteTotal.Store(originalDeleteTotal)
	})

	t.Run("successful delete increments metric and removes checkpoint", func(t *testing.T) {
		store := newResumeMockCheckpointStore()
		store.add(executor.GateCheckpoint{LeaseGeneration: "1", ExecutionID: "resume-execution", TaskID: "task-delete-success"})
		wl := newWorkerLoopForResume(&resumeMockBackend{}, &wfMockGateRunner{}, store)

		wl.cleanupCheckpoint(context.Background(), "task-delete-success")

		if got := executor.GlobalCheckpointMetrics.DeleteTotal.Load(); got != 1 {
			t.Fatalf("DeleteTotal = %d, want 1", got)
		}
		if got := store.count(); got != 0 {
			t.Fatalf("checkpoint count = %d, want 0", got)
		}
	})

	t.Run("failed delete does not increment metric", func(t *testing.T) {
		executor.GlobalCheckpointMetrics.DeleteTotal.Store(0)
		store := &deleteFailingCheckpointStore{
			resumeMockCheckpointStore: *newResumeMockCheckpointStore(),
			err:                       errors.New("delete failed"),
		}
		store.add(executor.GateCheckpoint{LeaseGeneration: "1", ExecutionID: "resume-execution", TaskID: "task-delete-failure"})
		wl := newWorkerLoopForResume(&resumeMockBackend{}, &wfMockGateRunner{}, store)

		wl.cleanupCheckpoint(context.Background(), "task-delete-failure")

		if got := executor.GlobalCheckpointMetrics.DeleteTotal.Load(); got != 0 {
			t.Fatalf("DeleteTotal = %d, want 0", got)
		}
		if got := store.count(); got != 1 {
			t.Fatalf("checkpoint count = %d, want 1", got)
		}
	})
}

// TestWorkerLoop_CleanupCheckpointSurvivesCtxCancel locks in the fix for a
// prior race: cleanupCheckpoint must not observe cancellation of the resume loop's
// ctx, since the cleanup is intentionally best-effort *after* the task has
// already been reported complete. Without the fix, the cleanup races the
// caller's cancel and returns context.Canceled, leaving the checkpoint behind.
func TestWorkerLoop_CleanupCheckpointSurvivesCtxCancel(t *testing.T) {
	store := &ctxCancelObservingStore{
		resumeMockCheckpointStore: *newResumeMockCheckpointStore(),
	}
	wl := newWorkerLoopForResume(&resumeMockBackend{}, &wfMockGateRunner{}, store)

	store.add(executor.GateCheckpoint{LeaseGeneration: "1", ExecutionID: "resume-execution", TaskID: "task-cancel-race"})

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Resume loop ctx is already cancelled by the time cleanup runs.

	wl.cleanupCheckpoint(ctx, "task-cancel-race")

	if store.count() != 0 {
		t.Fatalf("checkpoint not deleted; count = %d (expected 0)", store.count())
	}
	if store.deleteCount != 1 {
		t.Fatalf("DeleteCheckpoint call count = %d (expected 1)", store.deleteCount)
	}
}

func TestWorkerLoop_ResumeGateRejection(t *testing.T) {
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}

	// Gate runner rejects.
	gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return rejectResult(names[0], "first", "second", "repair the configuration"), nil
	}}

	wl := newWorkerLoopForResume(backend, gateRunner, store)

	cp := validCheckpoint(t)
	store.add(cp)

	ctx := executor.WithDiagnosticSanitizer(t.Context(), func(s string) string { return s })
	if err := wl.resumePendingCheckpoints(ctx); err != nil {
		t.Fatal(err)
	}

	// Task should be escalated (not completed) because gate rejected on resume.
	if len(backend.completeCalls) != 0 {
		t.Error("expected no completion on gate rejection")
	}
	if len(backend.escalateCalls) != 1 {
		t.Fatalf("expected 1 escalate call, got %d", len(backend.escalateCalls))
	}
	if backend.escalateCalls[0].event.Reason != "GATE_REJECTED_ON_RESUME" {
		t.Errorf("escalation reason = %q, want %q", backend.escalateCalls[0].event.Reason, "GATE_REJECTED_ON_RESUME")
	}
	event := backend.escalateCalls[0].event
	if event.Metadata["finding_detail"] != "first\nsecond\nrepair the configuration" || !strings.Contains(event.Question, "metadata.finding_detail") {
		t.Fatal("resumed gate rejection lost the omitted finding or its lookup")
	}
	assertCheckpointEscalationEngineModel(t, backend, cp)

	// Checkpoint should be deleted.
	if store.count() != 0 {
		t.Error("expected checkpoint to be deleted after gate rejection")
	}
}

// assertCheckpointEscalationEngineModel asserts a checkpoint-resume escalation
// carried the engine and model recorded on the checkpoint. A worker that only
// has a checkpoint (no TaskLease) must still tell a redispatch which engine and
// model to resume on; otherwise redispatch enqueues an empty required engine.
func assertCheckpointEscalationEngineModel(t *testing.T, backend *resumeMockBackend, cp executor.GateCheckpoint) {
	t.Helper()
	if len(backend.escalateCalls) != 1 {
		t.Fatalf("expected 1 escalate call, got %d", len(backend.escalateCalls))
	}
	meta := backend.escalateCalls[0].event.Metadata
	if meta["engine"] != cp.RequiredEngine {
		t.Errorf("metadata engine = %q, want %q", meta["engine"], cp.RequiredEngine)
	}
	if meta["model"] != cp.Model {
		t.Errorf("metadata model = %q, want %q", meta["model"], cp.Model)
	}
}

func TestResumeCompletionCountsUnavailable(t *testing.T) {
	for _, passed := range []bool{false, true} {
		t.Run(map[bool]string{false: "remaining", true: "all_passed"}[passed], func(t *testing.T) {
			b := &resumeMockBackend{}
			w := newWorkerLoopForResume(b, &resumeCaptureGateRunner{}, nil)
			cp := &executor.GateCheckpoint{LeaseGeneration: "1", ExecutionID: "resume-execution", TaskID: "task", LeaseToken: "lease", WorkspacePath: t.TempDir(), GateNames: []string{"check"}}
			if passed {
				cp.PassedGates = []gate.GateResult{{GateName: "check", Passed: true}}
			}
			if err := w.resumeGateEvaluation(context.Background(), cp); err != nil {
				t.Fatal(err)
			}
			fields := completionFields(t, b.lastCompleteResult)
			if fields["scope"] != "checkpoint_resume" || fields["gate_evaluations"] != nil || fields["revisions"] != nil || fields["disposition"] != nil {
				t.Fatalf("resume fabricated counts: %v", fields)
			}
		})
	}
}

type resumeGrantLeaser struct{ store executor.CheckpointStore }

func (resumeGrantLeaser) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}
func (l resumeGrantLeaser) ResolveRunBinding(ctx context.Context, b executor.LeaseBinding) (executor.RunBinding, error) {
	p, ok := l.store.(RunBindingResolver)
	if !ok {
		return executor.RunBinding{}, errors.New("fixture grant resolver unavailable")
	}
	return p.ResolveRunBinding(ctx, b)
}
func (m *resumeMockCheckpointStore) ResolveRunBinding(_ context.Context, b executor.LeaseBinding) (executor.RunBinding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.checkpoints[b.TaskID]
	if cp == nil || cp.ExecutionID != b.ExecutionID || cp.LeaseToken != b.Lease.Token || cp.LeaseGeneration != b.Lease.Generation {
		return executor.RunBinding{}, errors.New("fixture saved grant unavailable")
	}
	return m.runs[b.Lease], nil
}

func TestWorkerLoop_ResumeCheckpointPruneClassification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*executor.GateCheckpoint)
		want   string
	}{
		{"zero expiry", func(cp *executor.GateCheckpoint) { cp.ExpiresAt = time.Time{} }, "CHECKPOINT_CORRUPTED"},
		{"expired workspace missing", func(cp *executor.GateCheckpoint) { cp.WorkspacePath = "" }, "CHECKPOINT_CORRUPTED"},
		{"expired gates missing", func(cp *executor.GateCheckpoint) { cp.GateNames = nil }, "CHECKPOINT_CORRUPTED"},
		{"valid expired", func(*executor.GateCheckpoint) {}, "CHECKPOINT_EXPIRED"},
		{"missing task", func(cp *executor.GateCheckpoint) { cp.TaskID = "" }, "admission"},
		{"missing token", func(cp *executor.GateCheckpoint) { cp.LeaseToken = "" }, "admission"},
		{"missing execution", func(cp *executor.GateCheckpoint) { cp.ExecutionID = "" }, "admission"},
		{"missing generation", func(cp *executor.GateCheckpoint) { cp.LeaseGeneration = "" }, "admission"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp := validCheckpoint(t)
			cp.ExpiresAt = time.Now().Add(-time.Hour)
			tc.mutate(&cp)
			store := newResumeMockCheckpointStore()
			store.add(cp)
			backend := &resumeMockBackend{}
			gateRunner := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
				t.Fatal("unusable checkpoint reached gate evaluation")
				return nil, nil
			}}
			wl := newWorkerLoopForResume(backend, gateRunner, store)
			corruptBefore := executor.GlobalCheckpointMetrics.PruneCorruptTotal.Load()
			expiredBefore := executor.GlobalCheckpointMetrics.PruneExpiredTotal.Load()
			err := wl.resumePendingCheckpoints(context.Background())
			var wantCorrupt, wantExpired int64
			if tc.want == "admission" {
				var admission *RunAdmissionError
				if !errors.As(err, &admission) || store.count() != 1 || store.deleteCount != 0 || len(backend.escalateCalls) != 0 {
					t.Fatalf("incomplete acquisition must be retained without reporting: err=%v rows=%d deletes=%d escalations=%d", err, store.count(), store.deleteCount, len(backend.escalateCalls))
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if store.count() != 0 || store.deleteCount != 1 || len(backend.escalateCalls) != 1 {
					t.Fatalf("expected one accepted prune: rows=%d deletes=%d escalations=%d", store.count(), store.deleteCount, len(backend.escalateCalls))
				}
				if got := backend.escalateCalls[0].event.Reason; got != tc.want {
					t.Errorf("reason = %q, want %q", got, tc.want)
				}
				if tc.want == "CHECKPOINT_CORRUPTED" {
					wantCorrupt = 1
				} else {
					wantExpired = 1
				}
			}
			if got := executor.GlobalCheckpointMetrics.PruneCorruptTotal.Load() - corruptBefore; got != wantCorrupt {
				t.Errorf("PruneCorruptTotal delta = %d, want %d", got, wantCorrupt)
			}
			if got := executor.GlobalCheckpointMetrics.PruneExpiredTotal.Load() - expiredBefore; got != wantExpired {
				t.Errorf("PruneExpiredTotal delta = %d, want %d", got, wantExpired)
			}
			if len(backend.completeCalls) != 0 {
				t.Fatal("unusable checkpoint completed")
			}
		})
	}
}

type rejectedResumeReporter struct{ resumeMockBackend }

func (r *rejectedResumeReporter) Complete(ctx context.Context, token string, result executor.RunResult) error {
	_ = r.resumeMockBackend.Complete(ctx, token, result)
	return daemonproto.DecodeWorkerCompleteDeliveryError(daemonproto.EncodeWorkerCompleteRefusal("result_required"))
}

func TestCheckpointCompleteRefusalNoFallback(t *testing.T) {
	cp := validCheckpoint(t)
	store := newResumeMockCheckpointStore()
	store.add(cp)
	reporter := &rejectedResumeReporter{}
	loop := newWorkerLoopForResume(reporter, approvingGates(), store)
	notifications := 0
	loop.SetTerminalRejectionObserver(func(taskID, reason string) error {
		if taskID != cp.TaskID || reason != "result_required" {
			t.Fatalf("unexpected operator escalation: %s, %s", taskID, reason)
		}
		notifications++
		return nil
	})
	if err := loop.resumePendingCheckpoints(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(reporter.completeCalls) != 1 || len(reporter.escalateCalls) != 0 || len(reporter.failCalls) != 0 || store.count() != 1 || notifications != 1 {
		t.Fatalf("refusal must preserve checkpoint and raise one operator escalation: complete=%d fail=%d escalate=%d checkpoints=%d notifications=%d",
			len(reporter.completeCalls), len(reporter.failCalls), len(reporter.escalateCalls), store.count(), notifications)
	}
}
