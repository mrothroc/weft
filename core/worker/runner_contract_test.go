package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// Fixtures use actual temp workspace removal and the production runner/caller.
// A recorder adapter is separate so absence remains an observable capability.
type workflowContractTrace struct {
	mu  sync.Mutex
	ops []string
}

func (r *workflowContractTrace) add(op string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ops = append(r.ops, op)
}
func (r *workflowContractTrace) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ops)
}
func (r *workflowContractTrace) reports() []string {
	var out []string
	for _, op := range r.snapshot() {
		if op == "complete" || op == "fail" || op == "escalate" {
			out = append(out, op)
		}
	}
	return out
}
func (r *workflowContractTrace) wantReports(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(r.reports(), want) {
		t.Fatalf("reports=%v want=%v trace=%v", r.reports(), want, r.snapshot())
	}
}
func (r *workflowContractTrace) before(t *testing.T, a, b string) {
	t.Helper()
	ops := r.snapshot()
	ai, bi := slices.Index(ops, a), slices.Index(ops, b)
	if ai < 0 || bi < 0 || ai >= bi {
		t.Fatalf("want %s before %s: %v", a, b, ops)
	}
}

type workflowContractBackend struct {
	latch                *executor.TerminalOutcomeLatch
	trace                *workflowContractTrace
	records              []executor.GateEvaluationRecord
	events               []executor.EscalationEvent
	results              []executor.RunResult
	tokens               []string
	reasons              []string
	bounds               map[string]time.Duration
	reportErr            map[string]error
	auditErr             error
	auditCommits         bool
	progressErr          error
	after                func(string)
	committed            []string
	commitBeforeError    bool
	contextAfterCallback map[string]error
}

func (b *workflowContractBackend) AckTask(context.Context, string) error {
	b.trace.add("ack")
	return nil
}
func (b *workflowContractBackend) Progress(context.Context, string, int, string) error {
	return b.progressErr
}
func (b *workflowContractBackend) EnterWorkflowState(_ context.Context, _, _, to string) error {
	b.trace.add("enter:" + to)
	return nil
}
func (b *workflowContractBackend) submitted(ctx context.Context, kind, token string) error {
	b.latch = executor.TerminalOutcomeLatchFromContext(ctx)
	b.trace.add(kind)

	if b.reportErr[kind] == nil || b.commitBeforeError {
		b.committed = append(b.committed, kind)
	}
	b.tokens = append(b.tokens, token)
	if d, ok := ctx.Deadline(); ok {
		b.bounds[kind] = time.Until(d)
	}
	if b.after != nil {
		b.after(kind)
	}
	b.contextAfterCallback[kind] = ctx.Err()
	return b.reportErr[kind]
}
func (b *workflowContractBackend) Complete(ctx context.Context, token string, r executor.RunResult) error {
	b.results = append(b.results, r)
	return b.submitted(ctx, "complete", token)
}
func (b *workflowContractBackend) Fail(ctx context.Context, token, reason string) error {
	b.reasons = append(b.reasons, reason)
	return b.submitted(ctx, "fail", token)
}
func (b *workflowContractBackend) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	b.events = append(b.events, event)
	return b.submitted(ctx, "escalate", token)
}
func (b *workflowContractBackend) RecordGateEvaluation(_ context.Context, r executor.GateEvaluationRecord) error {
	b.trace.add("audit:" + r.Outcome)
	if b.auditErr == nil || b.auditCommits {
		b.records = append(b.records, r)
	}
	return b.auditErr
}

type workflowContractProvisioner struct {
	root         string
	trace        *workflowContractTrace
	opts         executor.ProvisionOpts
	err          error
	partial      bool
	afterCleanup func()
}

func (p *workflowContractProvisioner) Provision(_ context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	p.trace.add("provision")
	p.opts = opts
	if p.err != nil && !p.partial {
		return nil, p.err
	}
	if err := os.MkdirAll(p.root, 0700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(p.root, "evidence"), []byte("gate evidence"), 0600); err != nil {
		return nil, err
	}
	return &executor.Workspace{RootDir: p.root, TaskID: opts.TaskID, Mode: opts.Mode}, p.err
}
func (p *workflowContractProvisioner) Cleanup(_ context.Context, ws *executor.Workspace) error {
	p.trace.add("cleanup")
	if p.afterCleanup != nil {
		p.afterCleanup()
	}
	return os.RemoveAll(ws.RootDir)
}

type workflowContractManagedProvisioner struct{ *workflowContractProvisioner }

func (p workflowContractManagedProvisioner) RecordWorkspaceDisposition(_ context.Context, _ *executor.Workspace, value string) error {
	p.trace.add("disposition:" + value)
	return nil
}

type workflowContractStore struct {
	*cpMockCheckpointStore
	trace *workflowContractTrace
}

func (s *workflowContractStore) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	s.trace.add("save")
	return s.cpMockCheckpointStore.SaveCheckpoint(ctx, cp)
}
func (s *workflowContractStore) DeleteCheckpoint(ctx context.Context, id string) error {
	s.trace.add("delete")
	return s.cpMockCheckpointStore.DeleteCheckpoint(ctx, id)
}

type workflowContractEngine struct {
	trace *workflowContractTrace
	calls int
	specs [][]byte
	fn    func(context.Context, executor.TaskLease) (gate.StageOutput, error)
}

func (e *workflowContractEngine) Execute(ctx context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	e.trace.add("engine")
	e.specs = append(e.specs, slices.Clone([]byte(lease.TaskSpec)))
	if e.fn != nil {
		return e.fn(ctx, lease)
	}
	return gate.StageOutput{Data: "output"}, nil
}

type workflowContractGates struct {
	trace *workflowContractTrace
	calls int
	fn    func(context.Context, []string, int) (*gate.RunResult, error)
}

func (g *workflowContractGates) RunGates(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.calls++
	g.trace.add("gate")
	if g.fn != nil {
		return g.fn(ctx, names, g.calls)
	}
	return approveResult(names[0]), nil
}

type workflowContractFixture struct {
	t            *testing.T
	lease        *executor.TaskLease
	trace        *workflowContractTrace
	backend      *workflowContractBackend
	prov         *workflowContractProvisioner
	store        *workflowContractStore
	engine       *workflowContractEngine
	gates        *workflowContractGates
	factoryErr   error
	preallocated *executor.Workspace
}

func newWorkflowContractFixture(t *testing.T) *workflowContractFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	lease := terminalLease()
	trace := &workflowContractTrace{}
	prov := &workflowContractProvisioner{root: filepath.Join(t.TempDir(), "workspace"), trace: trace}
	store := &workflowContractStore{cpMockCheckpointStore: newCPMockCheckpointStore(), trace: trace}
	store.checkpoints[lease.TaskID] = func() *executor.GateCheckpoint {
		cp := terminalCheckpoint(lease.TaskID, lease.LeaseToken, prov.root)
		return &cp
	}()
	return &workflowContractFixture{t: t, lease: lease, trace: trace, backend: &workflowContractBackend{trace: trace, bounds: map[string]time.Duration{}, contextAfterCallback: map[string]error{}, reportErr: map[string]error{}}, prov: prov, store: store, engine: &workflowContractEngine{trace: trace}, gates: &workflowContractGates{trace: trace}}
}
func (f *workflowContractFixture) provider(managed bool) executor.Provisioner {
	if managed {
		return workflowContractManagedProvisioner{f.prov}
	}
	return f.prov
}
func (f *workflowContractFixture) factory(string) (executor.RuntimeEngine, error) {
	if f.factoryErr != nil {
		return nil, f.factoryErr
	}
	return f.engine, nil
}
func (f *workflowContractFixture) runner(managed bool, source executor.TaskSource) *WorkflowRunner {
	if source == nil {
		source = f.backend
	}
	r := NewWorkflowRunner(source, f.factory, f.provider(managed), f.gates)
	r.SetCheckpointStore(f.store)
	r.SetRetryPolicyProvider(NewFakeActionClassProvider())
	r.SetRetryWaitFunc(func(context.Context, time.Duration) error { return nil })
	return r
}
func (f *workflowContractFixture) loop(managed bool, source executor.TaskSource) *WorkerLoop {
	if source == nil {
		source = f.backend
	}
	provider := f.provider(managed)
	if managed {
		managedProvider := newGuardContractManagedProvider(f.t)
		if f.preallocated != nil {
			var err error
			managedProvider, err = managedProvider.ScopeManagedLease(executor.ProvisionOptsFromLease(*f.lease).Lease, time.Second, time.Now().UTC())
			if err != nil {
				f.t.Fatal(err)
			}
			f.preallocated, err = managedProvider.Provision(context.Background(), executor.ProvisionOptsFromLease(*f.lease))
			if err != nil {
				f.t.Fatal(err)
			}
		}
		provider = workflowContractScopedProvisioner{workflowContractManagedProvisioner: workflowContractManagedProvisioner{f.prov}, managed: managedProvider, preallocated: f.preallocated}
	}
	w := newTestWorkerLoop(nil, source, nil, f.factory, provider, f.gates, WorkerIdentity{WorkerID: "contract-worker"}, 1, 0, 0)
	w.SetCheckpointStore(f.store)
	w.leaser.(*fixtureRenewalLeaser).savedRun = f.lease.Run
	w.SetRetryPolicyProvider(NewFakeActionClassProvider())
	w.workflowRunner.SetRetryWaitFunc(func(context.Context, time.Duration) error { return nil })
	return w
}
func (f *workflowContractFixture) evidence(t *testing.T, workspace, checkpoint bool) {
	t.Helper()
	_, err := os.Stat(filepath.Join(f.prov.root, "evidence"))
	if workspace != (err == nil) {
		t.Fatalf("workspace kept=%v want=%v err=%v trace=%v", err == nil, workspace, err, f.trace.snapshot())
	}
	if (f.store.get(f.lease.TaskID) != nil) != checkpoint {
		t.Fatalf("checkpoint kept=%v want=%v trace=%v", f.store.get(f.lease.TaskID) != nil, checkpoint, f.trace.snapshot())
	}
}
func workflowContractUnavailable() error {
	return &gate.EvaluationError{Reason: "transport_failure", Class: gate.UnavailabilityUnavailable, Err: errors.New("offline")}
}
func workflowContractReject(name string) *gate.RunResult {
	return &gate.RunResult{Accepted: false, GateFamilyName: name, Violations: []gate.Violation{{Description: "rejection feedback"}}}
}
func workflowContractFailureProcess() string {
	return strings.Replace(terminalProcess, "terminal_kind: success", "terminal_kind: failure", 1)
}

func TestRunnerContract_Workflow_AcceptedCompletion(t *testing.T) {
	for _, managed := range []bool{false, true} {
		for _, deleteFails := range []bool{false, true} {
			t.Run(fmt.Sprintf("managed=%v/deleteFails=%v", managed, deleteFails), func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				if deleteFails {
					f.store.deleteErr = errors.New("delete refused")
				}
				if err := f.runner(managed, nil).RunWorkflow(context.Background(), f.lease); err != nil {
					t.Fatal(err)
				}
				f.trace.wantReports(t, "complete")
				f.trace.before(t, "audit:passed", "save")
				f.trace.before(t, "save", "complete")
				f.trace.before(t, "complete", "delete")
				kept := deleteFails
				f.evidence(t, kept, deleteFails)
				if !kept {
					f.trace.before(t, "delete", "cleanup")
				}
				if len(f.backend.records) != 1 || *f.backend.results[0].Completion.Revisions != 0 {
					t.Fatalf("records=%v results=%v", f.backend.records, f.backend.results)
				}
			})
		}
	}
}
func TestRunnerContract_Workflow_HandledFailure(t *testing.T) {
	for _, path := range []string{"declared", "timeout", "progress", "gate_error"} {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/refused=%v", path, refused), func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				switch path {
				case "declared":
					f.lease.Workflow.ProcessYAML = workflowContractFailureProcess()
				case "timeout":
					f.lease.Contract.ExecutionTimeout = time.Millisecond
					f.engine.fn = func(ctx context.Context, _ executor.TaskLease) (gate.StageOutput, error) {
						<-ctx.Done()
						return gate.StageOutput{}, ctx.Err()
					}
				case "progress":
					f.backend.progressErr = &progressMarker{outcome: "refused"}
				case "gate_error":
					f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) { return nil, malformedAuditError() }
				}
				cause := errors.New("fail refused")
				if refused {
					f.backend.reportErr["fail"] = cause
				}
				err := f.runner(false, nil).RunWorkflow(context.Background(), f.lease)
				if path == "gate_error" {
					if err == nil {
						t.Fatal("gate error accepted")
					}
					f.trace.wantReports(t)
					f.evidence(t, true, true)
					if len(f.backend.records) != 1 || f.backend.records[0].Outcome != "error" {
						t.Fatal(f.backend.records)
					}
					return
				}
				f.trace.wantReports(t, "fail")
				if path == "progress" {
					var progress *executor.ProgressReportError
					if !errors.As(err, &progress) || progress.Outcome != executor.ProgressReportRefused {
						t.Fatalf("progress cause/Outcome lost under terminal disposition: %T %v", err, err)
					}
				}
				if refused {
					assertTerminalError(t, err, "fail", cause)
					f.evidence(t, true, true)
				} else {
					if path == "timeout" {
						if !errors.Is(err, executor.ErrExecutionTimeout) {
							t.Fatal(err)
						}
					} else {
						assertHandled(t, err)
					}
					f.evidence(t, false, false)
				}
			})
		}
	}
}
func TestRunnerContract_Workflow_InfrastructureFailure(t *testing.T) {
	for _, path := range []string{"factory", "engine", "invalid_workflow", "provision", "partial_provision"} {
		for _, managed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/managed=%v", path, managed), func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				cause := errors.New("infrastructure failed")
				switch path {
				case "factory":
					f.factoryErr = cause
				case "engine":
					f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) { return gate.StageOutput{}, cause }
				case "invalid_workflow":
					f.lease.Workflow.ProcessYAML = "invalid: ["
				case "provision", "partial_provision":
					f.prov.err = cause
					f.prov.partial = path == "partial_provision"
				}
				err := f.runner(managed, nil).RunWorkflow(context.Background(), f.lease)
				if err == nil {
					t.Fatal("failure returned success")
				}
				want := []string{}
				if path == "partial_provision" {
					want = []string{"fail"}
				}
				f.trace.wantReports(t, want...)
				kept := path != "provision" && path != "partial_provision"
				checkpoint := path != "partial_provision"
				f.evidence(t, kept, checkpoint)
			})
		}
	}
}
func TestRunnerContract_Workflow_BudgetEscalation(t *testing.T) {
	for _, budget := range []int{-1, 0, 1, 2} {
		t.Run(fmt.Sprint(budget), func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.lease.Contract.RevisionBudget = budget
			f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
				return workflowContractReject(names[0]), nil
			}
			assertHandled(t, f.runner(false, nil).RunWorkflow(context.Background(), f.lease))
			f.trace.wantReports(t, "escalate")
			f.trace.before(t, "audit:rejected", "escalate")
			f.evidence(t, true, false)
			want := max(0, budget) + 1
			if f.engine.calls != want || f.backend.events[0].RevisionCount != max(0, budget) || len(f.backend.records) != want {
				t.Fatalf("engines=%d event=%+v audits=%v", f.engine.calls, f.backend.events, f.backend.records)
			}
		})
	}
}
func TestRunnerContract_Workflow_PolicyEscalation(t *testing.T) {
	for _, path := range []string{"human", "mixed_standalone", "mixed_managed", "weak", "state"} {
		t.Run(path, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.lease.Contract.RevisionBudget = 2
			f.gates.fn = func(_ context.Context, names []string, n int) (*gate.RunResult, error) {
				if n > 1 {
					return approveResult(names[0]), nil
				}
				r := workflowContractReject(names[0])
				if path == "human" {
					r.Annotations = []any{"HUMAN_DECISION"}
				}
				if strings.HasPrefix(path, "mixed") {
					r.Violations = append(r.Violations, gate.Violation{Description: "automatic correction"})
					r.Annotations = []any{"HUMAN_DECISION", "AUTO_FIX"}
				}
				if path == "state" {
					return approveResult(names[0]), nil
				}
				return r, nil
			}
			if path == "state" {
				f.lease.Workflow.ProcessYAML = strings.Replace(terminalProcess, "- {name: checked, terminal: true, terminal_kind: success}", "- {name: checked, escalation_handler: pause}\n - {name: finished, terminal: true, terminal_kind: success}", 1)
			}
			r := f.runner(false, nil)
			if path == "weak" {
				r.SetOmegaQuerier(runWorkStageOmegaQuerier{omega: 1, stable: true})
			}
			var err error
			if path == "mixed_managed" {
				err = f.loop(true, nil).runTask(context.Background(), f.lease)
			} else {
				err = r.RunWorkflow(context.Background(), f.lease)
			}
			assertHandled(t, err)
			f.trace.wantReports(t, "escalate")
			if f.engine.calls != 1 || len(f.backend.results) != 0 {
				t.Fatal("continued engine or completed after escalation")
			}
			f.evidence(t, true, false)
			wantCount := 0
			if len(f.backend.events) != 1 || f.backend.events[0].RevisionCount != wantCount {
				t.Fatalf("events=%+v", f.backend.events)
			}
		})
	}
}
func TestRunnerContract_Workflow_UnavailableEscalation(t *testing.T) {
	for _, policy := range []string{"", "pass", "fail"} {
		t.Run("policy="+policy, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			if policy != "" {
				f.lease.Workflow.ProcessYAML += "   on_unavailable: " + policy + "\n"
			}
			f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) {
				return nil, workflowContractUnavailable()
			}
			err := f.runner(false, nil).RunWorkflow(context.Background(), f.lease)
			switch policy {
			case "":
				assertHandled(t, err)
				f.trace.wantReports(t, "escalate")
				f.trace.before(t, "audit:unavailable", "escalate")
				f.evidence(t, true, false)
			case "pass":
				assertHandled(t, err)
				f.trace.wantReports(t, "escalate")
				f.trace.before(t, "audit:unavailable", "escalate")
				f.evidence(t, true, false)
			case "fail":
				if err == nil {
					t.Fatal("unavailable fail accepted")
				}
				f.trace.wantReports(t)
				f.evidence(t, true, true)
			}
			if len(f.backend.records) != 1 {
				t.Fatal(f.backend.records)
			}
			r := f.backend.records[0]
			if r.GateName != "inspect" || r.FromState != "working" || r.ToState != "checked" || r.Attempt != 1 {
				t.Fatalf("record=%+v", r)
			}
		})
	}
}
func TestRunnerContract_Workflow_UnconfirmedTerminal(t *testing.T) {
	for _, kind := range []string{"complete", "fail", "escalate"} {
		for _, uncertain := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/uncertain=%v", kind, uncertain), func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				f.backend.commitBeforeError = uncertain
				cause := errors.New("report refused")
				if uncertain {
					cause = errors.New("remote commit; acknowledgment lost")
				}
				f.backend.reportErr[kind] = cause
				switch kind {
				case "fail":
					f.lease.Workflow.ProcessYAML = workflowContractFailureProcess()
				case "escalate":
					f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) {
						return nil, workflowContractUnavailable()
					}
				}
				err := f.runner(true, nil).RunWorkflow(context.Background(), f.lease)
				assertTerminalError(t, err, kind, cause)
				if f.backend.latch == nil || f.backend.latch.Snapshot().Confirmed || f.backend.latch.Snapshot().Accepted {
					t.Fatal("refused provider reply confirmed terminal authority")
				}
				f.trace.wantReports(t, kind)
				f.evidence(t, true, true)
				wantCommitted := 0
				if uncertain {
					wantCommitted = 1
				}
				if len(f.backend.committed) != wantCommitted {
					t.Fatalf("remote committed=%v want count=%d", f.backend.committed, wantCommitted)
				}
				if f.engine.calls != 1 || f.store.deleteCount != 0 {
					t.Fatal("refusal continued")
				}
			})
		}
	}
}
func TestRunnerContract_Workflow_AuditRecovery(t *testing.T) {
	for _, outcome := range []string{"passed", "rejected", "error", "unavailable"} {
		for _, mode := range []string{"missing", "refused", "uncertain"} {
			t.Run(outcome+"/"+mode, func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				f.backend.auditErr = errors.New("audit refused")
				f.backend.auditCommits = mode == "uncertain"
				f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
					switch outcome {
					case "rejected":
						return workflowContractReject(names[0]), nil
					case "error":
						return nil, malformedAuditError()
					case "unavailable":
						return nil, workflowContractUnavailable()
					}
					return approveResult(names[0]), nil
				}
				var source executor.TaskSource = f.backend
				if mode == "missing" {
					source = withoutAudit{TaskSource: f.backend, WorkflowStateReporter: f.backend}
				}
				err := f.runner(false, source).RunWorkflow(context.Background(), f.lease)
				var recovery *executor.GateEvaluationRecoveryError
				if !errors.As(err, &recovery) {
					t.Fatal(err)
				}
				f.trace.wantReports(t)
				f.evidence(t, true, true)
				if f.engine.calls != 1 || f.gates.calls != 1 || f.store.saveCount != 0 || f.store.deleteCount != 0 {
					t.Fatalf("continued trace=%v", f.trace.snapshot())
				}
				if mode == "uncertain" && len(f.backend.records) != 1 {
					t.Fatal("uncertain commit not applied")
				}
			})
		}
	}
}
func TestRunnerContract_Workflow_PreconfirmationStop(t *testing.T) {
	for _, where := range []string{"engine", "gate"} {
		for _, loss := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/loss=%v", where, loss), func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				ctx, cancel := context.WithCancelCause(context.Background())
				defer cancel(nil)
				stop := func() {
					if loss {
						cancel(&executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}})
					} else {
						cancel(context.Canceled)
					}
				}
				if where == "engine" {
					f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) {
						stop()
						return gate.StageOutput{}, context.Canceled
					}
				} else {
					f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) { stop(); return nil, context.Canceled }
				}
				err := f.runner(false, nil).RunWorkflow(ctx, f.lease)
				if loss {
					if !errors.Is(err, executor.ErrLeaseLost) {
						t.Fatal(err)
					}
				} else if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				f.trace.wantReports(t)
				f.evidence(t, true, true)
			})
		}
	}
}
func TestRunnerContract_Workflow_ConfirmedThenLoss(t *testing.T) {
	for _, kind := range []string{"complete", "fail", "timeout", "budget", "human", "unavailable"} {
		t.Run(kind, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			report := kind
			switch kind {
			case "fail":
				f.lease.Workflow.ProcessYAML = workflowContractFailureProcess()
			case "timeout":
				report = "fail"
				f.lease.Contract.ExecutionTimeout = time.Millisecond
				f.engine.fn = func(ctx context.Context, _ executor.TaskLease) (gate.StageOutput, error) {
					<-ctx.Done()
					return gate.StageOutput{}, ctx.Err()
				}
			case "budget", "human":
				report = "escalate"
				f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
					result := workflowContractReject(names[0])
					if kind == "human" {
						result.Annotations = []any{"HUMAN_DECISION"}
					}
					return result, nil
				}
			case "unavailable":
				report = "escalate"
				f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) {
					return nil, workflowContractUnavailable()
				}
			}
			f.backend.after = func(string) {
				cancel(&executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}})
			}
			err := f.runner(true, nil).RunWorkflow(ctx, f.lease)
			if !errors.Is(context.Cause(ctx), executor.ErrLeaseLost) {
				t.Fatal("loss not applied")
			}
			if errors.Is(err, executor.ErrLeaseLost) {
				t.Fatal("late loss replaced confirmed outcome")
			}
			switch kind {
			case "complete":
				if err != nil {
					t.Fatal(err)
				}
			case "timeout":
				if !errors.Is(err, executor.ErrExecutionTimeout) {
					t.Fatal(err)
				}
			default:
				assertHandled(t, err)
			}
			f.trace.wantReports(t, report)
			f.evidence(t, true, true)
		})
	}
	t.Run("loss_before_confirmation", func(t *testing.T) {
		f := newWorkflowContractFixture(t)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) {
			cancel(&executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}})
			return gate.StageOutput{}, context.Canceled
		}
		err := f.runner(true, nil).RunWorkflow(ctx, f.lease)
		if !errors.Is(err, executor.ErrLeaseLost) {
			t.Fatal(err)
		}
		f.trace.wantReports(t)
		f.evidence(t, true, true)
	})

}
func TestRunnerContract_Workflow_ProvisioningProjection(t *testing.T) {
	f := newWorkflowContractFixture(t)
	f.lease.Contract = executor.TaskContract{WorkspaceMode: "tarball", RepoURL: "https://repo.example/source", Branch: "branch", WorkspaceURI: "https://workspace.example/archive", WorkspaceSHA256: "workspace-digest", PatchURI: "https://patch.example/diff", PatchSHA256: "patch-digest"}
	if err := f.runner(false, nil).RunWorkflow(context.Background(), f.lease); err != nil {
		t.Fatal(err)
	}
	want := executor.ProvisionOpts{RunID: f.lease.Run.RunID, Lease: executor.LeaseRef{Token: "token-a", Generation: "1"}, TaskID: "task-a", Mode: "tarball", RepoURL: "https://repo.example/source", Branch: "branch", WorkspaceURI: "https://workspace.example/archive", WorkspaceSHA256: "workspace-digest", PatchURI: "https://patch.example/diff", PatchSHA256: "patch-digest", Run: f.lease.Run}
	if !f.prov.opts.Equal(want) {
		t.Fatalf("opts=%+v want=%+v", f.prov.opts, want)
	}
}
func TestRunnerContract_Workflow_ReportContexts(t *testing.T) {
	// Half the drain budget keeps the caller bound shorter; ~0.5s alone at load ~86 showed readiness/result-capture Git calls made 1s too tight.
	shortDeadline := executor.TerminalDrainBudget / 2
	if shortDeadline <= 0 || shortDeadline >= executor.TerminalDrainBudget {
		t.Fatalf("shortDeadline=%v must be positive and shorter than TerminalDrainBudget=%v", shortDeadline, executor.TerminalDrainBudget)
	}
	for _, mode := range []string{"standalone_complete", "standalone_escalate", "standalone_failure", "standalone_partial_provision", "standalone_budget", "standalone_human", "standalone_refused_complete", "managed", "short_deadline", "cancel_before_preparation", "shutdown_after_preparation"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			ctx := context.Background()
			kind := "complete"
			if mode == "standalone_escalate" {
				kind = "escalate"
				f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) {
					return nil, workflowContractUnavailable()
				}
			}

			switch mode {
			case "standalone_failure":
				kind = "fail"
				f.lease.Workflow.ProcessYAML = workflowContractFailureProcess()
			case "standalone_partial_provision":
				kind = "fail"
				f.prov.err = errors.New("partial provision failed")
				f.prov.partial = true
			case "standalone_budget", "standalone_human":
				kind = "escalate"
				f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
					r := workflowContractReject(names[0])
					if mode == "standalone_human" {
						r.Annotations = []any{"HUMAN_DECISION"}
					}
					return r, nil
				}
			case "standalone_refused_complete":
				f.backend.reportErr["complete"] = errors.New("complete refused")
			}
			// Fixture Git setup/allocation is outside this report-context deadline.
			if mode == "short_deadline" {
				f.preallocated = &executor.Workspace{}
			}
			var loop *WorkerLoop
			if !strings.HasPrefix(mode, "standalone") {
				loop = f.loop(true, nil)
			}
			if mode == "short_deadline" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, shortDeadline)
				defer cancel()
			}
			if mode == "cancel_before_preparation" || mode == "shutdown_after_preparation" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
				if mode == "cancel_before_preparation" {
					cancel()
				} else {
					f.backend.after = func(string) { cancel() }
				}
			}
			var err error
			if strings.HasPrefix(mode, "standalone") {
				err = f.runner(false, nil).RunWorkflow(ctx, f.lease)
			} else {
				err = loop.runTask(ctx, f.lease)
			}
			if mode == "cancel_before_preparation" {
				if err == nil {
					t.Fatal("cancelled preparation accepted")
				}
				f.trace.wantReports(t)
				return
			}
			if mode == "standalone_refused_complete" {
				assertTerminalError(t, err, "complete", f.backend.reportErr["complete"])
				f.evidence(t, true, true)
			} else if kind == "escalate" || kind == "fail" {
				assertHandled(t, err)
			} else if err != nil {
				t.Fatal(err)
			}
			f.trace.wantReports(t, kind)
			if mode == "shutdown_after_preparation" && f.backend.contextAfterCallback[kind] != nil {
				t.Fatal("prepared report inherited shutdown cancellation", f.backend.contextAfterCallback[kind])
			}
			bound, present := f.backend.bounds[kind]
			{
				limit := executor.TerminalDrainBudget
				if mode == "short_deadline" {
					limit = shortDeadline
				}
				if !present || bound <= 0 || bound > limit {
					t.Fatalf("bound=%v present=%v limit=%v", bound, present, limit)
				}
			}
		})
	}
}
func TestRunnerContract_Workflow_AuditOrdering(t *testing.T) {
	for _, outcome := range []string{"passed", "rejected", "error", "unavailable"} {
		t.Run(outcome, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
				switch outcome {
				case "rejected":
					return workflowContractReject(names[0]), nil
				case "error":
					return nil, malformedAuditError()
				case "unavailable":
					return nil, workflowContractUnavailable()
				}
				return approveResult(names[0]), nil
			}
			err := f.loop(false, nil).runTask(context.Background(), f.lease)
			if outcome == "passed" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				assertHandled(t, err)
			}
			kind := "escalate"
			switch outcome {
			case "passed":
				kind = "complete"
				f.trace.before(t, "audit:passed", "save")
			case "error":
				kind = "fail"
			}
			f.trace.before(t, "audit:"+outcome, kind)
			r := f.backend.records[0]
			if r.GateName != "inspect" || r.Attempt != 1 || r.FromState != "working" || r.ToState != "checked" {
				t.Fatalf("record=%+v", r)
			}
		})
	}
}

const workflowContractTwoStages = `process: {name: two-stages}
initial: first
states:
 - {name: first, executor_action: execute}
 - {name: second, executor_action: execute}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: first, to: [second]}
 - {from: second, to: [done]}
gate_bindings:
 - transition: {from: first, to: second}
   gate: first-check
 - transition: {from: second, to: done}
   gate: second-check
`

func TestRunnerContract_Workflow_RetryAndRevisionCounts(t *testing.T) {
	t.Run("lease_wide_budget", func(t *testing.T) {
		f := newWorkflowContractFixture(t)
		f.lease.Workflow.ProcessYAML = workflowContractTwoStages
		f.lease.Contract.RevisionBudget = 1
		f.gates.fn = func(_ context.Context, names []string, n int) (*gate.RunResult, error) {
			if n%2 == 1 {
				return workflowContractReject(names[0]), nil
			}
			return approveResult(names[0]), nil
		}
		assertHandled(t, f.runner(false, nil).RunWorkflow(context.Background(), f.lease))
		f.trace.wantReports(t, "escalate")
		if f.engine.calls != 3 || len(f.backend.events) != 1 || f.backend.events[0].RevisionCount != 1 {
			t.Fatalf("calls=%d events=%+v", f.engine.calls, f.backend.events)
		}
		if !strings.Contains(string(f.engine.specs[1]), "rejection feedback") {
			t.Fatal("work rejection findings missing")
		}
	})
	t.Run("forward_stages_free", func(t *testing.T) {
		f := newWorkflowContractFixture(t)
		f.lease.Workflow.ProcessYAML = workflowContractTwoStages
		if err := f.runner(false, nil).RunWorkflow(context.Background(), f.lease); err != nil {
			t.Fatal(err)
		}
		if f.engine.calls != 2 || *f.backend.results[0].Completion.Revisions != 0 {
			t.Fatal(f.backend.results)
		}
	})
	t.Run("gate_retry_free", func(t *testing.T) {
		f := newWorkflowContractFixture(t)
		f.gates.fn = func(_ context.Context, names []string, n int) (*gate.RunResult, error) {
			if n == 1 {
				return nil, context.DeadlineExceeded
			}
			return approveResult(names[0]), nil
		}
		if err := f.runner(false, nil).RunWorkflow(context.Background(), f.lease); err != nil {
			t.Fatal(err)
		}
		if f.engine.calls != 1 || f.gates.calls != 2 || *f.backend.results[0].Completion.Revisions != 0 {
			t.Fatal(f.backend.results)
		}
	})
}
func TestRunnerContract_Workflow_AutoGateRewind(t *testing.T) {
	f := newWorkflowContractFixture(t)
	f.lease.Workflow.ProcessYAML = workflowContractAutoRewind
	f.lease.Contract.RevisionBudget = 1
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) {
		if f.engine.calls == 4 {
			cancel()
			return gate.StageOutput{}, context.Canceled
		}
		return gate.StageOutput{Data: "output"}, nil
	}
	f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
		if names[0] == "revision-check" {
			return approveResult(names[0]), nil
		}
		return workflowContractReject(names[0]), nil
	}
	err := f.runner(false, nil).RunWorkflow(ctx, f.lease)
	assertHandled(t, err)
	f.trace.wantReports(t, "escalate")
	f.evidence(t, true, false)
	if f.engine.calls != 2 || f.gates.calls != 3 || len(f.backend.records) != 3 {
		t.Fatalf("engines=%d gates=%d records=%v", f.engine.calls, f.gates.calls, f.backend.records)
	}
	for _, spec := range f.engine.specs[1:] {
		if !strings.Contains(string(spec), "rejection feedback") {
			t.Fatal("auto rewind omitted findings")
		}
	}
}
func TestRunnerContract_Worker_RunTaskFallback(t *testing.T) {
	for _, path := range []string{"workflow_error", "factory_error", "gate_error", "audit_recovery", "refused_complete", "budget", "timeout", "loss"} {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/refused=%v", path, refused), func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				switch path {
				case "workflow_error":
					f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) {
						return gate.StageOutput{}, errors.New("engine failed")
					}
				case "factory_error":
					f.lease.Workflow = nil
					f.factoryErr = errors.New("factory failed")
				case "gate_error":
					f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) { return nil, malformedAuditError() }
				case "audit_recovery":
					f.backend.auditErr = errors.New("audit refused")
				case "refused_complete":
					f.backend.reportErr["complete"] = errors.New("complete refused")
				case "budget":
					f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
						return workflowContractReject(names[0]), nil
					}
				case "timeout":
					f.lease.Contract.ExecutionTimeout = time.Millisecond
					f.engine.fn = func(ctx context.Context, _ executor.TaskLease) (gate.StageOutput, error) {
						<-ctx.Done()
						return gate.StageOutput{}, ctx.Err()
					}
				case "loss":
					f.engine.fn = func(ctx context.Context, _ executor.TaskLease) (gate.StageOutput, error) {
						h := ctx.Value(leaseHandleKey{}).(*LeaseHandle)
						h.Lose(executor.LeaseLossExpired, errors.New("lease expired"))
						return gate.StageOutput{}, h.LossError()
					}
				}
				cause := errors.New("fallback refused")
				if refused {
					f.backend.reportErr["fail"] = cause
				}
				err := f.loop(true, nil).runTask(context.Background(), f.lease)
				switch path {
				case "workflow_error", "factory_error", "gate_error":
					f.trace.wantReports(t, "fail")
					if path == "workflow_error" && (len(f.backend.reasons) != 1 || !strings.Contains(f.backend.reasons[0], "engine failed")) {
						t.Fatalf("workflow fallback lost engine cause: %v", f.backend.reasons)
					}
					if refused {
						assertTerminalError(t, err, "fail", cause)
						f.evidence(t, path != "factory_error", true)
					} else {
						assertHandled(t, err)
						f.evidence(t, false, false)
					}
					bound := f.backend.bounds["fail"]
					if bound <= 0 || bound > executor.TerminalDrainBudget {
						t.Fatalf("fallback bound=%v", bound)
					}
				case "audit_recovery":
					var recovery *executor.GateEvaluationRecoveryError
					if !errors.As(err, &recovery) {
						t.Fatal(err)
					}
					f.trace.wantReports(t)
					f.evidence(t, true, true)
				case "refused_complete":
					assertTerminalError(t, err, "complete", f.backend.reportErr["complete"])
					f.trace.wantReports(t, "complete")
					f.evidence(t, true, true)
				case "budget":
					assertHandled(t, err)
					f.trace.wantReports(t, "escalate")
					f.evidence(t, true, false)
				case "timeout":
					f.trace.wantReports(t, "fail")
					if refused {
						assertTerminalError(t, err, "fail", cause)
						f.evidence(t, true, true)
					} else if !errors.Is(err, executor.ErrExecutionTimeout) {
						t.Fatal(err)
					}
				case "loss":
					if !errors.Is(err, executor.ErrLeaseLost) {
						t.Fatal(err)
					}
					f.trace.wantReports(t)
					f.evidence(t, true, true)
				}
			})
		}
	}
	t.Run("legacy_refused_fallback_preserves_workspace", func(t *testing.T) {
		f := newWorkflowContractFixture(t)
		f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) { return nil, malformedAuditError() }
		cause := errors.New("fallback refused")
		f.backend.reportErr["fail"] = cause
		err := f.loop(false, nil).runTask(context.Background(), f.lease)
		assertTerminalError(t, err, "fail", cause)
		f.trace.wantReports(t, "fail")
		if slices.Contains(f.trace.snapshot(), "cleanup") {
			t.Fatal("refused fallback cleaned workspace")
		}
		f.evidence(t, true, true)
	})
}
func TestRunnerContract_Worker_RunTaskRunnerParity(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		for _, path := range []string{"complete", "budget", "unavailable", "late_loss"} {
			t.Run(fmt.Sprintf("workflow=%v/%s", workflow, path), func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				if !workflow {
					f.lease.Workflow = nil
				}
				switch path {
				case "budget":
					f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
						return workflowContractReject(names[0]), nil
					}
				case "unavailable":
					f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) {
						return nil, workflowContractUnavailable()
					}
				}
				ctx, cancel := context.WithCancelCause(context.Background())
				defer cancel(nil)
				if path == "late_loss" {
					f.backend.after = func(string) {
						cancel(&executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}})
					}
				}
				err := f.loop(true, nil).runTask(ctx, f.lease)
				if path == "late_loss" && !errors.Is(context.Cause(ctx), executor.ErrLeaseLost) {
					t.Fatal("late loss was not applied")
				}
				if path == "complete" || path == "late_loss" {
					if err != nil {
						t.Fatal(err)
					}
					f.trace.wantReports(t, "complete")
					f.evidence(t, false, false)
				} else {
					assertHandled(t, err)
					f.trace.wantReports(t, "escalate")
					f.evidence(t, true, false)
				}
				if f.prov.opts.Lease.Token != f.lease.LeaseToken || f.prov.opts.Lease.Generation != "1" {
					t.Fatal(f.prov.opts)
				}
			})
		}
	}
}
func TestRunnerContract_Worker_StartupCheckpointRecovery(t *testing.T) {
	t.Run("same_saved_token_replay_then_accept", func(t *testing.T) {
		f := newWorkflowContractFixture(t)
		if _, err := f.prov.Provision(context.Background(), executor.ProvisionOpts{}); err != nil {
			t.Fatal(err)
		}
		cp := terminalCheckpoint(f.lease.TaskID, f.lease.LeaseToken, f.prov.root)
		cp.RetryCount = 7
		f.store.checkpoints[f.lease.TaskID] = &cp
		cause := errors.New("complete refused")
		f.backend.reportErr["complete"] = cause
		w := f.loop(false, nil)
		err := w.processCheckpoint(context.Background(), &cp)
		assertTerminalError(t, err, "complete", cause)
		f.evidence(t, true, true)
		if f.store.get(f.lease.TaskID).RetryCount != 7 {
			t.Fatal("retry metadata changed")
		}
		delete(f.backend.reportErr, "complete")
		if err := f.loop(false, nil).processCheckpoint(context.Background(), f.store.get(f.lease.TaskID)); err != nil {
			t.Fatal(err)
		}
		f.trace.wantReports(t, "complete", "complete")
		if !slices.Equal(f.backend.tokens, []string{"token-a", "token-a"}) || f.engine.calls != 0 || f.gates.calls != 1 {
			t.Fatalf("tokens=%v engines=%d", f.backend.tokens, f.engine.calls)
		}
		f.evidence(t, true, false)
	})
	t.Run("accepted_delete_failure_replays", func(t *testing.T) {
		f := newWorkflowContractFixture(t)
		if _, err := f.prov.Provision(context.Background(), executor.ProvisionOpts{}); err != nil {
			t.Fatal(err)
		}
		cp := terminalCheckpoint(f.lease.TaskID, f.lease.LeaseToken, f.prov.root)
		f.store.checkpoints[f.lease.TaskID] = &cp
		f.store.deleteErr = errors.New("delete refused")
		for i := 0; i < 2; i++ {
			if err := f.loop(false, nil).processCheckpoint(context.Background(), f.store.get(f.lease.TaskID)); err != nil {
				t.Fatal(err)
			}
		}
		f.trace.wantReports(t, "complete", "complete")
		f.evidence(t, true, true)
		if f.engine.calls != 0 {
			t.Fatal("resume executed engine")
		}
	})
	// A zero-expiry checkpoint without a complete acquisition cannot be bound,
	// so it is neither reported nor pruned: the row is retained and startup
	// stops on the run admission refusal.
	t.Run("zero_expiry_malformed_retained_unbound", func(t *testing.T) {
		f := newWorkflowContractFixture(t)
		cp := executor.GateCheckpoint{TaskID: f.lease.TaskID, LeaseToken: f.lease.LeaseToken}
		f.store.checkpoints[f.lease.TaskID] = &cp
		f.backend.reportErr["escalate"] = errors.New("prune escalation refused")
		err := f.loop(false, nil).processCheckpoint(context.Background(), f.store.get(f.lease.TaskID))
		var admission *RunAdmissionError
		if !errors.As(err, &admission) {
			t.Fatalf("unbound malformed checkpoint = %v, want run admission refusal", err)
		}
		f.trace.wantReports(t)
		if len(f.backend.events) != 0 || f.store.get(f.lease.TaskID) == nil {
			t.Fatalf("event=%+v retained=%v", f.backend.events, f.store.get(f.lease.TaskID) != nil)
		}
	})
}

// Scope a distinct provider to exercise the production managed fallback owner.
// The marker is accurate: this fixture really removes its temporary root.
type workflowContractScopedProvisioner struct {
	workflowContractManagedProvisioner
	ref          executor.LeaseRef
	managed      executor.LeaseWorkspaceProvisioner
	preallocated *executor.Workspace
}

func (p workflowContractScopedProvisioner) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	p.ref = ref
	var err error
	p.managed, err = p.managed.ScopeManagedLease(ref, cadence, anchor)
	return p, err
}
func (p workflowContractScopedProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	if opts.Lease != p.ref {
		return nil, errors.New("foreign acquisition")
	}
	if p.err != nil && !p.partial {
		return p.workflowContractManagedProvisioner.Provision(ctx, opts)
	}
	ws, err := p.preallocated, error(nil)
	if ws == nil {
		ws, err = p.managed.Provision(ctx, opts)
	}
	if err != nil {
		return ws, err
	}
	p.root = ws.RootDir
	_, err = p.workflowContractManagedProvisioner.Provision(ctx, opts)
	return ws, err
}
func (workflowContractScopedProvisioner) VerifiesTeardown() {}
func (p workflowContractScopedProvisioner) RecordWorkspaceRenewal(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef, now time.Time) error {
	if ref != p.ref {
		return errors.New("foreign renewal")
	}
	return p.managed.RecordWorkspaceRenewal(ctx, ws, ref, now)
}

func (p workflowContractScopedProvisioner) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	p.trace.add("cleanup")
	if p.afterCleanup != nil {
		p.afterCleanup()
	}
	return p.managed.Cleanup(ctx, ws)
}
func (p workflowContractScopedProvisioner) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	p.trace.add("disposition:" + value)
	return p.managed.RecordWorkspaceDisposition(ctx, ws, value)
}

const workflowContractAutoRewind = `process: {name: automatic}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: revising, executor_action: execute}
 - {name: bridge}
 - {name: inspect}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [bridge]}
 - {from: bridge, to: [inspect]}
 - {from: revising, to: [inspect]}
 - {from: inspect, to: [done, revising]}
gate_bindings:
 - transition: {from: revising, to: inspect}
   gate: revision-check
 - transition: {from: inspect, to: done}
   gate: remote_check
   auto: true
`
