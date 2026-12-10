package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

// The trace distinguishes attempted reports, audit acknowledgments and cleanup.
// Its provisioner removes a real temporary sentinel rather than hiding cleanup.
type runnerContractTrace struct {
	mu  sync.Mutex
	ops []string
}

func (r *runnerContractTrace) add(op string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ops = append(r.ops, op)
}
func (r *runnerContractTrace) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ops)
}
func (r *runnerContractTrace) reports() []string {
	var out []string
	for _, op := range r.snapshot() {
		if op == "complete" || op == "fail" || op == "escalate" {
			out = append(out, op)
		}
	}
	return out
}
func (r *runnerContractTrace) wantReports(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(r.reports(), want) {
		t.Fatalf("reports=%v want=%v; trace=%v", r.reports(), want, r.snapshot())
	}
}
func (r *runnerContractTrace) before(t *testing.T, a, b string) {
	t.Helper()
	ops := r.snapshot()
	ai, bi := slices.Index(ops, a), slices.Index(ops, b)
	if ai < 0 || bi < 0 || ai >= bi {
		t.Fatalf("want %s before %s: %v", a, b, ops)
	}
}

type runnerContractSource struct {
	stubTaskSource
	trace                *runnerContractTrace
	records              []GateEvaluationRecord
	auditErr             error
	auditCommits         bool
	after                func(string)
	bounds               map[string]time.Duration
	committed            []string
	commitBeforeError    bool
	contextAfterCallback map[string]error
}

func (s *runnerContractSource) AckTask(ctx context.Context, token string) error {
	s.trace.add("ack")
	return s.stubTaskSource.AckTask(ctx, token)
}
func (s *runnerContractSource) submitted(ctx context.Context, kind string) {
	s.trace.add(kind)
	var reportErr error
	switch kind {
	case "complete":
		reportErr = s.completeErr
	case "fail":
		reportErr = s.failErr
	case "escalate":
		reportErr = s.escalateErr
	}
	if reportErr == nil || s.commitBeforeError {
		s.committed = append(s.committed, kind)
	}
	if d, ok := ctx.Deadline(); ok {
		s.bounds[kind] = time.Until(d)
	}
	if s.after != nil {
		s.after(kind)
	}
	s.contextAfterCallback[kind] = ctx.Err()
}
func (s *runnerContractSource) Complete(ctx context.Context, token string, result RunResult) error {
	s.submitted(ctx, "complete")
	return s.stubTaskSource.Complete(ctx, token, result)
}
func (s *runnerContractSource) Fail(ctx context.Context, token, reason string) error {
	s.submitted(ctx, "fail")
	return s.stubTaskSource.Fail(ctx, token, reason)
}
func (s *runnerContractSource) Escalate(ctx context.Context, token string, event EscalationEvent) error {
	s.submitted(ctx, "escalate")
	return s.stubTaskSource.Escalate(ctx, token, event)
}
func (s *runnerContractSource) RecordGateEvaluation(_ context.Context, r GateEvaluationRecord) error {
	s.trace.add("audit:" + r.Outcome)
	if s.auditErr == nil || s.auditCommits {
		s.records = append(s.records, r)
	}
	return s.auditErr
}

type runnerContractProvisioner struct {
	root         string
	trace        *runnerContractTrace
	opts         ProvisionOpts
	err          error
	partial      bool
	afterCleanup func()
}

func (p *runnerContractProvisioner) Provision(_ context.Context, opts ProvisionOpts) (*Workspace, error) {
	p.trace.add("provision")
	p.opts = opts
	if p.err != nil && !p.partial {
		return nil, p.err
	}
	if err := os.MkdirAll(p.root, 0700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(p.root, "evidence"), []byte("retained evidence"), 0600); err != nil {
		return nil, err
	}
	return &Workspace{RootDir: p.root, TaskID: opts.TaskID, Mode: opts.Mode}, p.err
}
func (p *runnerContractProvisioner) Cleanup(_ context.Context, ws *Workspace) error {
	p.trace.add("cleanup")
	if p.afterCleanup != nil {
		p.afterCleanup()
	}
	return os.RemoveAll(ws.RootDir)
}

type runnerContractManagedProvisioner struct{ *runnerContractProvisioner }

func (p runnerContractManagedProvisioner) RecordWorkspaceDisposition(_ context.Context, _ *Workspace, value string) error {
	p.trace.add("disposition:" + value)
	return nil
}

type runnerContractStore struct {
	*mockCheckpointStore
	trace *runnerContractTrace
}

func (s *runnerContractStore) SaveCheckpoint(ctx context.Context, cp GateCheckpoint) error {
	s.trace.add("save")
	return s.mockCheckpointStore.SaveCheckpoint(ctx, cp)
}
func (s *runnerContractStore) DeleteCheckpoint(ctx context.Context, id string) error {
	s.trace.add("delete")
	return s.mockCheckpointStore.DeleteCheckpoint(ctx, id)
}

type runnerContractEngine struct {
	trace *runnerContractTrace
	calls int
	fn    func(context.Context, TaskLease) (gate.StageOutput, error)
}

func (e *runnerContractEngine) Execute(ctx context.Context, lease TaskLease, _ *Workspace) (gate.StageOutput, error) {
	e.calls++
	e.trace.add("engine")
	if e.fn != nil {
		return e.fn(ctx, lease)
	}
	return gate.StageOutput{Data: "output"}, nil
}

type runnerContractGates struct {
	trace *runnerContractTrace
	calls int
	fn    func(context.Context, int) (*gate.RunResult, error)
}

func (g *runnerContractGates) RunGates(ctx context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.calls++
	g.trace.add("gate")
	if g.fn != nil {
		return g.fn(ctx, g.calls)
	}
	return &gate.RunResult{Accepted: true}, nil
}

type runnerContractFixture struct {
	lease  TaskLease
	trace  *runnerContractTrace
	source *runnerContractSource
	prov   *runnerContractProvisioner
	store  *runnerContractStore
	engine *runnerContractEngine
	gates  *runnerContractGates
}

func newRunnerContractFixture(t *testing.T) *runnerContractFixture {
	t.Helper()
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	trace := &runnerContractTrace{}
	lease := newTestLease()
	lease.LeaseGeneration = "generation"
	store := &runnerContractStore{mockCheckpointStore: newMockCheckpointStore(), trace: trace}
	store.checkpoints[lease.TaskID] = &GateCheckpoint{TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, ExpiresAt: time.Now().Add(time.Hour)}
	return &runnerContractFixture{lease: lease, trace: trace, source: &runnerContractSource{trace: trace, bounds: map[string]time.Duration{}, contextAfterCallback: map[string]error{}}, prov: &runnerContractProvisioner{root: filepath.Join(t.TempDir(), "workspace"), trace: trace}, store: store, engine: &runnerContractEngine{trace: trace}, gates: &runnerContractGates{trace: trace}}
}
func (f *runnerContractFixture) runtime(managed bool, source TaskSource) *RunnerRuntime {
	var p Provisioner = f.prov
	if managed {
		p = runnerContractManagedProvisioner{f.prov}
	}
	if source == nil {
		source = f.source
	}
	r := NewRunnerRuntime(f.lease, p, f.engine, f.gates, source)
	r.SetCheckpointStore(f.store)
	r.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
	return r
}
func (f *runnerContractFixture) evidence(t *testing.T, workspace, checkpoint bool) {
	t.Helper()
	_, err := os.Stat(filepath.Join(f.prov.root, "evidence"))
	if workspace != (err == nil) {
		t.Fatalf("workspace kept=%v want=%v err=%v trace=%v", err == nil, workspace, err, f.trace.snapshot())
	}
	if (f.store.get(f.lease.TaskID) != nil) != checkpoint {
		t.Fatalf("checkpoint kept=%v want=%v trace=%v", f.store.get(f.lease.TaskID) != nil, checkpoint, f.trace.snapshot())
	}
}
func runnerContractHandled(t *testing.T, err error) {
	t.Helper()
	var h *HandledRunError
	if !errors.As(err, &h) {
		t.Fatalf("want handled outcome: %T %v", err, err)
	}
}
func runnerContractUnavailable() error {
	return &gate.EvaluationError{Reason: "transport_failure", Class: gate.UnavailabilityUnavailable, Err: errors.New("offline")}
}
func runnerContractReject() *gate.RunResult {
	return &gate.RunResult{Accepted: false, GateFamilyName: "quality", Violations: []gate.Violation{{Description: "revise output"}}}
}

func TestRunnerContract_Runtime_AcceptedCompletion(t *testing.T) {
	for _, managed := range []bool{false, true} {
		for _, deleteFails := range []bool{false, true} {
			t.Run(fmt.Sprintf("managed=%v/deleteFails=%v", managed, deleteFails), func(t *testing.T) {
				f := newRunnerContractFixture(t)
				if deleteFails {
					f.store.deleteErr = errors.New("delete refused")
				}
				if err := f.runtime(managed, nil).Run(context.Background()); err != nil {
					t.Fatal(err)
				}
				f.trace.wantReports(t, "complete")
				f.trace.before(t, "save", "complete")
				f.trace.before(t, "complete", "delete")
				kept := deleteFails
				f.evidence(t, kept, deleteFails)
				if !kept {
					f.trace.before(t, "delete", "cleanup")
				}
				if len(f.source.records) != 1 || f.source.records[0].Outcome != GateEvaluationOutcomePassed || f.source.lastResult.RevisionCount != 0 {
					t.Fatalf("result=%+v audits=%v", f.source.lastResult, f.source.records)
				}
			})
		}
	}
}
func TestRunnerContract_Runtime_HandledFailure(t *testing.T) {
	for _, path := range []string{"timeout", "progress", "gate_error"} {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/refused=%v", path, refused), func(t *testing.T) {
				f := newRunnerContractFixture(t)
				switch path {
				case "timeout":
					f.lease.Contract.ExecutionTimeout = time.Millisecond
					f.engine.fn = func(ctx context.Context, _ TaskLease) (gate.StageOutput, error) {
						<-ctx.Done()
						return gate.StageOutput{}, ctx.Err()
					}
				case "progress":
					f.source.progressErr = errors.New("progress refused")
					f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return runnerContractReject(), nil }
				case "gate_error":
					f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return nil, errors.New("malformed evidence") }
				}
				cause := errors.New("fail refused")
				if refused {
					f.source.failErr = cause
				}
				err := f.runtime(false, nil).Run(context.Background())
				f.trace.wantReports(t, "fail")
				if refused {
					var report *TerminalReportError
					if !errors.As(err, &report) || !errors.Is(err, cause) {
						t.Fatal(err)
					}
					f.evidence(t, true, true)
				} else {
					if path == "timeout" {
						if !errors.Is(err, ErrExecutionTimeout) {
							t.Fatal(err)
						}
					} else {
						runnerContractHandled(t, err)
					}
					f.evidence(t, false, false)
					f.trace.before(t, "fail", "delete")
					f.trace.before(t, "delete", "cleanup")
				}
				if path == "gate_error" {
					f.trace.before(t, "audit:error", "fail")
				}
			})
		}
	}
}
func TestRunnerContract_Runtime_InfrastructureFailure(t *testing.T) {
	for _, path := range []string{"ack", "provision", "partial_provision", "engine"} {
		for _, refused := range []string{"", "fail", "escalate"} {
			t.Run(path+"/refused="+refused, func(t *testing.T) {
				f := newRunnerContractFixture(t)
				cause := errors.New("infrastructure failed")
				switch path {
				case "ack":
					f.source.ackErr = cause
				case "provision", "partial_provision":
					f.prov.err = cause
					f.prov.partial = path == "partial_provision"
				case "engine":
					f.engine.fn = func(context.Context, TaskLease) (gate.StageOutput, error) { return gate.StageOutput{}, cause }
				}
				refusal := errors.New("terminal refused")
				if refused == "fail" {
					f.source.failErr = refusal
				}
				if refused == "escalate" {
					f.source.escalateErr = refusal
				}
				err := f.runtime(false, nil).Run(context.Background())
				want := []string{"fail"}
				if refused == "fail" {
					want = want[:1]
				}
				f.trace.wantReports(t, want...)
				if refused == "fail" {
					var report *TerminalReportError
					if !errors.As(err, &report) || string(report.Report) != refused || !errors.Is(err, refusal) {
						t.Fatal(err)
					}
					f.evidence(t, path == "engine" || path == "partial_provision", true)
				} else {
					runnerContractHandled(t, err)
					f.evidence(t, false, false)
					if path == "engine" || path == "partial_provision" {
						f.trace.before(t, "fail", "cleanup")
					}
				}
			})
		}
	}
}
func TestRunnerContract_Runtime_BudgetEscalation(t *testing.T) {
	for _, budget := range []int{-1, 0, 1, 2} {
		t.Run(fmt.Sprint(budget), func(t *testing.T) {
			f := newRunnerContractFixture(t)
			f.lease.Contract.RevisionBudget = budget
			f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return runnerContractReject(), nil }
			r := f.runtime(false, nil)
			runnerContractHandled(t, r.Run(context.Background()))
			f.trace.wantReports(t, "escalate")
			f.evidence(t, true, false)
			want := max(0, budget) + 1
			if f.engine.calls != want || f.source.lastEscalation.RevisionCount != max(0, budget) {
				t.Fatalf("engines=%d revisions=%d want=%d", f.engine.calls, f.source.lastEscalation.RevisionCount, want)
			}
			if len(f.source.records) != want {
				t.Fatal(f.source.records)
			}
			for i, record := range f.source.records {
				if record.Outcome != GateEvaluationOutcomeRejected || record.Attempt != i+1 {
					t.Fatal(record)
				}
			}
			f.trace.before(t, "escalate", "delete")
		})
	}
}
func TestRunnerContract_Runtime_PolicyEscalation(t *testing.T) {
	t.Run("human", func(t *testing.T) {
		f := newRunnerContractFixture(t)
		f.gates.fn = func(context.Context, int) (*gate.RunResult, error) {
			r := runnerContractReject()
			r.Annotations = []any{stubEscalationPolicy{question: "Choose output"}}
			return r, nil
		}
		r := f.runtime(false, nil)
		r.SetEscalationClassifier(stubEscalationClassifier{})
		runnerContractHandled(t, r.Run(context.Background()))
		f.trace.wantReports(t, "escalate")
		f.evidence(t, true, false)
		if f.source.lastEscalation.RevisionCount != 0 || f.engine.calls != 1 {
			t.Fatalf("event=%+v engines=%d", f.source.lastEscalation, f.engine.calls)
		}
	})
	t.Run("helper_only_default_reason", func(t *testing.T) {
		f := newRunnerContractFixture(t)
		r := f.runtime(false, nil)
		runnerContractHandled(t, r.escalateForHumanReview(context.Background(), "OTHER", "inspect", nil, nil))
		f.trace.wantReports(t, "escalate")
	})
}
func TestRunnerContract_Runtime_UnavailableEscalation(t *testing.T) {
	f := newRunnerContractFixture(t)
	f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return nil, runnerContractUnavailable() }
	runnerContractHandled(t, f.runtime(false, nil).Run(context.Background()))
	f.trace.wantReports(t, "escalate")
	f.trace.before(t, "audit:unavailable", "escalate")
	f.evidence(t, true, false)
	if len(f.source.records) != 1 {
		t.Fatal(f.source.records)
	}
	r := f.source.records[0]
	if r.GateName != "structural,behavioral" || r.FromState != "gate" || r.ToState != "accept" || r.Attempt != 1 || r.PolicyAction != "escalate" {
		t.Fatalf("record=%+v", r)
	}
}
func TestRunnerContract_Runtime_UnconfirmedTerminal(t *testing.T) {
	for _, kind := range []string{"complete", "fail", "escalate", "budget_escalate"} {
		for _, uncertain := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/uncertain=%v", kind, uncertain), func(t *testing.T) {
				f := newRunnerContractFixture(t)
				f.source.commitBeforeError = uncertain
				cause := errors.New("delivery refused")
				if uncertain {
					cause = errors.New("accepted remotely; acknowledgment lost")
				}
				switch kind {
				case "complete":
					f.source.completeErr = cause
				case "fail":
					f.source.failErr = cause
					f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return nil, errors.New("invalid") }
				case "escalate":
					f.source.escalateErr = cause
					f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return nil, runnerContractUnavailable() }
				case "budget_escalate":
					f.source.escalateErr = cause
					f.lease.Contract.RevisionBudget = 0
					f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return runnerContractReject(), nil }
				}
				err := f.runtime(true, nil).Run(context.Background())
				var report *TerminalReportError
				if !errors.As(err, &report) || !errors.Is(err, cause) {
					t.Fatal(err)
				}
				want := []string{kind}
				if kind == "budget_escalate" {
					want = []string{"escalate"}
				}
				f.trace.wantReports(t, want...)
				f.evidence(t, true, true)
				wantCommitted := 0
				if uncertain {
					wantCommitted = len(want)

				}
				if len(f.source.committed) != wantCommitted {
					t.Fatalf("remote committed=%v want count=%d", f.source.committed, wantCommitted)
				}
			})
		}
	}
	t.Run("preparation_refused", func(t *testing.T) {
		f := newRunnerContractFixture(t)
		r := f.runtime(false, nil)
		r.SetTerminalAdmission(runnerContractAdmission{err: errors.New("admission refused")})
		if r.Run(context.Background()) == nil {
			t.Fatal("preparation accepted")
		}
		f.trace.wantReports(t)
		f.evidence(t, true, true)
	})
}
func TestRunnerContract_Runtime_AuditRecovery(t *testing.T) {
	for _, outcome := range []string{"error", "unavailable"} {
		for _, mode := range []string{"missing", "refused", "uncertain"} {
			t.Run(outcome+"/"+mode, func(t *testing.T) {
				f := newRunnerContractFixture(t)
				f.source.auditErr = errors.New("audit acknowledgment lost")
				f.source.auditCommits = mode == "uncertain"
				f.gates.fn = func(context.Context, int) (*gate.RunResult, error) {
					if outcome == "error" {
						return nil, errors.New("invalid evidence")
					}
					return nil, runnerContractUnavailable()
				}
				var source TaskSource = f.source
				if mode == "missing" {
					source = struct{ TaskSource }{f.source}
				}
				err := f.runtime(false, source).Run(context.Background())
				var recovery *GateEvaluationRecoveryError
				if !errors.As(err, &recovery) {
					t.Fatal(err)
				}
				f.trace.wantReports(t)
				f.evidence(t, true, true)
				if f.engine.calls != 1 || f.gates.calls != 1 || f.store.saveCount != 0 || f.store.deleteCount != 0 {
					t.Fatalf("continued trace=%v", f.trace.snapshot())
				}
				if mode == "uncertain" && len(f.source.records) != 1 {
					t.Fatal("uncertain commit not applied")
				}
			})
		}
	}
}
func TestRunnerContract_Runtime_PreconfirmationStop(t *testing.T) {
	for _, where := range []string{"engine", "gate"} {
		for _, loss := range []bool{false, true} {
			for _, managed := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/loss=%v/managed=%v", where, loss, managed), func(t *testing.T) {
					f := newRunnerContractFixture(t)
					ctx, cancel := context.WithCancelCause(context.Background())
					defer cancel(nil)
					stop := func() {
						if loss {
							cancel(&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}})
						} else {
							cancel(context.Canceled)
						}
					}
					if where == "engine" {
						f.engine.fn = func(context.Context, TaskLease) (gate.StageOutput, error) {
							stop()
							return gate.StageOutput{}, context.Canceled
						}
					} else {
						f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { stop(); return nil, context.Canceled }
					}
					err := f.runtime(managed, nil).Run(ctx)
					if loss {
						if !errors.Is(err, ErrLeaseLost) {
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
}
func TestRunnerContract_Runtime_ConfirmedThenLoss(t *testing.T) {
	for _, path := range []string{"complete", "fail", "timeout", "human", "budget", "unavailable"} {
		t.Run(path, func(t *testing.T) {
			f := newRunnerContractFixture(t)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			lose := func() { cancel(&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}) }
			want := []string{"complete"}
			switch path {
			case "fail":
				want = []string{"fail"}
				f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return nil, errors.New("invalid") }
			case "timeout":
				want = []string{"fail"}
				f.lease.Contract.ExecutionTimeout = time.Millisecond
				f.engine.fn = func(ctx context.Context, _ TaskLease) (gate.StageOutput, error) {
					<-ctx.Done()
					return gate.StageOutput{}, ctx.Err()
				}
			case "human", "budget":
				want = []string{"escalate"}
				f.lease.Contract.RevisionBudget = 0
				f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return runnerContractReject(), nil }
				if path == "budget" {
					want = []string{"escalate"}
				}
			case "unavailable":
				want = []string{"escalate"}
				f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return nil, runnerContractUnavailable() }
			}
			r := f.runtime(true, nil)
			if path == "human" {
				r.SetEscalationClassifier(stubEscalationClassifier{})
			}
			r.onTransition = func(_, to RunnerState) {
				if to == StateReport && slices.Equal(f.trace.reports(), want) {
					lose()
				}
			}
			f.prov.afterCleanup = lose
			err := r.Run(ctx)
			if !errors.Is(context.Cause(ctx), ErrLeaseLost) {
				t.Fatal("loss not injected")
			}
			if errors.Is(err, ErrLeaseLost) {
				t.Fatal("confirmed outcome replaced", err)
			}
			switch path {
			case "complete":
				if err != nil {
					t.Fatal(err)
				}
			case "timeout":
				if !errors.Is(err, ErrExecutionTimeout) {
					t.Fatal(err)
				}
			default:
				runnerContractHandled(t, err)
			}
			f.trace.wantReports(t, want...)
			f.evidence(t, path == "human" || path == "budget" || path == "unavailable", false)
		})
	}
	t.Run("loss_before_confirmation", func(t *testing.T) {
		f := newRunnerContractFixture(t)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		f.engine.fn = func(context.Context, TaskLease) (gate.StageOutput, error) {
			cancel(&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}})
			return gate.StageOutput{}, context.Canceled
		}
		err := f.runtime(true, nil).Run(ctx)
		if !errors.Is(err, ErrLeaseLost) {
			t.Fatal(err)
		}
		f.trace.wantReports(t)
		f.evidence(t, true, true)
	})

}
func TestRunnerContract_Runtime_ProvisioningProjection(t *testing.T) {
	f := newRunnerContractFixture(t)
	f.lease.Contract = TaskContract{WorkspaceMode: "tarball", RepoURL: "https://repo.example/source", Branch: "branch", WorkspaceURI: "https://workspace.example/archive", WorkspaceSHA256: "workspace-digest", PatchURI: "https://patch.example/diff", PatchSHA256: "patch-digest"}
	if err := f.runtime(false, nil).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := ProvisionOpts{Lease: LeaseRef{Token: "test-token-123", Generation: "generation"}, TaskID: "task-42", Mode: "tarball", RepoURL: "https://repo.example/source", Branch: "branch", WorkspaceURI: "https://workspace.example/archive", WorkspaceSHA256: "workspace-digest", PatchURI: "https://patch.example/diff", PatchSHA256: "patch-digest"}
	if !f.prov.opts.Equal(want) {
		t.Fatalf("opts=%+v want=%+v", f.prov.opts, want)
	}
}

type runnerContractAdmission struct {
	err    error
	frozen *PreparedOutcome
}

func (a runnerContractAdmission) Prepare(ctx context.Context, out PreparedOutcome, deadline time.Time) (TerminalDelivery, error) {
	if a.err != nil {
		return nil, a.err
	}
	if a.frozen != nil {
		*a.frozen = out
	}
	bound, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	return &runnerContractDelivery{ctx: bound, cancel: cancel}, nil
}

type runnerContractDelivery struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (d *runnerContractDelivery) Context() context.Context             { return d.ctx }
func (d *runnerContractDelivery) Bind(context.Context) context.Context { return d.ctx }
func (d *runnerContractDelivery) Publish(error)                        { d.cancel() }
func TestRunnerContract_Runtime_ReportContexts(t *testing.T) {
	for _, path := range []string{"complete", "gate_failure", "human", "unavailable", "engine", "budget", "refused_complete", "admitted", "short_deadline"} {
		t.Run(path, func(t *testing.T) {
			f := newRunnerContractFixture(t)
			r := f.runtime(false, nil)
			ctx := context.Background()
			kind := "complete"
			switch path {
			case "human":
				kind = "escalate"
				f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return runnerContractReject(), nil }
				r.SetEscalationClassifier(stubEscalationClassifier{})
			case "unavailable":
				kind = "escalate"
				f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return nil, runnerContractUnavailable() }
			case "gate_failure":
				kind = "fail"
				f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return nil, errors.New("invalid evidence") }
			case "budget":
				kind = "escalate"
				r.lease.Contract.RevisionBudget = 0
				f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return runnerContractReject(), nil }
			case "refused_complete":
				f.source.completeErr = errors.New("complete refused")
			case "engine":
				kind = "fail"
				f.engine.fn = func(context.Context, TaskLease) (gate.StageOutput, error) {
					return gate.StageOutput{}, errors.New("engine failed")
				}
			case "admitted", "short_deadline":
				r.SetTerminalAdmission(runnerContractAdmission{})
				if path == "short_deadline" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, time.Second)
					defer cancel()
				}
			}
			err := r.Run(ctx)
			if path == "refused_complete" {
				var report *TerminalReportError
				if !errors.As(err, &report) {
					t.Fatal(err)
				}
				f.evidence(t, true, true)
			} else if path == "human" || path == "unavailable" || path == "engine" || path == "budget" || path == "gate_failure" {
				runnerContractHandled(t, err)
			} else if err != nil {
				t.Fatal(err)
			}
			bound, present := f.source.bounds[kind]
			wantBound := true
			if present != wantBound {
				t.Fatalf("deadline present=%v want=%v", present, wantBound)
			}
			if present {
				limit := TerminalDrainBudget

				if path == "short_deadline" {
					limit = time.Second
				}
				if bound <= 0 || bound > limit {
					t.Fatalf("bound=%v limit=%v", bound, limit)
				}
			}
		})
	}
	t.Run("payload_frozen_before_fail", func(t *testing.T) {
		f := newRunnerContractFixture(t)
		f.lease.Contract.RevisionBudget = 0
		f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return runnerContractReject(), nil }
		r := f.runtime(false, nil)
		original := string(f.lease.TaskSpec)
		f.source.after = func(kind string) {
			if kind == "escalate" {
				r.mu.Lock()
				r.lease.TaskSpec = []byte(`{"changed":true}`)
				r.mu.Unlock()
			}
		}
		runnerContractHandled(t, r.Run(context.Background()))
		f.trace.wantReports(t, "escalate")
		if string(f.source.lastEscalation.TaskSpec) != original {
			t.Fatal("escalation payload was rebuilt after Fail")
		}
	})
	t.Run("prepared_shutdown_drain", func(t *testing.T) {
		f := newRunnerContractFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := f.runtime(false, nil)
		var frozen PreparedOutcome
		r.SetTerminalAdmission(runnerContractAdmission{frozen: &frozen})
		f.source.after = func(string) { cancel() }
		if err := r.Run(ctx); err != nil {
			t.Fatal(err)
		}
		f.trace.wantReports(t, "complete")
		if f.source.contextAfterCallback["complete"] != nil {
			t.Fatal("prepared report inherited shutdown cancellation", f.source.contextAfterCallback["complete"])
		}
		if len(frozen.Reports) != 1 || frozen.Reports[0].Kind != TerminalReportComplete || !frozen.Reports[0].Result.Success {
			t.Fatalf("prepared payload=%+v", frozen)
		}
		f.evidence(t, false, false)
	})

}
func TestRunnerContract_Runtime_AuditOrdering(t *testing.T) {
	for _, outcome := range []string{"passed", "rejected", "error", "unavailable"} {
		t.Run(outcome, func(t *testing.T) {
			f := newRunnerContractFixture(t)
			f.lease.Contract.RevisionBudget = 0
			f.gates.fn = func(context.Context, int) (*gate.RunResult, error) {
				switch outcome {
				case "rejected":
					return runnerContractReject(), nil
				case "error":
					return nil, errors.New("bad evidence")
				case "unavailable":
					return nil, runnerContractUnavailable()
				}
				return &gate.RunResult{Accepted: true}, nil
			}
			err := f.runtime(false, nil).Run(context.Background())
			if outcome == "passed" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				runnerContractHandled(t, err)
			}
			if outcome == "passed" || outcome == "rejected" {
				if len(f.source.records) != 1 || f.source.records[0].Outcome != outcome {
					t.Fatal(f.source.records)
				}
				kind := "escalate"
				if outcome == "passed" {
					kind = "complete"
					f.trace.before(t, "audit:"+outcome, "save")
				}
				f.trace.before(t, "audit:"+outcome, kind)
			} else {
				kind := "fail"
				if outcome == "unavailable" {
					kind = "escalate"
				}
				f.trace.before(t, "audit:"+outcome, kind)
				if f.store.saveCount != 0 {
					t.Fatal("error produced checkpoint save")
				}
			}
		})
	}
}
func TestRunnerContract_Runtime_RetryAndRevisionCounts(t *testing.T) {
	t.Run("revision_then_accept", func(t *testing.T) {
		f := newRunnerContractFixture(t)
		f.gates.fn = func(_ context.Context, n int) (*gate.RunResult, error) {
			if n == 1 {
				return runnerContractReject(), nil
			}
			return &gate.RunResult{Accepted: true}, nil
		}
		if err := f.runtime(false, nil).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if f.engine.calls != 2 || f.source.lastResult.RevisionCount != 1 {
			t.Fatalf("calls=%d result=%+v", f.engine.calls, f.source.lastResult)
		}
		f.trace.wantReports(t, "complete")
	})
	t.Run("gate_retry_checkpoint_metadata", func(t *testing.T) {
		f := newRunnerContractFixture(t)
		var savedRetry int
		f.gates.fn = func(_ context.Context, n int) (*gate.RunResult, error) {
			if n == 1 {
				return nil, context.DeadlineExceeded
			}
			savedRetry = f.store.get(f.lease.TaskID).RetryCount
			return &gate.RunResult{Accepted: true}, nil
		}
		if err := f.runtime(false, nil).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if f.engine.calls != 1 || f.gates.calls != 2 || savedRetry != 1 || f.source.lastResult.RevisionCount != 0 {
			t.Fatalf("engines=%d gates=%d retry=%d result=%+v", f.engine.calls, f.gates.calls, savedRetry, f.source.lastResult)
		}
	})
	t.Run("transient_engine_retry_free", func(t *testing.T) {
		f := newRunnerContractFixture(t)
		f.engine.fn = func(context.Context, TaskLease) (gate.StageOutput, error) {
			if f.engine.calls == 1 {
				return gate.StageOutput{}, errors.New("429 rate limit")
			}
			return gate.StageOutput{}, nil
		}
		if err := f.runtime(false, nil).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if f.engine.calls != 2 || f.source.lastResult.RevisionCount != 0 {
			t.Fatalf("calls=%d result=%+v", f.engine.calls, f.source.lastResult)
		}
	})
	t.Run("gate_retry_exhaustion_is_unavailable", func(t *testing.T) {
		f := newRunnerContractFixture(t)
		f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return nil, context.DeadlineExceeded }
		runnerContractHandled(t, f.runtime(false, nil).Run(context.Background()))
		f.trace.wantReports(t, "escalate")
		if f.source.records[0].UnavailableReason != "evaluation_deadline" || f.engine.calls != 1 {
			t.Fatal(f.source.records)
		}
	})
}
