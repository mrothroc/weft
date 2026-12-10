package runtimegates_test

// End-to-end coverage of the REAL plugin verification gate
// (runtimegates.VerificationGateRunner.RunLocal — `go build` + `go test`
// against a generated module) driven through the neutral core/worker
// workflow loop. Relocated from internal/daemon/worker/workflow_e2e_test.go
// in the R3 host-test neutralization: the behavior under test here is the
// plugin's verification gate inside the revision loop, so the test lives
// with the plugin. The host loop's own behavior remains covered by the
// neutral-fixture tests in internal/daemon/worker.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

// verifWorkflowBackend is a self-contained worker backend for the
// verification-pipeline tests: it leases a fixed workflow task, records
// completion/failure/escalation outcomes, and signals workflowDoneCh when a
// progress message reports the target workflow state, before terminal reporting.
// doneCh closes after the terminal outcome is recorded.
type verifWorkflowBackend struct {
	mu sync.Mutex

	registerResp  coreworker.RegisterResponse
	heartbeatResp coreworker.HeartbeatResponse

	leases   []*executor.TaskLease
	leaseIdx atomic.Int32

	completedTokens []string
	failedTokens    []string
	escalatedTokens []string

	progressMessages []string
	gateEvaluations  []executor.GateEvaluationRecord

	doneCh   chan struct{}
	doneOnce sync.Once

	workflowDoneCh   chan struct{}
	workflowDoneOnce sync.Once
	targetState      string
}

func (b *verifWorkflowBackend) Register(_ context.Context, _ coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	return b.registerResp, nil
}

func (b *verifWorkflowBackend) Heartbeat(_ context.Context) (coreworker.HeartbeatResponse, error) {
	return b.heartbeatResp, nil
}

func (b *verifWorkflowBackend) LeaseTask(_ context.Context) (*executor.TaskLease, error) {
	idx := int(b.leaseIdx.Add(1) - 1)
	if idx >= len(b.leases) {
		return nil, executor.ErrNoTasks
	}
	return b.leases[idx], nil
}

// Finite authority keeps these verification-gate tests on their intended path;
// worker admission without renewal is covered by the core refusal tests.
func (b *verifWorkflowBackend) RenewLease(ctx context.Context, ref executor.LeaseRef) (coreworker.LeaseRenewal, error) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.Lease != ref || ref.Generation == "" {
		return coreworker.LeaseRenewal{}, fmt.Errorf("verification fixture requires bound lease")
	}
	now := time.Now().UTC()
	return coreworker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(10 * b.registerResp.HeartbeatInterval)}, nil
}

func (b *verifWorkflowBackend) AckTask(_ context.Context, _ string) error { return nil }

func (b *verifWorkflowBackend) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gateEvaluations = append(b.gateEvaluations, record)
	return nil
}

var _ executor.GateEvaluationRecorder = (*verifWorkflowBackend)(nil)

func (b *verifWorkflowBackend) Progress(_ context.Context, _ string, _ int, msg string) error {
	b.mu.Lock()
	b.progressMessages = append(b.progressMessages, msg)
	b.mu.Unlock()

	if b.targetState == "" {
		return nil
	}
	var progress struct {
		WorkflowState string `json:"workflow_state"`
	}
	if err := json.Unmarshal([]byte(msg), &progress); err != nil {
		return nil
	}
	if progress.WorkflowState == b.targetState {
		b.workflowDoneOnce.Do(func() { close(b.workflowDoneCh) })
	}
	return nil
}

func (b *verifWorkflowBackend) Complete(_ context.Context, leaseToken string, _ executor.RunResult) error {
	b.mu.Lock()
	b.completedTokens = append(b.completedTokens, leaseToken)
	b.mu.Unlock()
	b.doneOnce.Do(func() { close(b.doneCh) })
	return nil
}

func (b *verifWorkflowBackend) Fail(_ context.Context, leaseToken string, _ string) error {
	b.mu.Lock()
	b.failedTokens = append(b.failedTokens, leaseToken)
	b.mu.Unlock()
	b.doneOnce.Do(func() { close(b.doneCh) })
	return nil
}

func (b *verifWorkflowBackend) Escalate(_ context.Context, leaseToken string, _ executor.EscalationEvent) error {
	b.mu.Lock()
	b.escalatedTokens = append(b.escalatedTokens, leaseToken)
	b.mu.Unlock()
	b.doneOnce.Do(func() { close(b.doneCh) })
	return nil
}

func (b *verifWorkflowBackend) Close() error { return nil }

func (b *verifWorkflowBackend) getCompleted() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.completedTokens...)
}

func (b *verifWorkflowBackend) getFailed() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.failedTokens...)
}

func (b *verifWorkflowBackend) getEscalated() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.escalatedTokens...)
}

func (b *verifWorkflowBackend) getProgressMessages() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.progressMessages...)
}

func newVerificationWorkflowBackend(spec json.RawMessage, leaseToken, taskID, targetState string) *verifWorkflowBackend {
	return &verifWorkflowBackend{
		registerResp: coreworker.RegisterResponse{
			WorkerID:          "wf-verification-worker",
			Accepted:          true,
			HeartbeatInterval: 100 * time.Millisecond,
		},
		heartbeatResp: coreworker.HeartbeatResponse{OK: true},
		leases: []*executor.TaskLease{
			{Run: fixtureRun(leaseToken, "1"),
				LeaseToken:      leaseToken,
				LeaseGeneration: "1",
				LeaseTimeout:    time.Minute,
				TaskID:          taskID,
				TaskSpec:        spec,
				RequiredEngine:  "test-engine",
				Contract: executor.TaskContract{
					ExecutionTimeout: 30 * time.Second,
					RevisionBudget:   2,
				},
				Workflow: &executor.WorkflowSpec{
					ProcessName: "software-engineering",
					ProcessYAML: string(runtimeGateFixtureWorkflow(workflows.MustRead("software-engineering"))),
					StartState:  "in_progress",
					TargetState: targetState,
				},
			},
		},
		doneCh:         make(chan struct{}),
		workflowDoneCh: make(chan struct{}),
		targetState:    targetState,
	}
}

// fixedWorkspaceProvisioner provisions the same workspace root for every
// task so the engine and the verification gate observe the same module.
type fixedWorkspaceProvisioner struct {
	root string
}

func (p *fixedWorkspaceProvisioner) Provision(_ context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{ID: "verif-ws", RootDir: p.root, TaskID: opts.TaskID}, nil
}

func (p *fixedWorkspaceProvisioner) Cleanup(_ context.Context, _ *executor.Workspace) error {
	return nil
}

type verificationAttempt struct {
	sumBody      string
	testExpected int
}

// verificationPipelineEngine writes a small Go module into the workspace on
// each attempt; the per-attempt content determines whether the real
// build+test verification gate passes or rejects.
type verificationPipelineEngine struct {
	t        *testing.T
	attempts []verificationAttempt

	mu           sync.Mutex
	executeCalls int
}

func (e *verificationPipelineEngine) Execute(_ context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.mu.Lock()
	idx := e.executeCalls
	e.executeCalls++
	e.mu.Unlock()
	return e.applyAttempt(ws, idx)
}

func (e *verificationPipelineEngine) applyAttempt(ws *executor.Workspace, idx int) (gate.StageOutput, error) {
	if idx >= len(e.attempts) {
		return gate.StageOutput{}, fmt.Errorf("unexpected attempt %d, only %d scripted", idx+1, len(e.attempts))
	}
	if err := writeVerificationModule(ws.RootDir, e.attempts[idx]); err != nil {
		return gate.StageOutput{}, err
	}
	return gate.StageOutput{
		Stage: "execute",
		Data:  fmt.Sprintf("attempt-%d", idx+1),
	}, nil
}

func (e *verificationPipelineEngine) snapshot() (executeCalls int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.executeCalls
}

type verificationPipelineGateRunner struct {
	t        *testing.T
	root     string
	verifier *runtimegates.VerificationGateRunner

	mu                   sync.Mutex
	codeReviewCalls      int
	verificationCalls    int
	acceptanceCheckCalls int
	reviewCleanCalls     int
	verificationInputs   []string
}

// workspaceRootFromGateOutput extracts the workspace root from a
// gate.StageOutput that may carry either the legacy bare-string payload
// or the new core/worker.WorkflowGateInput struct.
func workspaceRootFromGateOutput(output gate.StageOutput) (string, bool) {
	switch v := output.Data.(type) {
	case string:
		return v, true
	case coreworker.WorkflowGateInput:
		return v.Root, true
	case *coreworker.WorkflowGateInput:
		if v == nil {
			return "", false
		}
		return v.Root, true
	default:
		return "", false
	}
}

func newVerificationPipelineGateRunner(t *testing.T, root string) *verificationPipelineGateRunner {
	t.Helper()
	return &verificationPipelineGateRunner{
		t:        t,
		root:     root,
		verifier: runtimegates.NewVerificationGateRunner(root),
	}
}

func (g *verificationPipelineGateRunner) RunGates(ctx context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	g.t.Helper()

	result := &gate.RunResult{Accepted: true}
	for _, name := range names {
		switch name {
		case "code_review":
			g.mu.Lock()
			g.codeReviewCalls++
			g.mu.Unlock()
			result.Results = append(result.Results, gate.GateResult{
				GateName: "code_review",
				Passed:   true,
			})
		case "verification":
			root, ok := workspaceRootFromGateOutput(output)
			if !ok {
				return nil, fmt.Errorf("verification gate received %T output, want workspace root", output.Data)
			}
			g.mu.Lock()
			g.verificationCalls++
			g.verificationInputs = append(g.verificationInputs, root)
			g.mu.Unlock()
			if root != g.root {
				return nil, fmt.Errorf("verification gate root = %q, want %q", root, g.root)
			}
			gr, err := g.verifier.RunLocal(ctx, "verification", output)
			if err != nil {
				return nil, err
			}
			result.Merge(*gr)
		case "acceptance_check":
			// acceptance_check is exercised by dedicated unit tests
			// (see acceptance_check_gate_runner_test.go); this e2e
			// gate-runner just records that it was called and approves
			// so the verification-pass scenarios can run end to end
			// without depending on git fixture state.
			g.mu.Lock()
			g.acceptanceCheckCalls++
			g.mu.Unlock()
			result.Results = append(result.Results, gate.GateResult{
				GateName: "acceptance_check",
				Passed:   true,
			})
		case "review_clean":
			g.mu.Lock()
			g.reviewCleanCalls++
			g.mu.Unlock()
			result.Results = append(result.Results, gate.GateResult{
				GateName: "review_clean",
				Passed:   true,
			})
		default:
			return nil, fmt.Errorf("unexpected gate %q", name)
		}
	}
	return result, nil
}

func (g *verificationPipelineGateRunner) snapshot() (codeReviewCalls, verificationCalls int, verificationInputs []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	verificationInputs = append([]string(nil), g.verificationInputs...)
	return g.codeReviewCalls, g.verificationCalls, verificationInputs
}

func (g *verificationPipelineGateRunner) getReviewCleanCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reviewCleanCalls
}

func writeVerificationModule(root string, attempt verificationAttempt) error {
	files := map[string]string{
		"go.mod":                             "module example.com/verificationgate\n\ngo 1.21\n",
		filepath.Join("calc", "sum.go"):      fmt.Sprintf("package calc\n\nfunc Sum(a, b int) int {\n\t%s\n}\n", attempt.sumBody),
		filepath.Join("calc", "sum_test.go"): fmt.Sprintf("package calc\n\nimport \"testing\"\n\nfunc TestSum(t *testing.T) {\n\tif got := Sum(1, 2); got != %d {\n\t\tt.Fatalf(\"Sum(1, 2) = %%d, want %d\", got)\n\t}\n}\n", attempt.testExpected, attempt.testExpected),
	}

	for rel, content := range files {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", rel, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", rel, err)
		}
	}

	return nil
}

func TestE2E_WorkflowRunner_VerificationGatePasses(t *testing.T) {
	t.Parallel()

	workspaceRoot := t.TempDir()
	spec, _ := json.Marshal(map[string]string{"title": "wf-verification-pass"})
	backend := newVerificationWorkflowBackend(spec, "wf-verification-pass-lease", "wf-verification-pass-task", "completed")
	engine := &verificationPipelineEngine{
		t: t,
		attempts: []verificationAttempt{
			{sumBody: "return a + b", testExpected: 3},
		},
	}
	gates := newVerificationPipelineGateRunner(t, workspaceRoot)
	provisioner := &fixedWorkspaceProvisioner{root: workspaceRoot}

	loop := coreworker.NewWorkerLoop(
		backend,
		backend,
		backend,
		func(string) (executor.RuntimeEngine, error) { return engine, nil },
		provisioner,
		gates,
		coreworker.WorkerIdentity{
			WorkerID:    "wf-verification-pass-worker",
			Engines:     []string{"test-engine"},
			MaxParallel: 1,
			Version:     "1.0.0",
		},
		1, 10*time.Millisecond, 50*time.Millisecond,
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(ctx)
	}()

	// State progress precedes Complete; wait for the recorded outcome.
	select {
	case <-backend.doneCh:
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for workflow completion")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	if failed := backend.getFailed(); len(failed) != 0 {
		t.Fatalf("unexpected failures: %v", failed)
	}
	if escalated := backend.getEscalated(); len(escalated) != 0 {
		t.Fatalf("unexpected escalations: %v", escalated)
	}
	completed := backend.getCompleted()
	if len(completed) != 1 || completed[0] != "wf-verification-pass-lease" {
		t.Fatalf("completed tokens = %v, want [wf-verification-pass-lease]", completed)
	}

	executeCalls := engine.snapshot()
	if executeCalls != 1 {
		t.Fatalf("execute calls = %d, want 1", executeCalls)
	}

	codeReviewCalls, verificationCalls, verificationInputs := gates.snapshot()
	if codeReviewCalls != 1 {
		t.Fatalf("code review calls = %d, want 1", codeReviewCalls)
	}
	// Verification runs 1x: as the first gate in runWorkStage on
	// in_progress→verified (passes, then code_review runs).
	if verificationCalls != 1 {
		t.Fatalf("verification calls = %d, want 1", verificationCalls)
	}
	if len(verificationInputs) != 1 || verificationInputs[0] != workspaceRoot {
		t.Fatalf("verification inputs = %v, want [%s]", verificationInputs, workspaceRoot)
	}
	if reviewCleanCalls := gates.getReviewCleanCalls(); reviewCleanCalls != 0 {
		t.Fatalf("review_clean calls = %d, want 0", reviewCleanCalls)
	}

	progress := strings.Join(backend.getProgressMessages(), "\n")
	for _, state := range []string{"in_progress", "verified", "reviewing", "completed"} {
		if !strings.Contains(progress, state) {
			t.Fatalf("progress missing %q: %s", state, progress)
		}
	}
}

func TestE2E_WorkflowRunner_VerificationGateRejectsThenPasses(t *testing.T) {
	t.Parallel()

	workspaceRoot := t.TempDir()
	spec, _ := json.Marshal(map[string]string{"title": "wf-verification-revise"})
	backend := newVerificationWorkflowBackend(spec, "wf-verification-revise-lease", "wf-verification-revise-task", "completed")
	engine := &verificationPipelineEngine{
		t: t,
		attempts: []verificationAttempt{
			{sumBody: "return a + b", testExpected: 4},
			{sumBody: "return a + b", testExpected: 3},
		},
	}
	gates := newVerificationPipelineGateRunner(t, workspaceRoot)
	provisioner := &fixedWorkspaceProvisioner{root: workspaceRoot}

	loop := coreworker.NewWorkerLoop(
		backend,
		backend,
		backend,
		func(string) (executor.RuntimeEngine, error) { return engine, nil },
		provisioner,
		gates,
		coreworker.WorkerIdentity{
			WorkerID:    "wf-verification-revise-worker",
			Engines:     []string{"test-engine"},
			MaxParallel: 1,
			Version:     "1.0.0",
		},
		1, 10*time.Millisecond, 50*time.Millisecond,
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(ctx)
	}()

	// This test runs two full verification cycles end-to-end, where each
	// cycle shells out to the real `go build ./...` + `go test ./...`
	// against a generated module (see verificationPipelineGateRunner ->
	// VerificationGateRunner.RunLocal -> BuildTestGate.Check). Sibling
	// E2E tests each spawn their own `go` subprocesses and, under -race +
	// -parallel, contend for the same toolchain caches, file IO, and
	// scheduler. The work itself is inherently variable-time (build+test
	// subprocess wall-clock), so the outer deadline must be loose enough
	// to absorb that contention without hiding real regressions. 60s is
	// ~50x the isolated baseline (~1.1s) and well below the gate's own
	// 5-minute internal timeout.
	// State progress precedes Complete; wait for the recorded outcome.
	select {
	case <-backend.doneCh:
	case <-time.After(60 * time.Second):
		t.Fatal("timed out waiting for workflow completion")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	if failed := backend.getFailed(); len(failed) != 0 {
		t.Fatalf("unexpected failures: %v", failed)
	}
	if escalated := backend.getEscalated(); len(escalated) != 0 {
		t.Fatalf("unexpected escalations: %v", escalated)
	}
	completed := backend.getCompleted()
	if len(completed) != 1 || completed[0] != "wf-verification-revise-lease" {
		t.Fatalf("completed tokens = %v, want [wf-verification-revise-lease]", completed)
	}

	executeCalls := engine.snapshot()
	// Engine runs 2x: first attempt (bad code), then revision after
	// verification rejects. Revision context is embedded in the quest
	// spec, so both attempts go through Execute.
	if executeCalls != 2 {
		t.Fatalf("execute calls = %d, want 2", executeCalls)
	}

	codeReviewCalls, verificationCalls, verificationInputs := gates.snapshot()
	// Code review runs once (skipped on first attempt because verification
	// short-circuits, runs on second attempt after verification passes).
	if codeReviewCalls != 1 {
		t.Fatalf("code review calls = %d, want 1", codeReviewCalls)
	}
	// Verification runs 2x: fail on first attempt (short-circuit before
	// code_review), pass on second attempt (then code_review runs).
	if verificationCalls != 2 {
		t.Fatalf("verification calls = %d, want 2", verificationCalls)
	}
	if len(verificationInputs) < 2 || verificationInputs[0] != workspaceRoot {
		t.Fatalf("verification inputs = %v, want all roots = %s", verificationInputs, workspaceRoot)
	}

	progress := strings.Join(backend.getProgressMessages(), "\n")
	// in_progress appears once: the revision loop runs inside runWorkStage
	// without re-entering the state loop, so progress is reported once.
	if !strings.Contains(progress, "in_progress") {
		t.Fatalf("progress missing in_progress state: %s", progress)
	}
	if !strings.Contains(progress, "verified") {
		t.Fatalf("progress missing verified state: %s", progress)
	}
	if !strings.Contains(progress, "completed") {
		t.Fatalf("progress missing completed state: %s", progress)
	}
}

func TestWorkflowRunnerMarkdownOnlyVerificationFirstAttempt(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	seed := exec.Command(git, "-C", root, "init", "-q")
	if out, err := seed.CombinedOutput(); err != nil {
		t.Fatalf("init fixture: %v: %s", err, out)
	}
	t.Setenv("PATH", bin)
	fake := filepath.Join(bin, "fixture-engine")
	calls := filepath.Join(bin, "turns")
	executortest.WriteFakeEngine(t, fake, fmt.Sprintf(`#!/bin/sh
set -eu
printf 'turn\n' >> %q
if [ ! -f probe.md ]; then
    printf 'Expected Markdown\n' > probe.md
    %q add -- probe.md
    %q -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm 'write Markdown'
    printf 'committed\n'
else
    printf '%%s\n' '<weft-no-change>' '{"version":1,"reason":"Already committed","checks":[{"name":"probe.md","result":"present"}]}' '</weft-no-change>'
fi
`, calls, git, git))
	backend := newVerificationWorkflowBackend(json.RawMessage(`{"title":"Write probe.md"}`), "fixture-lease", "fixture-task", "completed")
	gates := newVerificationPipelineGateRunner(t, root)
	loop := coreworker.NewWorkerLoop(
		backend, backend, backend,
		func(string) (executor.RuntimeEngine, error) { return markdownFixtureEngine(fake), nil },
		&fixedWorkspaceProvisioner{root: root}, gates,
		coreworker.WorkerIdentity{WorkerID: "fixture-worker", Engines: []string{"test-engine"}, MaxParallel: 1, Version: "1.0.0"},
		1, 10*time.Millisecond, 50*time.Millisecond,
	)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	select {
	case <-backend.doneCh:
	case <-ctx.Done():
		t.Fatal("workflow did not report a terminal result")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var verifications []executor.GateEvaluationRecord
	for _, record := range backend.gateEvaluations {
		if record.GateName == "verification" {
			verifications = append(verifications, record)
		}
	}
	if len(verifications) != 1 || verifications[0].Attempt != 1 ||
		verifications[0].Outcome != "not_applicable" || verifications[0].Passed ||
		verifications[0].PolicyAction != "continue" {
		t.Fatalf("want one not-applicable evaluation on attempt 1, got %+v", verifications)
	}
	if completed := backend.getCompleted(); len(completed) != 1 || completed[0] != "fixture-lease" {
		t.Fatalf("expected a single completion, got %v", completed)
	}
	if got, err := os.ReadFile(calls); err != nil || string(got) != "turn\n" {
		t.Fatalf("expected one engine turn, got %q: %v", got, err)
	}
}

type markdownFixtureEngine string

func (path markdownFixtureEngine) Execute(ctx context.Context, _ executor.TaskLease, workspace *executor.Workspace) (gate.StageOutput, error) {
	cmd := exec.CommandContext(ctx, string(path))
	cmd.Dir = workspace.RootDir
	output, err := cmd.CombinedOutput()
	if err != nil {
		return gate.StageOutput{}, fmt.Errorf("fixture engine: %w: %s", err, output)
	}
	return gate.StageOutput{Data: string(output)}, nil
}
