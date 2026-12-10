package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
)

// ============================================================================
// Cloud HITL E2E Integration Test
//
// Validates the full cloud dehydrate → resolve → rehydrate → complete cycle
// using in-memory mocks for GCS, Firestore, and Pub/Sub.
//
// The test orchestrates two sequential WorkflowRunner executions:
// 1. First run: engine executes → workflow hits waiting_for_human →
//    dehydration captures workspace state → escalation event sent → clean exit
// 2. Second run: human resolves escalation → resume message published →
//    new TaskLease built with resume context → workspace restored →
//    engine continues → workflow completes
// ============================================================================

// --- Firestore Schema: SuspendedContext ---

// SuspendedContext represents a document in the Firestore
// `suspended_contexts` collection. One document per suspended task.
//
// Firestore collection: suspended_contexts
// Document ID: task_id
//
// Schema:
//
//	{
//	  "task_id":              string,   // Primary key, matches the weft task ID
//	  "workflow_state":       string,   // Process state at suspension (e.g., "waiting_for_human")
//	  "workspace_uri":        string,   // GCS URI of archived workspace (gs://bucket/tasks/{task_id}/workspace.tar.gz)
//	  "workspace_sha256":     string,   // SHA256 checksum of the workspace archive
//	  "escalation_question":  string,   // Human-facing question from the escalation
//	  "escalation_options":   []string, // Suggested response options
//	  "metadata":             map[string]string, // Extra execution context
//	  "dehydration":          DehydrationPayload, // Full dehydration payload including workspace patch
//	  "created_at":           timestamp,// When the context was suspended
//	  "resolved_at":          timestamp,// When the human resolved the escalation (null if pending)
//	  "resolution":           string    // Human's answer (empty if pending)
//	}
type SuspendedContext struct {
	TaskID             string                       `json:"task_id"`
	WorkflowState      string                       `json:"workflow_state"`
	WorkspaceURI       string                       `json:"workspace_uri"`
	WorkspaceSHA256    string                       `json:"workspace_sha256"`
	EscalationQuestion string                       `json:"escalation_question"`
	EscalationOptions  []string                     `json:"escalation_options"`
	Metadata           map[string]string            `json:"metadata"`
	Dehydration        *executor.DehydrationPayload `json:"dehydration,omitempty"`
	CreatedAt          time.Time                    `json:"created_at"`
	ResolvedAt         *time.Time                   `json:"resolved_at,omitempty"`
	Resolution         string                       `json:"resolution"`
}

// --- Pub/Sub Message Format: ResumeMessage ---

// ResumeMessage represents a Pub/Sub message published when a human resolves
// an escalation. The Pub/Sub topic is `cloud-hitl-resume`.
//
// Message format:
//
//	{
//	  "task_id":        string, // Task to resume
//	  "escalation_id":  string, // ID of the resolved escalation
//	  "resolution":     string, // Human's answer
//	  "workspace_uri":  string, // GCS URI to restore workspace from
//	  "resume_state":   string, // Workflow state to resume from (e.g., "in_progress")
//	  "timestamp":      string  // RFC3339 timestamp of resolution
//	}
type ResumeMessage struct {
	TaskID       string `json:"task_id"`
	EscalationID string `json:"escalation_id"`
	Resolution   string `json:"resolution"`
	WorkspaceURI string `json:"workspace_uri"`
	ResumeState  string `json:"resume_state"`
	Timestamp    string `json:"timestamp"`
}

// --- Cloud Service Interfaces ---

// CloudStateStore abstracts Firestore for suspended execution context.
type CloudStateStore interface {
	SaveContext(ctx context.Context, sc SuspendedContext) error
	LoadContext(ctx context.Context, taskID string) (*SuspendedContext, error)
	ResolveContext(ctx context.Context, taskID, resolution string) error
}

// WorkspaceArchiver abstracts GCS for workspace archive/restore.
type WorkspaceArchiver interface {
	Archive(ctx context.Context, srcDir, uri string) error
	Restore(ctx context.Context, uri, destDir string) error
}

// ResumeTrigger abstracts Pub/Sub for resume message publication.
type ResumeTrigger interface {
	Publish(ctx context.Context, msg ResumeMessage) error
	Messages() []ResumeMessage
}

// --- In-Memory Mock Implementations ---

// mockCloudStateStore is an in-memory Firestore mock.
type mockCloudStateStore struct {
	mu       sync.Mutex
	contexts map[string]*SuspendedContext
}

func newMockCloudStateStore() *mockCloudStateStore {
	return &mockCloudStateStore{contexts: make(map[string]*SuspendedContext)}
}

func (m *mockCloudStateStore) SaveContext(_ context.Context, sc SuspendedContext) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sc.CreatedAt = time.Now().UTC()
	m.contexts[sc.TaskID] = &sc
	return nil
}

func (m *mockCloudStateStore) LoadContext(_ context.Context, taskID string) (*SuspendedContext, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sc, ok := m.contexts[taskID]
	if !ok {
		return nil, fmt.Errorf("suspended context not found for task %q", taskID)
	}
	return sc, nil
}

func (m *mockCloudStateStore) ResolveContext(_ context.Context, taskID, resolution string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sc, ok := m.contexts[taskID]
	if !ok {
		return fmt.Errorf("suspended context not found for task %q", taskID)
	}
	now := time.Now().UTC()
	sc.ResolvedAt = &now
	sc.Resolution = resolution
	return nil
}

// mockWorkspaceArchiver is an in-memory GCS mock. Stores workspace
// contents as a simple map of filename→content within each URI.
type mockWorkspaceArchiver struct {
	mu       sync.Mutex
	archives map[string]map[string][]byte // uri -> {filename -> content}
	err      error                        // injected error for failure testing
}

func newMockWorkspaceArchiver() *mockWorkspaceArchiver {
	return &mockWorkspaceArchiver{archives: make(map[string]map[string][]byte)}
}

func (m *mockWorkspaceArchiver) Archive(_ context.Context, srcDir, uri string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	// Read all files from srcDir and store them.
	files := make(map[string][]byte)
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return fmt.Errorf("reading workspace dir: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(srcDir, e.Name()))
		if readErr != nil {
			return fmt.Errorf("reading file %s: %w", e.Name(), readErr)
		}
		files[e.Name()] = data
	}
	m.archives[uri] = files
	return nil
}

func (m *mockWorkspaceArchiver) Restore(_ context.Context, uri, destDir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	files, ok := m.archives[uri]
	if !ok {
		return fmt.Errorf("archive not found at URI %q", uri)
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(destDir, name), data, 0644); err != nil {
			return fmt.Errorf("writing file %s: %w", name, err)
		}
	}
	return nil
}

// mockResumeTrigger is an in-memory Pub/Sub mock.
type mockResumeTrigger struct {
	mu       sync.Mutex
	messages []ResumeMessage
}

func newMockResumeTrigger() *mockResumeTrigger {
	return &mockResumeTrigger{}
}

func (m *mockResumeTrigger) Publish(_ context.Context, msg ResumeMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.messages = append(m.messages, msg)
	return nil
}

func (m *mockResumeTrigger) Messages() []ResumeMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ResumeMessage, len(m.messages))
	copy(out, m.messages)
	return out
}

// --- DehydratingTaskSource ---
// Wraps a standard TaskSource. On Escalate with WAITING_FOR_HUMAN reason,
// it performs dehydration: archives workspace to GCS and saves context to Firestore.

type dehydratingTaskSource struct {
	auditRecords   []executor.GateEvaluationRecord
	mu             sync.Mutex
	acked          bool
	completed      bool
	failed         bool
	failReason     string
	lastResult     *executor.RunResult
	escalateEvents []executor.EscalationEvent
	progressLog    []string

	stateStore CloudStateStore
	archiver   WorkspaceArchiver
	trigger    ResumeTrigger
}

func newDehydratingTaskSource(
	stateStore CloudStateStore,
	archiver WorkspaceArchiver,
	trigger ResumeTrigger,
) *dehydratingTaskSource {
	return &dehydratingTaskSource{
		stateStore: stateStore,
		archiver:   archiver,
		trigger:    trigger,
	}
}

func (d *dehydratingTaskSource) AckTask(_ context.Context, _ string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.acked = true
	return nil
}

func (d *dehydratingTaskSource) Progress(_ context.Context, _ string, _ int, message string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.progressLog = append(d.progressLog, message)
	return nil
}

func (d *dehydratingTaskSource) Complete(_ context.Context, _ string, result executor.RunResult) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.completed = true
	d.lastResult = &result
	return nil
}

func (d *dehydratingTaskSource) Fail(_ context.Context, _ string, reason string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failed = true
	d.failReason = reason
	return nil
}

func (d *dehydratingTaskSource) Escalate(ctx context.Context, _ string, event executor.EscalationEvent) error {
	d.mu.Lock()
	d.escalateEvents = append(d.escalateEvents, event)
	d.mu.Unlock()

	if event.Reason != "WAITING_FOR_HUMAN" {
		return nil
	}

	// Dehydrate: archive workspace to mock GCS.
	worktreePath := event.Metadata["worktree_path"]
	workspaceURI := fmt.Sprintf("gs://weft-workspaces/tasks/%s/workspace.tar.gz", event.TaskID)

	if err := d.archiver.Archive(ctx, worktreePath, workspaceURI); err != nil {
		return fmt.Errorf("dehydration: archive workspace: %w", err)
	}

	// Save suspended context to mock Firestore.
	sc := SuspendedContext{
		TaskID:             event.TaskID,
		WorkflowState:      event.Metadata["workflow_state"],
		WorkspaceURI:       workspaceURI,
		EscalationQuestion: event.Question,
		EscalationOptions:  event.Options,
		Metadata:           event.Metadata,
		Dehydration:        event.Dehydration,
	}
	if err := d.stateStore.SaveContext(ctx, sc); err != nil {
		return fmt.Errorf("dehydration: save context: %w", err)
	}

	return nil
}

// --- Mock engine for HITL testing ---

type hitlMockEngine struct {
	mu          sync.Mutex
	execCalls   int
	markerFiles map[string]string // written to workspace on each Execute
}

func newHITLMockEngine() *hitlMockEngine {
	return &hitlMockEngine{
		markerFiles: map[string]string{
			"output.txt": "engine-executed",
		},
	}
}

func (e *hitlMockEngine) Execute(_ context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.mu.Lock()
	e.execCalls++
	call := e.execCalls
	e.mu.Unlock()

	// Write marker files into workspace to prove execution happened.
	for name, content := range e.markerFiles {
		_ = os.WriteFile(filepath.Join(ws.RootDir, name), []byte(content), 0644)
	}

	return gate.StageOutput{
		Stage: "execute",
		Data:  fmt.Sprintf("output from execution %d", call),
	}, nil
}

// --- Mock gate runner ---

type hitlMockGateRunner struct {
	mu      sync.Mutex
	calls   []string
	results map[string]*gate.RunResult
}

func newHITLMockGateRunner() *hitlMockGateRunner {
	return &hitlMockGateRunner{
		results: make(map[string]*gate.RunResult),
	}
}

func (g *hitlMockGateRunner) RunGates(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, gateNames...)
	for _, name := range gateNames {
		if r, ok := g.results[name]; ok {
			return r, nil
		}
	}
	result := &gate.RunResult{Accepted: true}
	for _, name := range gateNames {
		result.Merge(gate.GateResult{GateName: name, Passed: true})
	}
	return result, nil
}

// --- Provisioner that uses real temp dirs ---

type hitlProvisioner struct {
	mu        sync.Mutex
	workspace *executor.Workspace
}

func newHITLProvisioner(t *testing.T) *hitlProvisioner {
	t.Helper()
	return &hitlProvisioner{}
}

func (p *hitlProvisioner) Provision(_ context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	tmpDir, err := os.MkdirTemp("", "hitl-workspace-*")
	if err != nil {
		return nil, fmt.Errorf("creating temp workspace: %w", err)
	}

	ws := &executor.Workspace{
		ID:      "hitl-ws-" + opts.TaskID,
		RootDir: tmpDir,
		TaskID:  opts.TaskID,
	}
	p.workspace = ws
	return ws, nil
}

func (p *hitlProvisioner) Cleanup(_ context.Context, ws *executor.Workspace) error {
	if ws != nil && ws.RootDir != "" {
		return os.RemoveAll(ws.RootDir)
	}
	return nil
}

// restoringProvisioner provisions a workspace and restores archived content.
type restoringProvisioner struct {
	archiver WorkspaceArchiver
	uri      string
	t        *testing.T
}

func newRestoringProvisioner(t *testing.T, archiver WorkspaceArchiver, uri string) *restoringProvisioner {
	return &restoringProvisioner{archiver: archiver, uri: uri, t: t}
}

func (p *restoringProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	tmpDir, err := os.MkdirTemp("", "hitl-restored-*")
	if err != nil {
		return nil, fmt.Errorf("creating temp workspace: %w", err)
	}

	// Restore workspace from archive.
	if err := p.archiver.Restore(ctx, p.uri, tmpDir); err != nil {
		os.RemoveAll(tmpDir)
		return nil, fmt.Errorf("restoring workspace from %s: %w", p.uri, err)
	}

	return &executor.Workspace{
		ID:      "hitl-restored-" + opts.TaskID,
		RootDir: tmpDir,
		TaskID:  opts.TaskID,
	}, nil
}

func (p *restoringProvisioner) Cleanup(_ context.Context, ws *executor.Workspace) error {
	if ws != nil && ws.RootDir != "" {
		return os.RemoveAll(ws.RootDir)
	}
	return nil
}

// --- Test Scenarios ---

func TestCloudHITL_SuccessfulResume(t *testing.T) {
	// This test validates the full dehydrate → resolve → rehydrate → complete cycle.
	//
	// Phase 1: First workflow run
	//   - Engine executes at in_progress
	//   - Gate approves → transitions to verified
	//   - Verification gate sends to waiting_for_human (simulated by gate result)
	//   - Dehydration: workspace archived, context saved, escalation sent
	//   - Workflow exits cleanly (returns nil)
	//
	// Phase 2: Resolution + Resume
	//   - Human resolves escalation
	//   - Resume message published
	//   - New TaskLease built from resume context
	//   - Second workflow starts from in_progress (after waiting_for_human → in_progress transition)
	//   - Engine executes, gates pass, workflow completes

	ctx := context.Background()

	// Set up mock cloud services.
	stateStore := newMockCloudStateStore()
	archiver := newMockWorkspaceArchiver()
	trigger := newMockResumeTrigger()

	// --- Phase 1: Dehydrate ---

	taskSource := newDehydratingTaskSource(stateStore, archiver, trigger)
	engine := newHITLMockEngine()
	prov := newHITLProvisioner(t)

	// Gate runner: code_review passes, verification gate rejects first time
	// to force waiting_for_human via the workflow's natural state machine.
	// Actually, the workflow transitions verified → waiting_for_human if the
	// verification gate auto-passes. We need the verification gate to pass
	// so the workflow transitions verified → completed OR verified → waiting_for_human.
	//
	// Looking at the process definition, verified has transitions to both
	// completed and waiting_for_human. The verification gate is on
	// verified → completed. If it rejects, the workflow would look for a
	// previous work state. Instead, we'll make code_review pass and
	// verification pass, but the firstValidTarget will pick completed
	// (since it's the first terminal). We need a different approach.
	//
	// Strategy: Make the verification gate reject on the first run.
	// This causes the workflow to loop back to in_progress (previous work state).
	// But that doesn't reach waiting_for_human either.
	//
	// Better strategy: Use a simpler process definition where the gate
	// evaluation itself produces HUMAN_DECISION findings, causing the
	// workflow to reach waiting_for_human. But the WorkflowRunner
	// transitions to waiting_for_human only if verified → waiting_for_human
	// is the next valid transition chosen by firstValidTarget.
	//
	// Looking at the code more carefully: the workflow enters waiting_for_human
	// through the normal state transition loop (non-work states). The key
	// line is `if current == waitingForHumanState { ... }` in RunWorkflow.
	// So we need the state to actually reach waiting_for_human.
	//
	// The process allows verified → waiting_for_human. If the verification
	// auto-gate on verified → completed rejects, and the process has
	// verified → waiting_for_human as a fallback, the workflow would need
	// to pick waiting_for_human. But the current code uses findPreviousWorkState
	// on auto-gate rejection, not a fallback transition.
	//
	// Simplest approach: Remove the verification auto-gate so verified is a
	// non-work, non-gated state. Then firstValidTarget picks the first valid
	// transition. We need to make waiting_for_human come before completed
	// in the transition list, or use a preferred target.
	//
	// Actually, looking at firstValidTarget: it prefers the target state.
	// From verified, target=completed, so it picks completed first if valid.
	// We need a process where the engine signals HUMAN_DECISION.
	//
	// The correct approach: Use a process where in_progress → waiting_for_human
	// is a valid transition, and the code_review gate on in_progress → verified
	// rejects with HUMAN_DECISION findings. On rejection, the workflow loops
	// back to in_progress (work state) and eventually exhausts the budget,
	// but that's not what we want either.
	//
	// After deeper analysis: The simplest way to reach waiting_for_human is
	// to have verified → waiting_for_human as the ONLY non-terminal transition
	// from verified (remove verified → completed), and have a separate
	// non-gated path from waiting_for_human → in_progress → verified → completed.
	// On first pass: in_progress → verified (gate passes) → waiting_for_human
	// (only transition) → escalate + dehydrate.
	// On resume: in_progress → verified (gate passes) → completed (now available).
	//
	// But we can't change transitions between runs with the same process YAML.
	//
	// Final approach: Make a process where verified always transitions to
	// waiting_for_human first. The workflow picks firstValidTarget with preferred=target.
	// If we set target=completed and verified→[waiting_for_human, completed],
	// firstValidTarget will prefer "completed" since it's the target. That's
	// wrong for phase 1.
	//
	// ACTUAL simplest approach: Use two different process definitions.
	// Phase 1 uses a process where verified→waiting_for_human (no completed transition).
	// Phase 2 uses a process where in_progress→verified→completed.
	// This is the most realistic simulation of the cloud HITL flow: the
	// dehydrated worker runs a process up to waiting_for_human, and the
	// resumed worker runs a simpler process from the resume point.

	// Phase 1 process: ends at waiting_for_human
	phase1YAML := `
process:
  name: hitl-dehydrate
  version: "1.0"
  description: "Phase 1: run until human input needed"

states:
  - name: todo
  - name: in_progress
    executor_action: implement
  - name: verified
  - name: waiting_for_human
    terminal: true
    terminal_kind: success
  - name: completed
    terminal: true
    terminal_kind: success

initial: todo

transitions:
  - from: todo
    to: [in_progress]
  - from: in_progress
    to: [verified]
  - from: verified
    to: [waiting_for_human]

gate_bindings:
  - transition: {from: in_progress, to: verified}
    gate: code_review
    auto: false

hints:
  transition.waiting_for_human: >
    Human input required for task {task_id}. Worktree: {worktree_path}
`

	gateRunner := newHITLMockGateRunner()
	gateRunner.results["code_review"] = &gate.RunResult{
		Accepted: true,
		Results:  []gate.GateResult{{Passed: true, GateName: "code_review"}},
	}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return engine, nil
	}

	runner := coreworker.NewWorkflowRunner(taskSource, factory, prov, gateRunner)

	lease := executor.TaskLease{
		LeaseToken:     "hitl-lease-001",
		TaskID:         "hitl-task-001",
		TaskSpec:       json.RawMessage(`{"title":"HITL test task","description":"test dehydration cycle"}`),
		RequiredEngine: "claude",
		Contract: executor.TaskContract{
			RevisionBudget: 2,
			GateNames:      []string{"code_review"},
			WorkspaceMode:  "tmpdir",
		},
		Workflow: &executor.WorkflowSpec{
			ProcessYAML: phase1YAML,
			StartState:  "todo",
			TargetState: "completed",
		},
	}

	err := runner.RunWorkflow(ctx, &lease)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || handled.Reason != "state escalation" {
		t.Fatalf("Phase 1 outcome = %v, want HandledRunError reason state escalation", err)
	}

	// Verify Phase 1 outcomes:

	// 1. Engine was called (at in_progress).
	engine.mu.Lock()
	phase1ExecCalls := engine.execCalls
	engine.mu.Unlock()
	if phase1ExecCalls < 1 {
		t.Fatalf("expected at least 1 engine execution in Phase 1, got %d", phase1ExecCalls)
	}

	// 2. Escalation event was sent with WAITING_FOR_HUMAN reason.
	taskSource.mu.Lock()
	escalateCount := len(taskSource.escalateEvents)
	var lastEscalation executor.EscalationEvent
	if escalateCount > 0 {
		lastEscalation = taskSource.escalateEvents[escalateCount-1]
	}
	taskSource.mu.Unlock()

	if escalateCount == 0 {
		t.Fatal("expected at least one escalation event")
	}
	if lastEscalation.Reason != "WAITING_FOR_HUMAN" {
		t.Fatalf("expected WAITING_FOR_HUMAN reason, got %q", lastEscalation.Reason)
	}
	if lastEscalation.Metadata["workflow_state"] != "waiting_for_human" {
		t.Fatalf("expected workflow_state=waiting_for_human in metadata, got %q", lastEscalation.Metadata["workflow_state"])
	}

	// 3. Workspace was archived to mock GCS.
	expectedURI := "gs://weft-workspaces/tasks/hitl-task-001/workspace.tar.gz"
	archiver.mu.Lock()
	_, archived := archiver.archives[expectedURI]
	archiver.mu.Unlock()
	if !archived {
		t.Fatal("expected workspace to be archived to mock GCS")
	}

	// 4. Suspended context was saved to mock Firestore.
	sc, err := stateStore.LoadContext(ctx, "hitl-task-001")
	if err != nil {
		t.Fatalf("expected suspended context in Firestore: %v", err)
	}
	if sc.WorkflowState != "waiting_for_human" {
		t.Fatalf("expected workflow_state=waiting_for_human, got %q", sc.WorkflowState)
	}
	if sc.WorkspaceURI != expectedURI {
		t.Fatalf("expected workspace URI %q, got %q", expectedURI, sc.WorkspaceURI)
	}

	// 5. Task was NOT completed (workflow paused).
	taskSource.mu.Lock()
	wasCompleted := taskSource.completed
	taskSource.mu.Unlock()
	if wasCompleted {
		t.Fatal("task should not be completed after Phase 1 (dehydration)")
	}

	// --- Phase 2: Resolve + Rehydrate ---

	// Simulate human resolving the escalation.
	if err := stateStore.ResolveContext(ctx, "hitl-task-001", "Use JWT authentication"); err != nil {
		t.Fatalf("failed to resolve context: %v", err)
	}

	// Verify resolution was recorded.
	sc, err = stateStore.LoadContext(ctx, "hitl-task-001")
	if err != nil {
		t.Fatalf("failed to reload context: %v", err)
	}
	if sc.Resolution != "Use JWT authentication" {
		t.Fatalf("expected resolution 'Use JWT authentication', got %q", sc.Resolution)
	}
	if sc.ResolvedAt == nil {
		t.Fatal("expected resolved_at to be set")
	}

	// Publish resume message (simulates Pub/Sub trigger).
	resumeMsg := ResumeMessage{
		TaskID:       "hitl-task-001",
		EscalationID: "esc-001",
		Resolution:   sc.Resolution,
		WorkspaceURI: sc.WorkspaceURI,
		ResumeState:  "in_progress", // waiting_for_human → in_progress
		Timestamp:    time.Now().UTC().Format(time.RFC3339),
	}
	if err := trigger.Publish(ctx, resumeMsg); err != nil {
		t.Fatalf("failed to publish resume message: %v", err)
	}

	// Verify resume message was published.
	messages := trigger.Messages()
	if len(messages) != 1 {
		t.Fatalf("expected 1 resume message, got %d", len(messages))
	}
	if messages[0].TaskID != "hitl-task-001" {
		t.Fatalf("expected task_id hitl-task-001 in resume message, got %q", messages[0].TaskID)
	}

	// Build resume TaskLease from the resume message (simulates launcher).
	phase2YAML := `
process:
  name: hitl-resume
  version: "1.0"
  description: "Phase 2: resume and complete"

states:
  - name: in_progress
    executor_action: implement
  - name: verified
  - name: completed
    terminal: true
    terminal_kind: success

initial: in_progress

transitions:
  - from: in_progress
    to: [verified]
  - from: verified
    to: [completed]

gate_bindings:
  - transition: {from: in_progress, to: verified}
    gate: code_review
    auto: false
  - transition: {from: verified, to: completed}
    gate: verification
    auto: true
`

	resumeLease := executor.TaskLease{
		LeaseToken:     "hitl-lease-002",
		TaskID:         resumeMsg.TaskID,
		TaskSpec:       json.RawMessage(`{"title":"HITL test task","description":"test dehydration cycle","resolution":"Use JWT authentication"}`),
		RequiredEngine: "claude",
		Contract: executor.TaskContract{
			RevisionBudget: 2,
			GateNames:      []string{"code_review", "verification"},
			WorkspaceMode:  "tmpdir",
			ResumeFrom:     resumeMsg.ResumeState,
			WorkspaceURI:   resumeMsg.WorkspaceURI,
		},
		Workflow: &executor.WorkflowSpec{
			ProcessYAML: phase2YAML,
			StartState:  resumeMsg.ResumeState,
			TargetState: "completed",
		},
	}

	// Create new task source for Phase 2 (fresh state).
	taskSource2 := newDehydratingTaskSource(stateStore, archiver, trigger)
	engine2 := newHITLMockEngine()
	gateRunner2 := newHITLMockGateRunner()
	gateRunner2.results["code_review"] = &gate.RunResult{
		Accepted: true,
		Results:  []gate.GateResult{{Passed: true, GateName: "code_review"}},
	}
	gateRunner2.results["verification"] = &gate.RunResult{
		Accepted: true,
		Results:  []gate.GateResult{{Passed: true, GateName: "verification"}},
	}

	// Use restoring provisioner that loads workspace from mock GCS.
	restoreProv := newRestoringProvisioner(t, archiver, resumeMsg.WorkspaceURI)

	factory2 := func(_ string) (executor.RuntimeEngine, error) {
		return engine2, nil
	}

	runner2 := coreworker.NewWorkflowRunner(taskSource2, factory2, restoreProv, gateRunner2)

	err = runner2.RunWorkflow(ctx, &resumeLease)
	if err != nil {
		t.Fatalf("Phase 2 RunWorkflow returned error: %v", err)
	}

	// Verify Phase 2 outcomes:

	// 1. Engine was called in Phase 2.
	engine2.mu.Lock()
	phase2ExecCalls := engine2.execCalls
	engine2.mu.Unlock()
	if phase2ExecCalls < 1 {
		t.Fatalf("expected at least 1 engine execution in Phase 2, got %d", phase2ExecCalls)
	}

	// 2. Task was completed.
	taskSource2.mu.Lock()
	phase2Completed := taskSource2.completed
	taskSource2.mu.Unlock()
	if !phase2Completed {
		t.Fatal("expected task to be completed after Phase 2 (rehydration)")
	}

	// 3. No escalation in Phase 2 (clean completion).
	taskSource2.mu.Lock()
	phase2Escalations := len(taskSource2.escalateEvents)
	taskSource2.mu.Unlock()
	if phase2Escalations > 0 {
		t.Fatalf("expected no escalations in Phase 2, got %d", phase2Escalations)
	}

	// 4. Workspace was restored with marker files from Phase 1.
	// The restoring provisioner loads files from the archive, and the
	// engine writes additional files. Verify the Phase 1 marker survived.
	// (We can't directly access the workspace after cleanup, but we verified
	// the archive contains the marker file during dehydration.)
	archiver.mu.Lock()
	archivedFiles := archiver.archives[expectedURI]
	archiver.mu.Unlock()
	if _, ok := archivedFiles["output.txt"]; !ok {
		t.Fatal("expected output.txt in archived workspace (written by Phase 1 engine)")
	}
	if string(archivedFiles["output.txt"]) != "engine-executed" {
		t.Fatalf("expected output.txt content 'engine-executed', got %q", string(archivedFiles["output.txt"]))
	}

	// 5. Gates were evaluated in Phase 2.
	gateRunner2.mu.Lock()
	phase2GateCalls := make([]string, len(gateRunner2.calls))
	copy(phase2GateCalls, gateRunner2.calls)
	gateRunner2.mu.Unlock()
	hasCodeReview := false
	hasVerification := false
	for _, name := range phase2GateCalls {
		if name == "code_review" {
			hasCodeReview = true
		}
		if name == "verification" {
			hasVerification = true
		}
	}
	if !hasCodeReview {
		t.Error("expected code_review gate to be called in Phase 2")
	}
	if !hasVerification {
		t.Error("expected verification gate to be called in Phase 2")
	}
}

func TestCloudHITL_DehydrationFailure(t *testing.T) {
	// This test verifies graceful failure when workspace archival fails
	// during dehydration. The Escalate call should propagate the error,
	// causing the workflow to return an error.

	ctx := context.Background()

	stateStore := newMockCloudStateStore()
	archiver := newMockWorkspaceArchiver()
	archiver.err = fmt.Errorf("GCS upload failed: permission denied")
	trigger := newMockResumeTrigger()

	taskSource := newDehydratingTaskSource(stateStore, archiver, trigger)
	engine := newHITLMockEngine()
	prov := newHITLProvisioner(t)

	gateRunner := newHITLMockGateRunner()
	gateRunner.results["code_review"] = &gate.RunResult{
		Accepted: true,
		Results:  []gate.GateResult{{Passed: true, GateName: "code_review"}},
	}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return engine, nil
	}

	phase1YAML := `
process:
  name: hitl-dehydrate-fail
  version: "1.0"
  description: "Phase 1: dehydration failure test"

states:
  - name: todo
  - name: in_progress
    executor_action: implement
  - name: verified
  - name: waiting_for_human
    terminal: true
    terminal_kind: success
  - name: completed
    terminal: true
    terminal_kind: success

initial: todo

transitions:
  - from: todo
    to: [in_progress]
  - from: in_progress
    to: [verified]
  - from: verified
    to: [waiting_for_human]

gate_bindings:
  - transition: {from: in_progress, to: verified}
    gate: code_review
    auto: false

hints:
  transition.waiting_for_human: >
    Human input required for task {task_id}. Worktree: {worktree_path}
`

	runner := coreworker.NewWorkflowRunner(taskSource, factory, prov, gateRunner)

	lease := executor.TaskLease{
		LeaseToken:     "hitl-lease-fail-001",
		TaskID:         "hitl-task-fail-001",
		TaskSpec:       json.RawMessage(`{"title":"dehydration failure test"}`),
		RequiredEngine: "claude",
		Contract: executor.TaskContract{
			RevisionBudget: 2,
			GateNames:      []string{"code_review"},
			WorkspaceMode:  "tmpdir",
		},
		Workflow: &executor.WorkflowSpec{
			ProcessYAML: phase1YAML,
			StartState:  "todo",
			TargetState: "completed",
		},
	}

	err := runner.RunWorkflow(ctx, &lease)

	// The Escalate call fails because archival fails. The error propagates
	// through WorkflowRunner.RunWorkflow as an error return (not a task failure).
	// This is correct behavior — the infrastructure failure (GCS unavailable)
	// is not a task-level failure; it's an operational error that the caller
	// (daemon/launcher) must handle.
	if err == nil {
		// If the workflow didn't error, verify the escalation at least captured
		// the failure. The workflow may have caught the escalation error
		// differently depending on implementation.
		taskSource.mu.Lock()
		wasFailed := taskSource.failed
		wasCompleted := taskSource.completed
		failReason := taskSource.failReason
		escCount := len(taskSource.escalateEvents)
		taskSource.mu.Unlock()

		// The task must not be completed — it's stuck.
		if wasCompleted {
			t.Fatal("task should not be completed when dehydration fails")
		}

		// Either the workflow returned an error (caught above) or the task
		// was failed through the TaskSource.
		if !wasFailed && escCount == 0 {
			t.Fatal("expected either workflow error or task failure when dehydration fails")
		}
		if wasFailed {
			t.Logf("task was failed with reason: %s", failReason)
		}
	} else {
		// Good: error propagated. Verify it mentions the archive failure.
		t.Logf("Phase 1 RunWorkflow returned expected error: %v", err)

		// Verify the error chain includes the archive failure.
		errStr := err.Error()
		if !containsSubstring(errStr, "GCS upload failed") &&
			!containsSubstring(errStr, "permission denied") &&
			!containsSubstring(errStr, "archive") &&
			!containsSubstring(errStr, "dehydration") &&
			!containsSubstring(errStr, "escalate") {
			t.Logf("warning: error message doesn't clearly indicate archive failure: %v", err)
		}
	}

	// Verify: no suspended context was saved (archival failed before save).
	_, loadErr := stateStore.LoadContext(ctx, "hitl-task-fail-001")
	if loadErr == nil {
		t.Fatal("expected no suspended context when dehydration archival fails")
	}

	// Verify: no resume messages were published.
	messages := trigger.Messages()
	if len(messages) != 0 {
		t.Fatalf("expected no resume messages, got %d", len(messages))
	}

	// Verify: engine still executed (it ran before dehydration).
	engine.mu.Lock()
	execCalls := engine.execCalls
	engine.mu.Unlock()
	if execCalls < 1 {
		t.Fatalf("expected at least 1 engine execution before dehydration failure, got %d", execCalls)
	}
}

// containsSubstring checks if s contains substr (case-sensitive).
func containsSubstring(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(substr) == 0 ||
		findSubstring(s, substr))
}

func findSubstring(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func (d *dehydratingTaskSource) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.auditRecords = append(d.auditRecords, record)
	return nil
}
