package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/taskevents"
)

// enqueueTestUploader records Upload calls and returns a fixed result.
type enqueueTestUploader struct {
	called      bool
	taskID      string
	projectRoot string
	result      *daemonproto.WorkspaceUploadResult
	err         error
}

func (m *enqueueTestUploader) Upload(ctx context.Context, taskID, projectRoot string) (*daemonproto.WorkspaceUploadResult, error) {
	m.called = true
	m.taskID = taskID
	m.projectRoot = projectRoot
	return m.result, m.err
}

// retryTestUploader returns errors for the first N calls, then succeeds.
type retryTestUploader struct {
	calls     atomic.Int32
	failCount int
	failErr   error
	result    *daemonproto.WorkspaceUploadResult
}

func (m *retryTestUploader) Upload(ctx context.Context, taskID, projectRoot string) (*daemonproto.WorkspaceUploadResult, error) {
	n := int(m.calls.Add(1))
	if n <= m.failCount {
		return nil, m.failErr
	}
	return m.result, nil
}

// enqueueTestEnqueuer records SubmitTask calls for enqueue tests.
type enqueueTestEnqueuer struct {
	guardedExternalFixture
	lastReq mcp.EnqueueRequest
	err     error
}

func (m *enqueueTestEnqueuer) SubmitTask(ctx context.Context, req mcp.EnqueueRequest) error {
	m.lastReq = req
	return m.err
}

// enqueueTestLocalQueue records local queue submissions without binding host
// package tests to a plugin-owned SQLite queue table.
type enqueueTestLocalQueue struct {
	guardedExternalFixture
	specs []mcp.LocalQueueSpec
	err   error
}

func (m *enqueueTestLocalQueue) Enqueue(_ context.Context, spec mcp.LocalQueueSpec) error {
	if m.err != nil {
		return m.err
	}
	spec.TaskSpec = append([]byte(nil), spec.TaskSpec...)
	m.specs = append(m.specs, spec)
	return nil
}

func (m *enqueueTestLocalQueue) Count() int {
	return len(m.specs)
}

type enqueueTestSubscriber struct {
	subscribed []string
}

func (m *enqueueTestSubscriber) Subscribe(taskID string) {
	m.subscribed = append(m.subscribed, taskID)
}

func (m *enqueueTestSubscriber) Events() <-chan taskevents.Event {
	return nil
}

type enqueueTestModelValidator struct {
	models []string
	err    error
}

func (m *enqueueTestModelValidator) ListAvailableModels(_ context.Context) ([]string, error) {
	return m.models, m.err
}

func (m *enqueueTestModelValidator) ListModels(_ context.Context) ([]mcp.AvailableModel, error) {
	if m.err != nil {
		return nil, m.err
	}
	models := make([]mcp.AvailableModel, 0, len(m.models))
	for _, model := range m.models {
		models = append(models, mcp.AvailableModel{Name: model})
	}
	return models, nil
}

// enqueueTestTaskCreator is a mock TaskCreator that returns sequential IDs.
type enqueueTestTaskCreator struct {
	lastProjectID string
	lastTitle     string
	counter       atomic.Int64
	err           error
}

func (m *enqueueTestTaskCreator) CreateTask(_ context.Context, projectID, title, description, priority string) (string, error) {
	m.lastProjectID = projectID
	m.lastTitle = title
	if m.err != nil {
		return "", m.err
	}
	id := m.counter.Add(1)
	return fmt.Sprintf("%d", 1234567890+id), nil
}

func newTestTaskCreator() *enqueueTestTaskCreator {
	return &enqueueTestTaskCreator{}
}

func newAdhocDaemonTool(reg *executor.ExecutorRegistry, deps mcp.DaemonToolDeps) *mcp.DaemonTool {
	if deps.TaskCreator == nil {
		deps.TaskCreator = newTestTaskCreator()
	}
	for _, q := range []mcp.TaskEnqueuer{deps.Enqueuer, deps.LocalEnqueuer} {
		if c, ok := q.(interface{ configureSessions(mcp.WorkSessionBeginner) }); ok {
			c.configureSessions(deps.WorkSessionBeginner)
		}
	}
	return newReceiptDaemonTool(reg, deps)
}

func newQueueBackedDaemonTool(t *testing.T, reg *executor.ExecutorRegistry) (*mcp.DaemonTool, *enqueueTestLocalQueue) {
	return newQueueBackedDaemonToolWithDeps(t, reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir()})
}

func newQueueBackedDaemonToolWithDeps(t *testing.T, reg *executor.ExecutorRegistry, deps mcp.DaemonToolDeps) (*mcp.DaemonTool, *enqueueTestLocalQueue) {
	t.Helper()

	localQueue := &enqueueTestLocalQueue{}
	localQueue.configureSessions(deps.WorkSessionBeginner)
	if deps.LocalEnqueuer == nil {
		deps.LocalEnqueuer = mcp.NewLocalEnqueuer(reg, localQueue)
	}

	return newAdhocDaemonTool(reg, deps), localQueue
}

type enqueuePrereqLifecycle struct{}

func (enqueuePrereqLifecycle) Get(_ context.Context, taskID string) (*mcp.DispatchTask, error) {
	return &mcp.DispatchTask{ID: taskID}, nil
}

func (enqueuePrereqLifecycle) ProjectProcessNameForTask(_ context.Context, _ string) (string, error) {
	return "", nil
}

func (enqueuePrereqLifecycle) ReopenForRedispatch(_ context.Context, _, _, _ string) error {
	return nil
}

func (enqueuePrereqLifecycle) RestoreEscalated(_ context.Context, _, _ string) error {
	return nil
}

func (enqueuePrereqLifecycle) EscalatedState() string {
	return ""
}

type enqueuePrereqHydrator struct{}

func (enqueuePrereqHydrator) Hydrate(_ context.Context, contextMap map[string]any) (*executor.Quest, error) {
	taskID, _ := contextMap["task_id"].(string)
	return &executor.Quest{
		Task: executor.TaskIdentity{
			ID:    taskID,
			Title: "enqueue prereq task",
		},
	}, nil
}

// enqueueNilQuestHydrator returns (nil, nil): a hydrator that reports no error
// yet yields no quest. It models the hydrator contract violation the task_id
// enqueue path must reject rather than dereference.
type enqueueNilQuestHydrator struct{}

func (enqueueNilQuestHydrator) Hydrate(_ context.Context, _ map[string]any) (*executor.Quest, error) {
	return nil, nil
}

type recordingPrereqPolicy struct {
	calls    int
	mayBegin bool
}

func (p *recordingPrereqPolicy) check(_ context.Context, _ mcp.DispatchTask, _ bool) (mcp.PrerequisiteResult, error) {
	p.calls++
	return mcp.PrerequisiteResult{MayBegin: p.mayBegin, Reason: "blocked by test policy"}, nil
}

func TestEnqueuePrerequisitePolicyGatedOnTaskIDEntry(t *testing.T) {
	tests := []struct {
		name       string
		args       map[string]any
		mayBegin   bool
		wantError  bool
		wantPolicy int
		wantSubmit bool
	}{
		{
			name: "prompt with empty task id skips policy as new adhoc task",
			args: map[string]any{
				"action":     "enqueue",
				"prompt":     "do x",
				"project_id": "p",
				"executor":   "test",
			},
			mayBegin:   false,
			wantPolicy: 0,
			wantSubmit: true,
		},
		{
			name: "prompt with existing task id runs policy",
			args: map[string]any{
				"action":   "enqueue",
				"prompt":   "do x",
				"task_id":  "task-existing",
				"workflow": "simple-pipeline",
				"executor": "test",
			},
			mayBegin:   false,
			wantError:  true,
			wantPolicy: 1,
		},
		{
			name: "existing task id without prompt runs policy",
			args: map[string]any{
				"action":   "enqueue",
				"task_id":  "task-existing",
				"workflow": "simple-pipeline",
				"executor": "test",
			},
			mayBegin:   false,
			wantError:  true,
			wantPolicy: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
			eq := &enqueueTestEnqueuer{}
			policy := &recordingPrereqPolicy{mayBegin: tt.mayBegin}
			tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
				DispatchDeps: &mcp.DispatchDeps{
					Hydrator:  enqueuePrereqHydrator{},
					Lifecycle: enqueuePrereqLifecycle{},
				},
				PrerequisitePolicy: policy.check,
				Enqueuer:           eq,
				LocalEnqueuer:      eq,
			})

			result := callDaemonTool(t, tool, tt.args)

			if result.IsError != tt.wantError {
				t.Fatalf("IsError = %v, want %v; result: %s", result.IsError, tt.wantError, daemonResultText(t, result))
			}
			if policy.calls != tt.wantPolicy {
				t.Fatalf("policy calls = %d, want %d", policy.calls, tt.wantPolicy)
			}
			submitted := eq.lastReq.TaskID != ""
			if submitted != tt.wantSubmit {
				t.Fatalf("SubmitTask called = %v, want %v; last request: %+v", submitted, tt.wantSubmit, eq.lastReq)
			}
		})
	}
}

// TestEnqueueExistingTaskFailsClosedWhenPrerequisiteEnforcementMisconfigured
// pins the targeted fail-closed: when an existing-task dispatch's runtime
// EXPECTS prerequisite enforcement (a DispatchLifecycle or a policy is wired)
// but the pair is incomplete, the dispatch is refused rather than silently
// bypassing the primer/design gate. The "lifecycle wired, policy nil" case is
// exactly the cloud-mode wiring defect that motivated this hardening: a nil
// policy must NOT be treated as "enforcement bypassed". SubmitTask must never
// run, and a wired policy must not be consulted (there is no task to check).
func TestEnqueueExistingTaskFailsClosedWhenPrerequisiteEnforcementMisconfigured(t *testing.T) {
	tests := []struct {
		name         string
		dispatchDeps *mcp.DispatchDeps
		withPolicy   bool
	}{
		{
			// Cloud-mode fail-open shape: lifecycle wired, prerequisite policy nil.
			name: "lifecycle wired, policy nil",
			dispatchDeps: &mcp.DispatchDeps{
				Hydrator:  enqueuePrereqHydrator{},
				Lifecycle: enqueuePrereqLifecycle{},
			},
		},
		{
			// Reverse defect: a policy is configured but there is no lifecycle to
			// load the task it must check.
			name: "policy wired, lifecycle nil",
			dispatchDeps: &mcp.DispatchDeps{
				Hydrator:  enqueuePrereqHydrator{},
				Lifecycle: nil,
			},
			withPolicy: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
			eq := &enqueueTestEnqueuer{}
			policy := &recordingPrereqPolicy{mayBegin: true}
			var prereqPolicy mcp.PrerequisitePolicyFunc
			if tt.withPolicy {
				prereqPolicy = policy.check
			}
			tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
				DispatchDeps:       tt.dispatchDeps,
				PrerequisitePolicy: prereqPolicy,
				Enqueuer:           eq,
				LocalEnqueuer:      eq,
			})

			result := callDaemonTool(t, tool, map[string]any{
				"action":   "enqueue",
				"task_id":  "task-existing",
				"executor": "test",
			})

			if !result.IsError {
				t.Fatalf("expected prerequisite-misconfiguration error, got success: %s", daemonResultText(t, result))
			}
			if eq.lastReq.TaskID != "" {
				t.Fatalf("SubmitTask called unexpectedly (enforcement bypassed); last request: %+v", eq.lastReq)
			}
			if text := daemonResultText(t, result); !strings.Contains(text, "prerequisite") {
				t.Fatalf("error = %q, want prerequisite detail", text)
			}
			if policy.calls != 0 {
				t.Fatalf("policy calls = %d, want 0 (misconfigured enforcement must not silently pass through the policy)", policy.calls)
			}
		})
	}
}

// TestEnqueueExistingTaskDispatchesWhenNoPrerequisiteEnforcementConfigured pins
// the other side of the contract: a runtime that wires NEITHER a DispatchLifecycle
// NOR a prerequisite policy performs no SDLC prerequisite enforcement (it owns no
// task store in which prerequisites could exist), so an existing-task dispatch
// proceeds unimpeded. This is the legitimate minimal/no-SDLC dispatch path; the
// fail-closed guard must not turn it into a regression.
func TestEnqueueExistingTaskDispatchesWhenNoPrerequisiteEnforcementConfigured(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
		// Hydrator only: no Lifecycle, no PrerequisitePolicy => enforcement not expected.
		DispatchDeps:  &mcp.DispatchDeps{Hydrator: enqueuePrereqHydrator{}},
		Enqueuer:      eq,
		LocalEnqueuer: eq,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "task-existing",
		"workflow": "simple-pipeline",
		"executor": "test",
	})

	if result.IsError {
		t.Fatalf("expected success for a no-enforcement runtime, got error: %s", daemonResultText(t, result))
	}
	if eq.lastReq.TaskID != "task-existing" {
		t.Fatalf("SubmitTask not called with the existing task; last request: %+v", eq.lastReq)
	}
}

// questRootFromSubmit unmarshals the captured EnqueueRequest.TaskSpec and
// returns the quest's Context.Extra["root"] value (or "" when absent). The
// TaskSpec is the JSON-marshaled quest handed to the enqueuer, so it is the
// authoritative record of what the worker will receive.
func questRootFromSubmit(t *testing.T, req mcp.EnqueueRequest) string {
	t.Helper()
	var q executor.Quest
	if err := json.Unmarshal(req.TaskSpec, &q); err != nil {
		t.Fatalf("unmarshal TaskSpec: %v", err)
	}
	root, _ := q.Context.Extra["root"].(string)
	return root
}

// TestEnqueueTaskIDPathAppliesRoot asserts that a caller-supplied 'root' MCP
// argument is injected into the quest's Context.Extra["root"] on the task_id
// (existing-task) enqueue path — not only the ad-hoc prompt path. The executors
// read Context.Extra["root"] as the explicit per-request working-directory
// override, so dropping it silently for existing-task dispatch would ignore the
// caller's intent.
func TestEnqueueTaskIDPathAppliesRoot(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
		// Hydrator only: no Lifecycle, no PrerequisitePolicy => enforcement not expected.
		DispatchDeps:  &mcp.DispatchDeps{Hydrator: enqueuePrereqHydrator{}},
		Enqueuer:      eq,
		LocalEnqueuer: eq,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "task-existing",
		"workflow": "simple-pipeline",
		"executor": "test",
		"root":     "/tmp/task-workdir",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}
	if got := questRootFromSubmit(t, eq.lastReq); got != "/tmp/task-workdir" {
		t.Fatalf("quest Context.Extra[\"root\"] = %q on task_id path, want %q", got, "/tmp/task-workdir")
	}
}

// TestEnqueueTaskIDPathNilQuestFailsClosed guards the SIGSEGV where the task_id
// enqueue path assigned the hydrator's result to quest without a nil guard: a
// hydrator returning (nil, nil) then panicked on the quest.Context.Extra
// dereference in the root-injection block. Unlike the ad-hoc prompt path, which
// can synthesize a minimal quest from the caller's prompt, task-based mode has
// no prompt to fall back on, so it must fail closed with a clear error.
func TestEnqueueTaskIDPathNilQuestFailsClosed(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
		DispatchDeps:  &mcp.DispatchDeps{Hydrator: enqueueNilQuestHydrator{}},
		Enqueuer:      eq,
		LocalEnqueuer: eq,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "task-existing",
		"workflow": "simple-pipeline",
		"executor": "test",
		"root":     "/tmp/task-workdir",
	})

	if !result.IsError {
		t.Fatalf("expected error when hydration returns no quest, got success: %s", daemonResultText(t, result))
	}
	text := daemonResultText(t, result)
	if !strings.Contains(text, "task-existing") || !strings.Contains(text, "no quest") {
		t.Fatalf("error = %q, want the task id and a statement that hydration produced no quest", text)
	}
	if eq.lastReq.TaskID != "" {
		t.Fatalf("SubmitTask called unexpectedly; last request: %+v", eq.lastReq)
	}
}

// TestEnqueueTaskIDPathNilQuestDoesNotEnqueueNullSpec covers the silent half of
// the same defect. Without a 'root' argument the nil quest never reaches a
// dereference; it marshals to the JSON literal "null" and a contentless spec is
// handed to the enqueuer. The guard must reject this too, so a hydrator that
// yields nothing never reaches a worker.
func TestEnqueueTaskIDPathNilQuestDoesNotEnqueueNullSpec(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
		DispatchDeps:  &mcp.DispatchDeps{Hydrator: enqueueNilQuestHydrator{}},
		Enqueuer:      eq,
		LocalEnqueuer: eq,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "task-existing",
		"workflow": "simple-pipeline",
		"executor": "test",
	})

	if !result.IsError {
		t.Fatalf("expected error when hydration returns no quest, got success: %s", daemonResultText(t, result))
	}
	if eq.lastReq.TaskID != "" {
		t.Fatalf("SubmitTask called unexpectedly; last request: %+v", eq.lastReq)
	}
}

// TestEnqueueAdhocPathAppliesRoot guards the ad-hoc prompt path so the shared
// injection keeps honoring 'root' there too after it moves out of the branch.
func TestEnqueueAdhocPathAppliesRoot(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:      eq,
		LocalEnqueuer: eq,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"executor":   "test",
		"project_id": "test-project",
		"root":       "/tmp/adhoc-workdir",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}
	if got := questRootFromSubmit(t, eq.lastReq); got != "/tmp/adhoc-workdir" {
		t.Fatalf("quest Context.Extra[\"root\"] = %q on adhoc path, want %q", got, "/tmp/adhoc-workdir")
	}
}

func TestEnqueuePushTargetsSetTarballMode(t *testing.T) {
	for _, target := range []string{"remote", "cloud"} {
		t.Run(target, func(t *testing.T) { assertEnqueueTarball(t, target) })
	}
}

func assertEnqueueTarball(t *testing.T, target string) {
	t.Helper()
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	uploader := &enqueueTestUploader{
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "abcdef1234567890",
		},
	}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{
		Enqueuer:          eq,
		LocalEnqueuer:     eq,
		WorkspaceUploader: uploader,
		ProjectRoot:       t.TempDir(),
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"target":     target,
		"executor":   "test",
		"project_id": "test-project",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}

	// Verify uploader was called
	if !uploader.called {
		t.Fatal("workspace uploader was not called")
	}

	// Verify contract has tarball mode
	if eq.lastReq.Contract.WorkspaceMode != "tarball" {
		t.Errorf("WorkspaceMode = %q, want %q", eq.lastReq.Contract.WorkspaceMode, "tarball")
	}

	// Verify workspace_uri is the opaque provider artifact URI returned by the
	// uploader (the host does not assume a provider-specific scheme).
	if eq.lastReq.Contract.WorkspaceURI != "artifact://workspace.tar.gz" {
		t.Errorf("WorkspaceURI = %q, want the uploader's ArtifactURI", eq.lastReq.Contract.WorkspaceURI)
	}

	// Verify sha256 is populated
	if eq.lastReq.Contract.WorkspaceSHA256 != "abcdef1234567890" {
		t.Errorf("WorkspaceSHA256 = %q, want %q", eq.lastReq.Contract.WorkspaceSHA256, "abcdef1234567890")
	}

	// Verify dispatch_mode=push label
	if eq.lastReq.Labels["dispatch_mode"] != "push" {
		t.Errorf("dispatch_mode label = %q, want %q", eq.lastReq.Labels["dispatch_mode"], "push")
	}
}

func TestEnqueueDefaultTargetPrefersCloudEnqueuerWithWorktreeContract(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	uploader := &enqueueTestUploader{
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "abc",
		},
	}

	eq := &enqueueTestEnqueuer{}
	tool, localQueue := newQueueBackedDaemonToolWithDeps(t, reg, mcp.DaemonToolDeps{
		Enqueuer:          eq,
		WorkspaceUploader: uploader,
		ProjectRoot:       t.TempDir(),
	})

	// For local target, we need a worker querier that returns matching workers.
	// Without one, validation is skipped (nil querier).
	result := callDaemonTool(t, tool, map[string]any{
		"executor":   "test",
		"action":     "enqueue",
		"prompt":     "do something",
		"project_id": "test-project",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}

	// Verify uploader was NOT called when target is omitted. The default route
	// keeps a worktree contract and uses the remote polling queue when C2 is
	// available.
	if uploader.called {
		t.Fatal("workspace uploader should not be called when target is omitted")
	}

	if eq.lastReq.TaskID == "" {
		t.Fatal("cloud enqueuer was not called")
	}
	if workspaceMode := eq.lastReq.Contract.WorkspaceMode; workspaceMode != "worktree" {
		t.Errorf("WorkspaceMode = %q, want %q", workspaceMode, "worktree")
	}

	if count := localQueue.Count(); count != 0 {
		t.Fatalf("queued row count = %d, want 0 when cloud enqueuer is available", count)
	}
}

func TestEnqueueLocalWithoutCloudPluginUsesLocalEnqueuer(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	tool, localQueue := newQueueBackedDaemonTool(t, reg)

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something locally",
		"executor":   "test",
		"project_id": "test-project",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}

	if count := localQueue.Count(); count != 1 {
		t.Fatalf("queued row count = %d, want 1", count)
	}
}

func TestEnqueueLocalTargetWithUnknownExecutorReturnsError(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	tool, _ := newQueueBackedDaemonTool(t, reg)

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something locally",
		"executor":   "missing",
		"project_id": "test-project",
	})

	if !result.IsError {
		t.Fatal("expected error for unknown local executor")
	}

	// The refusal now precedes task creation, so there is no queue outcome to
	// carry a submission_error envelope; the named refusal is the whole result.
	text := daemonResultText(t, result)
	if !strings.Contains(text, `unknown local executor "missing"`) {
		t.Fatalf("error = %q, want unknown local executor detail", text)
	}
}

func TestEnqueueCloudTargetStillUsesCloudEnqueuerWhenAvailable(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	uploader := &enqueueTestUploader{
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "abcdef1234567890",
		},
	}
	tool, localQueue := newQueueBackedDaemonToolWithDeps(t, reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:          eq,
		WorkspaceUploader: uploader,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "ship to cloud",
		"target":     "cloud",
		"executor":   "test",
		"project_id": "test-project",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}
	if eq.lastReq.TaskID == "" {
		t.Fatal("cloud enqueuer was not called")
	}

	if count := localQueue.Count(); count != 0 {
		t.Fatalf("queued row count = %d, want 0 for cloud-target enqueue", count)
	}
}

func TestEnqueueCloudTargetRequiresUploader(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	// No workspace uploader configured
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:      eq,
		LocalEnqueuer: eq,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"target":     "cloud",
		"executor":   "test",
		"project_id": "test-project",
	})

	if !result.IsError {
		t.Fatal("expected error when no workspace uploader configured")
	}

	text := daemonResultText(t, result)
	if text != "remote enqueue unavailable: no workspace uploader configured" {
		t.Errorf("error should name the missing workspace uploader, got: %s", text)
	}
}

func TestEnqueueCloudResultContainsTaskID(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	uploader := &enqueueTestUploader{
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "sha",
		},
	}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:          eq,
		LocalEnqueuer:     eq,
		WorkspaceUploader: uploader,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "hello",
		"target":     "cloud",
		"executor":   "test",
		"project_id": "test-project",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}

	text := daemonResultText(t, result)
	var resp struct {
		TaskID string `json:"task_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("failed to parse response: %v", err)
	}
	if resp.Status != "enqueued" {
		t.Errorf("status = %q, want %q", resp.Status, "enqueued")
	}
}

func TestEnqueueRegistersTaskWithEventSubscriber(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	subscriber := &enqueueTestSubscriber{}
	uploader := &enqueueTestUploader{
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "sha",
		},
	}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:          eq,
		LocalEnqueuer:     eq,
		EventSubscriber:   subscriber,
		WorkspaceUploader: uploader,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "hello",
		"target":     "cloud",
		"executor":   "test",
		"project_id": "test-project",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}
	if len(subscriber.subscribed) != 1 {
		t.Fatalf("subscription count = %d, want 1", len(subscriber.subscribed))
	}
	if subscriber.subscribed[0] == "" {
		t.Fatal("expected non-empty subscribed task ID")
	}
}

func TestUploadSizeValidation(t *testing.T) {
	t.Run("oversized_tarball_rejected_client_side", func(t *testing.T) {
		reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
		eq := &enqueueTestEnqueuer{}
		// Uploader that returns ErrWorkspaceTooLarge to simulate a too-large tarball.
		uploader := &enqueueTestUploader{
			err: mcp.ErrWorkspaceTooLarge,
		}
		tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{
			Enqueuer:          eq,
			LocalEnqueuer:     eq,
			WorkspaceUploader: uploader,
			ProjectRoot:       t.TempDir(),
		})

		result := callDaemonTool(t, tool, map[string]any{
			"action":     "enqueue",
			"prompt":     "do something",
			"target":     "cloud",
			"executor":   "test",
			"project_id": "test-project",
		})

		if !result.IsError {
			t.Fatal("expected error for oversized workspace, got success")
		}

		text := daemonResultText(t, result)
		if !strings.Contains(text, "1 GB") {
			t.Errorf("error should mention size limit, got: %s", text)
		}
		if !strings.Contains(text, ".gitignore") {
			t.Errorf("error should suggest .gitignore, got: %s", text)
		}
	})

	t.Run("max_workspace_upload_size_constant", func(t *testing.T) {
		if mcp.MaxWorkspaceUploadSize != 1<<30 {
			t.Fatalf("MaxWorkspaceUploadSize = %d, want %d (1 GiB)", mcp.MaxWorkspaceUploadSize, 1<<30)
		}
	})

	t.Run("error_workspace_too_large_defined", func(t *testing.T) {
		if mcp.ErrWorkspaceTooLarge == nil {
			t.Fatal("ErrWorkspaceTooLarge should not be nil")
		}
		msg := mcp.ErrWorkspaceTooLarge.Error()
		if !strings.Contains(msg, ".gitignore") {
			t.Errorf("ErrWorkspaceTooLarge message should mention .gitignore, got: %s", msg)
		}
	})
}

func TestUploadRetryOnExpiry(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	uploader := &retryTestUploader{
		failCount: 1,
		// Provider classifies this as an immediate retry (it refreshed a
		// credential/destination); the host stays provider-neutral.
		failErr: mcp.NewRetryableUploadError("provider refreshed upload destination", true, true),
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "abc123",
		},
	}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{
		Enqueuer:          eq,
		LocalEnqueuer:     eq,
		WorkspaceUploader: uploader,
		ProjectRoot:       t.TempDir(),
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"target":     "cloud",
		"executor":   "test",
		"project_id": "test-project",
	})

	if result.IsError {
		t.Fatalf("expected success after retry, got error: %s", daemonResultText(t, result))
	}

	// Verify uploader was called twice (initial + 1 retry).
	if got := int(uploader.calls.Load()); got != 2 {
		t.Errorf("upload calls = %d, want 2", got)
	}

	// Verify the final result was used.
	if eq.lastReq.Contract.WorkspaceSHA256 != "abc123" {
		t.Errorf("WorkspaceSHA256 = %q, want %q", eq.lastReq.Contract.WorkspaceSHA256, "abc123")
	}
}

func TestUploadRetryOnTransientError(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	uploader := &retryTestUploader{
		failCount: 1,
		// Provider classifies this as a transient error -> retry after backoff.
		failErr: mcp.NewRetryableUploadError("transient transport error", true, false),
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "def456",
		},
	}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{
		Enqueuer:          eq,
		LocalEnqueuer:     eq,
		WorkspaceUploader: uploader,
		ProjectRoot:       t.TempDir(),
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"target":     "cloud",
		"executor":   "test",
		"project_id": "test-project",
	})

	if result.IsError {
		t.Fatalf("expected success after retry, got error: %s", daemonResultText(t, result))
	}

	if got := int(uploader.calls.Load()); got != 2 {
		t.Errorf("upload calls = %d, want 2", got)
	}
}

func TestUploadMaxRetriesExhausted(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	uploader := &retryTestUploader{
		failCount: 10, // more than max retries
		failErr:   mcp.NewRetryableUploadError("transient transport error", true, false),
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "nope",
		},
	}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{
		Enqueuer:          eq,
		LocalEnqueuer:     eq,
		WorkspaceUploader: uploader,
		ProjectRoot:       t.TempDir(),
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"target":     "cloud",
		"executor":   "test",
		"project_id": "test-project",
	})

	if !result.IsError {
		t.Fatal("expected error after max retries exhausted")
	}

	text := daemonResultText(t, result)
	if !strings.Contains(text, "upload failed") {
		t.Errorf("error should mention upload failed, got: %s", text)
	}

	// Should have been called exactly 3 times (1 initial + 2 retries).
	if got := int(uploader.calls.Load()); got != 3 {
		t.Errorf("upload calls = %d, want 3", got)
	}
}

func TestUploadNoRetryOnNonRetryableError(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	uploader := &retryTestUploader{
		failCount: 10,
		failErr:   fmt.Errorf("permission denied: service account lacks storage.objects.create"),
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "nope",
		},
	}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{
		Enqueuer:          eq,
		LocalEnqueuer:     eq,
		WorkspaceUploader: uploader,
		ProjectRoot:       t.TempDir(),
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"target":     "cloud",
		"executor":   "test",
		"project_id": "test-project",
	})

	if !result.IsError {
		t.Fatal("expected error for non-retryable error")
	}

	// Should have been called only once (no retries).
	if got := int(uploader.calls.Load()); got != 1 {
		t.Errorf("upload calls = %d, want 1 (no retry for non-retryable error)", got)
	}
}

func TestUploadNoRetryOnWorkspaceTooLarge(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	uploader := &retryTestUploader{
		failCount: 10,
		failErr:   mcp.ErrWorkspaceTooLarge,
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "nope",
		},
	}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{
		Enqueuer:          eq,
		LocalEnqueuer:     eq,
		WorkspaceUploader: uploader,
		ProjectRoot:       t.TempDir(),
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"target":     "cloud",
		"executor":   "test",
		"project_id": "test-project",
	})

	if !result.IsError {
		t.Fatal("expected error for workspace too large")
	}

	text := daemonResultText(t, result)
	if !strings.Contains(text, "workspace too large") {
		t.Errorf("error should mention workspace too large, got: %s", text)
	}

	// Should have been called only once (no retry for size errors).
	if got := int(uploader.calls.Load()); got != 1 {
		t.Errorf("upload calls = %d, want 1", got)
	}
}

func TestAttemptIDUniqueness(t *testing.T) {
	// Verify that multiple enqueue calls produce different task IDs when using
	// ad-hoc prompt mode (which generates adhoc-{timestamp} IDs).
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	uploader := &enqueueTestUploader{
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "abc",
		},
	}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{
		Enqueuer:          eq,
		LocalEnqueuer:     eq,
		WorkspaceUploader: uploader,
		ProjectRoot:       t.TempDir(),
	})

	// Collect task IDs from multiple enqueue calls.
	taskIDs := make(map[string]bool)
	for i := 0; i < 5; i++ {
		result := callDaemonTool(t, tool, map[string]any{
			"action":     "enqueue",
			"prompt":     fmt.Sprintf("task %d", i),
			"target":     "cloud",
			"executor":   "test",
			"project_id": "test-project",
		})
		if result.IsError {
			t.Fatalf("enqueue %d failed: %s", i, daemonResultText(t, result))
		}
		taskID := eq.lastReq.TaskID
		if taskIDs[taskID] {
			t.Errorf("duplicate task ID %q on enqueue %d", taskID, i)
		}
		taskIDs[taskID] = true
	}
}

func TestEnqueueWithModelSetsContractModel(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "opencode", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:      eq,
		LocalEnqueuer: eq,
		ModelValidator: &enqueueTestModelValidator{
			models: []string{"gemini-2.5-flash", "gpt-5-mini"},
		},
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"executor":   "opencode",
		"model":      "gemini-2.5-flash",
		"project_id": "test-project",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}
	if eq.lastReq.Contract.Model != "gemini-2.5-flash" {
		t.Errorf("Contract.Model = %q, want %q", eq.lastReq.Contract.Model, "gemini-2.5-flash")
	}
}

func TestEnqueueWithInvalidModelReturnsClearError(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "opencode", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:      eq,
		LocalEnqueuer: eq,
		ModelValidator: &enqueueTestModelValidator{
			models: []string{"zen/gemini-2.5-flash", "zen/gpt-5-mini"},
		},
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"executor":   "opencode",
		"model":      "not-a-real-model",
		"project_id": "test-project",
	})

	if !result.IsError {
		t.Fatal("expected invalid model error")
	}

	text := daemonResultText(t, result)
	if !strings.Contains(text, `invalid model "not-a-real-model"`) {
		t.Errorf("error = %q, want invalid model detail", text)
	}
	if !strings.Contains(text, "did you mean") {
		t.Errorf("error = %q, want suggestions", text)
	}
	if !strings.Contains(text, "zen/gemini-2.5-flash") {
		t.Errorf("error = %q, want catalog-backed suggestion", text)
	}
}

func TestEnqueueWithBareModelResolvesFromCatalog(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "opencode", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:      eq,
		LocalEnqueuer: eq,
		ModelValidator: &enqueueTestModelValidator{
			models: []string{"zen/gemini-2.5-flash", "zen/gpt-5-mini"},
		},
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"executor":   "opencode",
		"model":      "gpt-5-mini",
		"project_id": "test-project",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}
	if eq.lastReq.Contract.Model != "zen/gpt-5-mini" {
		t.Errorf("Contract.Model = %q, want %q", eq.lastReq.Contract.Model, "zen/gpt-5-mini")
	}
}

func TestEnqueueWithAmbiguousBareModelReturnsSuggestions(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "opencode", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:      eq,
		LocalEnqueuer: eq,
		ModelValidator: &enqueueTestModelValidator{
			models: []string{"zen/gpt-5-mini", "openai/gpt-5-mini"},
		},
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"executor":   "opencode",
		"model":      "gpt-5-mini",
		"project_id": "test-project",
	})

	if !result.IsError {
		t.Fatal("expected ambiguous bare model error")
	}

	text := daemonResultText(t, result)
	if !strings.Contains(text, `invalid model "gpt-5-mini"`) {
		t.Errorf("error = %q, want invalid model detail", text)
	}
	if !strings.Contains(text, "zen/gpt-5-mini") || !strings.Contains(text, "openai/gpt-5-mini") {
		t.Errorf("error = %q, want disambiguation suggestions", text)
	}
}

func TestEnqueueWithoutModelUsesDefaultExecutorModel(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "opencode", Adapter: "test", Model: "default-model"}})
	eq := &enqueueTestEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:      eq,
		LocalEnqueuer: eq,
		ModelValidator: &enqueueTestModelValidator{
			models: []string{"gemini-2.5-flash", "gpt-5-mini"},
		},
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something",
		"executor":   "opencode",
		"project_id": "test-project",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}
	if eq.lastReq.Contract.Model != "" {
		t.Errorf("Contract.Model = %q, want empty string so executor default is preserved", eq.lastReq.Contract.Model)
	}
}

// --- OSS core-neutrality R2: opaque provider-options pass-through ---
//
// The host no longer validates provider-shaped completion semantics
// (patch_policy / completion_contract). Those are opaque per-dispatch options
// forwarded verbatim to the dispatch provider, which owns their meaning and
// validation (moved to the cloud plugin in the ship-together Phase 2). These
// tests assert the neutral host behavior: opaque pass-through, no
// interpretation, and no provider vocabulary in the host enqueue path.

// TestEnqueueProviderOptionsPassThrough verifies provider_options supplied as a
// JSON object are forwarded verbatim onto the enqueue payload's
// Contract.ProviderOptions, and that the host performs NO provider-shaped
// validation: a combination the former host validator rejected (patch_policy=
// required on a local dispatch without a vcs_mutation contract) now passes the
// host untouched for the provider to validate.
func TestEnqueueProviderOptionsPassThrough(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool, _ := newQueueBackedDaemonToolWithDeps(t, reg, mcp.DaemonToolDeps{
		Enqueuer:    eq,
		ProjectRoot: t.TempDir(),
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something locally",
		"executor":   "test",
		"project_id": "test-project",
		"provider_options": map[string]any{
			"patch_policy":        "required",
			"completion_contract": "vcs_mutation",
		},
	})

	if result.IsError {
		t.Fatalf("expected success (host does not validate provider_options), got error: %s", daemonResultText(t, result))
	}
	got := eq.lastReq.Contract.ProviderOptions
	if got["patch_policy"] != "required" || got["completion_contract"] != "vcs_mutation" {
		t.Errorf("Contract.ProviderOptions = %#v, want {patch_policy:required, completion_contract:vcs_mutation}", got)
	}
}

// TestEnqueueProviderOptionsJSONString verifies provider_options also accepts a
// JSON-encoded object string (some MCP clients stringify nested objects).
func TestEnqueueProviderOptionsJSONString(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool, _ := newQueueBackedDaemonToolWithDeps(t, reg, mcp.DaemonToolDeps{
		Enqueuer:    eq,
		ProjectRoot: t.TempDir(),
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":           "enqueue",
		"prompt":           "do something locally",
		"executor":         "test",
		"project_id":       "test-project",
		"provider_options": `{"patch_policy":"optional"}`,
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}
	if got := eq.lastReq.Contract.ProviderOptions["patch_policy"]; got != "optional" {
		t.Errorf("Contract.ProviderOptions[patch_policy] = %q, want %q", got, "optional")
	}
}

// TestEnqueueNoProviderOptions verifies the default path: omitting
// provider_options yields no options and no error.
func TestEnqueueNoProviderOptions(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool, _ := newQueueBackedDaemonToolWithDeps(t, reg, mcp.DaemonToolDeps{
		Enqueuer:    eq,
		ProjectRoot: t.TempDir(),
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something locally",
		"executor":   "test",
		"project_id": "test-project",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}
	if len(eq.lastReq.Contract.ProviderOptions) != 0 {
		t.Errorf("Contract.ProviderOptions = %#v, want empty", eq.lastReq.Contract.ProviderOptions)
	}
}

// TestEnqueueInvalidProviderOptionsRejected verifies a malformed provider_options
// value (a non-object string) is rejected with a clear error before submit.
func TestEnqueueInvalidProviderOptionsRejected(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	tool, _ := newQueueBackedDaemonTool(t, reg)

	result := callDaemonTool(t, tool, map[string]any{
		"action":           "enqueue",
		"prompt":           "do something",
		"executor":         "test",
		"project_id":       "test-project",
		"provider_options": "not-json",
	})

	if !result.IsError {
		t.Fatal("expected error for malformed provider_options")
	}
	if text := daemonResultText(t, result); !strings.Contains(text, "provider_options") {
		t.Fatalf("error = %q, want provider_options guidance", text)
	}
}

// TestLocalEnqueuerRefusesEmptyRequiredEngine pins the enqueue-arm guarantee:
// LocalEnqueuer.SubmitTask must refuse an empty RequiredEngine with a named error
// when the choice is ambiguous. An empty engine is not "any engine" — the
// worker's engine registry rejects "" as `engine "" not registered`, so a row
// enqueued with an empty engine is an unrunnable row (the bug this closes). A
// single registered executor is instead auto-resolved (see
// TestLocalEnqueuerResolvesSingleRegisteredEngine); several are refused because
// defaulting to one would pick an engine the caller did not choose.
func TestLocalEnqueuerRefusesEmptyRequiredEngine(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test", Adapter: "test"},
		{Name: "other", Adapter: "test"},
	})
	localQueue := &enqueueTestLocalQueue{}
	le := mcp.NewLocalEnqueuer(reg, localQueue)

	err := le.SubmitTask(context.Background(), mcp.EnqueueRequest{
		TaskID:         "task-empty-engine",
		TaskSpec:       []byte(`{}`),
		RequiredEngine: "",
		Contract:       daemonproto.EnqueueContract{ExecutionTimeout: "15m", RevisionBudget: 1, WorkspaceMode: "worktree"},
	})
	if err == nil {
		t.Fatal("SubmitTask with an empty RequiredEngine returned nil; want a named refusal")
	}
	if !strings.Contains(err.Error(), "required engine") {
		t.Errorf("error = %q, want it to name the missing required engine", err)
	}
	for _, want := range []string{"test", "other"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to name the registered executor %q for actionability", err, want)
		}
	}
	if len(localQueue.specs) != 0 {
		t.Errorf("backend Enqueue was reached (%+v); a refused row must not be written", localQueue.specs)
	}
}

// TestEnqueueLocalNoExecutorRefusedNamingExecutors pins the handler arm: the MCP
// enqueue handler on the local path with no executor and an ambiguous choice is
// refused with an actionable message naming the registered executors, and
// nothing durable is written: no queue row, and no ad-hoc task record for the
// prompt.
func TestEnqueueLocalNoExecutorRefusedNamingExecutors(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test", Adapter: "test"},
		{Name: "other", Adapter: "test"},
	})
	creator := newTestTaskCreator()
	tool, localQueue := newQueueBackedDaemonToolWithDeps(t, reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(), TaskCreator: creator})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something locally",
		"project_id": "test-project",
	})

	if !result.IsError {
		t.Fatalf("local enqueue with no executor and two registered executors returned success; want a refusal naming the registered executors")
	}
	text := daemonResultText(t, result)
	if !strings.Contains(text, "required engine") {
		t.Errorf("error = %q, want it to name the missing required engine", text)
	}
	for _, want := range []string{"test", "other"} {
		if !strings.Contains(text, want) {
			t.Errorf("error = %q, want it to name the registered executor %q", text, want)
		}
	}
	if localQueue.Count() != 0 {
		t.Errorf("queued row count = %d, want 0 on refusal", localQueue.Count())
	}
	if created := creator.counter.Load(); created != 0 {
		t.Errorf("ad-hoc tasks created = %d, want 0: the refusal must precede task creation", created)
	}
}
