package worker

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// invocationStore is a checkpoint store that verifies invocation identity and
// records every save, so a test can see what was persisted before dispatch.
type invocationStore struct {
	*resumeMockCheckpointStore
	scope string
	mu    sync.Mutex
	saves []executor.GateCheckpoint
}

func newInvocationStore(scope string) *invocationStore {
	return &invocationStore{resumeMockCheckpointStore: newResumeMockCheckpointStore(), scope: scope}
}

func (s *invocationStore) InvocationScope() string { return s.scope }
func (s *invocationStore) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	s.mu.Lock()
	s.saves = append(s.saves, cp)
	s.mu.Unlock()
	return s.resumeMockCheckpointStore.SaveCheckpoint(ctx, cp)
}
func (s *invocationStore) saved() []executor.GateCheckpoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]executor.GateCheckpoint(nil), s.saves...)
}

// invocationsSaved returns every persisted invocation, latest value last.
func invocationsSaved(s *invocationStore) []executor.GateInvocation {
	var out []executor.GateInvocation
	for _, cp := range s.saved() {
		out = append(out, cp.Invocations...)
	}
	return out
}

type refusedGate struct{ payload json.RawMessage }

func (e refusedGate) Error() string                          { return "evaluator refused" }
func (e refusedGate) GateInvocationRefusal() json.RawMessage { return e.payload }

// dispatchProbe records the invocation each gate dispatch carried and how
// many saves had already happened when it was dispatched.
type dispatchProbe struct {
	mu     sync.Mutex
	store  *invocationStore
	seen   []executor.GateInvocation
	before []int
	result func(names []string) (*gate.RunResult, error)
}

func (p *dispatchProbe) RunGates(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	p.mu.Lock()
	for _, n := range names {
		inv, _ := executor.GateInvocationFromContext(ctx, n)
		p.seen = append(p.seen, inv)
		p.before = append(p.before, len(p.store.saved()))
	}
	p.mu.Unlock()
	if p.result != nil {
		return p.result(names)
	}
	res := &gate.RunResult{Accepted: true}
	for _, n := range names {
		res.Results = append(res.Results, gate.GateResult{Passed: true, GateName: n})
	}
	return res, nil
}

func requireDispatchedWithPersistedIdentity(t *testing.T, store *invocationStore, probe *dispatchProbe, state, runID string) {
	t.Helper()
	if len(probe.seen) == 0 {
		t.Fatal("no gate dispatched")
	}
	for i, inv := range probe.seen {
		if inv.InvocationID == "" || inv.ExplicitRunID != runID || inv.State != state {
			t.Fatalf("dispatch %d carried %+v, want run %s state %s", i, inv, runID, state)
		}
		persisted := false
		for _, cp := range store.saved()[:probe.before[i]] {
			for _, saved := range cp.Invocations {
				persisted = persisted || (saved.InvocationID == inv.InvocationID && saved.Status == executor.GateInvocationPending)
			}
		}
		if !persisted {
			t.Fatalf("gate %s dispatched before its identity was persisted", inv.GateName)
		}
	}
}

func TestRunnerRuntimePersistsInvocationBeforeDispatch(t *testing.T) {
	store := newInvocationStore("scope-a")
	probe := &dispatchProbe{store: store}
	lease := rrLease("task-inv", "lease-inv")
	backend := &resumeMockBackend{}
	rt := executor.NewRunnerRuntime(lease, &rrStubProvisioner{rootDir: t.TempDir()}, &rrStubEngine{}, probe, &rrRecordingBackend{resumeMockBackend: backend})
	rt.SetCheckpointStore(store)
	if err := rt.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireDispatchedWithPersistedIdentity(t, store, probe, "gate", lease.Run.RunID)
	saved := invocationsSaved(store)
	last := saved[len(saved)-1]
	if last.Status != executor.GateInvocationCompleted {
		t.Fatalf("final persisted invocation = %+v, want completed", last)
	}
	if len(backend.completeCalls) != 1 {
		t.Fatalf("complete calls = %d", len(backend.completeCalls))
	}
}

// A refusal is never retried, waived or turned into another evaluation; the
// run escalates once and the block is persisted.
func TestRunnerRuntimeRefusalEscalatesWithoutRedispatch(t *testing.T) {
	store := newInvocationStore("scope-a")
	probe := &dispatchProbe{store: store, result: func([]string) (*gate.RunResult, error) {
		return nil, refusedGate{json.RawMessage(`{"code":"REFUSED"}`)}
	}}
	lease := rrLease("task-refused", "lease-refused")
	backend := &resumeMockBackend{}
	rt := executor.NewRunnerRuntime(lease, &rrStubProvisioner{rootDir: t.TempDir()}, &rrStubEngine{}, probe, &rrRecordingBackend{resumeMockBackend: backend})
	rt.SetCheckpointStore(store)
	err := rt.Run(context.Background())
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) {
		t.Fatalf("run = %v, want handled escalation", err)
	}
	if len(probe.seen) != len(lease.Contract.GateNames) {
		t.Fatalf("gates dispatched %d times, want one dispatch of the gate set", len(probe.seen))
	}
	if len(backend.escalateCalls) != 1 || backend.escalateCalls[0].event.Reason != executor.EscalationReasonGateInvocationBlocked || len(backend.failCalls) != 0 {
		t.Fatalf("escalations=%+v fails=%v", backend.escalateCalls, backend.failCalls)
	}
	blocked := false
	for _, inv := range invocationsSaved(store) {
		blocked = blocked || (inv.Status == executor.GateInvocationHumanBlocked && string(inv.Refusal) == `{"code":"REFUSED"}`)
	}
	if !blocked {
		t.Fatalf("block not persisted: %+v", invocationsSaved(store))
	}
	if store.count() != 1 {
		t.Fatal("confirmed blocked escalation deleted the checkpoint")
	}
}

func TestRunnerRuntimeRefusesDispatchWithoutScope(t *testing.T) {
	store := newInvocationStore("")
	probe := &dispatchProbe{store: store}
	backend := &resumeMockBackend{}
	rt := executor.NewRunnerRuntime(rrLease("task-noscope", "lease-noscope"), &rrStubProvisioner{rootDir: t.TempDir()}, &rrStubEngine{}, probe, &rrRecordingBackend{resumeMockBackend: backend})
	rt.SetCheckpointStore(store)
	_ = rt.Run(context.Background())
	if len(probe.seen) != 0 || len(backend.completeCalls) != 0 || len(backend.failCalls) != 1 {
		t.Fatalf("dispatches=%d completes=%d fails=%v", len(probe.seen), len(backend.completeCalls), backend.failCalls)
	}
}

func TestWorkflowPersistsInvocationBeforeEachGateDispatch(t *testing.T) {
	for _, auto := range []bool{false, true} {
		store := newInvocationStore("scope-a")
		probe := &dispatchProbe{store: store}
		lease := terminalLease()
		state := "working"
		if auto {
			lease.Workflow.ProcessYAML = auditWorkflow(true)
			state = "inspect"
		}
		backend := &auditBackend{}
		w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, probe)
		w.SetCheckpointStore(store)
		if err := w.RunWorkflow(context.Background(), lease); err != nil {
			t.Fatalf("auto=%v: %v", auto, err)
		}
		requireDispatchedWithPersistedIdentity(t, store, probe, state, lease.Run.RunID)
	}
}

func TestWorkflowRefusalEscalatesWithoutRedispatch(t *testing.T) {
	for _, auto := range []bool{false, true} {
		store := newInvocationStore("scope-a")
		probe := &dispatchProbe{store: store, result: func([]string) (*gate.RunResult, error) {
			return nil, refusedGate{json.RawMessage(`{"code":"REFUSED"}`)}
		}}
		lease := terminalLease()
		if auto {
			lease.Workflow.ProcessYAML = auditWorkflow(true)
		}
		backend := &auditBackend{}
		w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, probe)
		w.SetCheckpointStore(store)
		_ = w.RunWorkflow(context.Background(), lease)
		if len(probe.seen) != 1 {
			t.Fatalf("auto=%v: dispatched %d times", auto, len(probe.seen))
		}
		if len(backend.escalateCalls) != 1 || backend.escalateCalls[0].event.Reason != executor.EscalationReasonGateInvocationBlocked || len(backend.failCalls) != 0 {
			t.Fatalf("auto=%v: escalations=%+v fails=%v", auto, backend.escalateCalls, backend.failCalls)
		}
		if store.count() != 1 {
			t.Fatalf("auto=%v: confirmed blocked escalation deleted the checkpoint", auto)
		}
	}
}

// Crash between the persisted identity and the result: the resumed worker
// recovers the same invocation rather than minting another.
func TestResumeRecoversPersistedInvocation(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	root := t.TempDir()
	store := newInvocationStore("scope-a")
	lease := rrLease("task-crash", "lease-crash")
	crash := errors.New("worker crashed mid-evaluation")
	probe := &dispatchProbe{store: store, result: func([]string) (*gate.RunResult, error) { return nil, crash }}
	rt := executor.NewRunnerRuntime(lease, &rrStubProvisioner{rootDir: root}, &rrStubEngine{}, probe, &rrRecordingBackend{resumeMockBackend: &resumeMockBackend{}})
	rt.SetCheckpointStore(store)
	_ = rt.Run(context.Background())
	original := map[string]string{}
	for _, inv := range probe.seen {
		if inv.InvocationID == "" {
			t.Fatalf("original dispatch carried no identity: %+v", inv)
		}
		original[inv.GateName] = inv.InvocationID
	}
	persisted := store.saved()[0] // the pre-dispatch save is the state at the crash

	restarted := newInvocationStore("scope-a")
	restarted.add(persisted)
	resumed := &dispatchProbe{store: restarted}
	backend := &resumeMockBackend{}
	loop := newWorkerLoopForResume(backend, resumed, restarted)
	loop.leaser.(*fixtureRenewalLeaser).savedRun = lease.Run
	if err := loop.processCheckpoint(context.Background(), &persisted); err != nil {
		t.Fatal(err)
	}
	if len(resumed.seen) != len(original) {
		t.Fatalf("resumed %d gates, want %d", len(resumed.seen), len(original))
	}
	for _, inv := range resumed.seen {
		if inv.InvocationID == "" || inv.InvocationID != original[inv.GateName] {
			t.Fatalf("gate %s resumed as %s, originally %s", inv.GateName, inv.InvocationID, original[inv.GateName])
		}
	}
	for _, cp := range restarted.saved() {
		for _, inv := range cp.Invocations {
			if inv.InvocationID != original[inv.GateName] {
				t.Fatalf("resume persisted a new identity %+v", inv)
			}
		}
	}
	if len(backend.completeCalls) != 1 {
		t.Fatalf("complete calls = %d", len(backend.completeCalls))
	}
}

func seededResumeCheckpoint(t *testing.T, runID string, status executor.GateInvocationStatus) executor.GateCheckpoint {
	cp := validCheckpoint(t)
	input := executor.GateInputHash(cp.StageOutput)
	cp.Invocations = []executor.GateInvocation{{
		ExplicitRunID: runID, State: "draft", GateName: "code_review", InputHash: input,
		InvocationID: executor.GateInvocationID("scope-a", cp.TaskID, "draft", "code_review", input, runID),
		SessionID:    "session-1", ReservationID: "reservation-1", Status: status,
	}}
	if status == executor.GateInvocationHumanBlocked {
		cp.Invocations[0].SessionID, cp.Invocations[0].ReservationID = "", ""
		cp.Invocations[0].Refusal = json.RawMessage(`{"code":"REFUSED"}`)
	}
	return cp
}

// The admitted evaluation is recovered, attachment included, before any new
// attempt could be created.
func TestResumeRecoversAdmittedAttachment(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	run := fixtureRun("lease-resume-1", "1")
	cp := seededResumeCheckpoint(t, run.RunID, executor.GateInvocationRunning)
	store := newInvocationStore("scope-a")
	store.add(cp)
	probe := &dispatchProbe{store: store}
	backend := &resumeMockBackend{}
	loop := newWorkerLoopForResume(backend, probe, store)
	loop.leaser.(*fixtureRenewalLeaser).savedRun = run
	if err := loop.processCheckpoint(context.Background(), &cp); err != nil {
		t.Fatal(err)
	}
	if len(probe.seen) != 1 || probe.seen[0].InvocationID != cp.Invocations[0].InvocationID || probe.seen[0].SessionID != "session-1" || probe.seen[0].ReservationID != "reservation-1" {
		t.Fatalf("resumed dispatch carried %+v, want %+v", probe.seen, cp.Invocations[0])
	}
}

func TestResumeHonoursHumanBlocked(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	run := fixtureRun("lease-resume-1", "1")
	cp := seededResumeCheckpoint(t, run.RunID, executor.GateInvocationHumanBlocked)
	store := newInvocationStore("scope-a")
	store.add(cp)
	probe := &dispatchProbe{store: store}
	backend := &resumeMockBackend{}
	loop := newWorkerLoopForResume(backend, probe, store)
	loop.leaser.(*fixtureRenewalLeaser).savedRun = run
	_ = loop.processCheckpoint(context.Background(), &cp)
	if len(probe.seen) != 0 {
		t.Fatalf("blocked invocation redispatched: %+v", probe.seen)
	}
	if len(backend.escalateCalls) != 1 || backend.escalateCalls[0].event.Reason != executor.EscalationReasonGateInvocationBlocked || len(backend.completeCalls) != 0 {
		t.Fatalf("escalations=%+v completes=%d", backend.escalateCalls, len(backend.completeCalls))
	}
}

func TestGuardedCheckpointsPreserveInvocationScope(t *testing.T) {
	handle := newLeaseHandle(context.Background(), executor.LeaseBinding{}, nil, nil)
	scoped, ok := guardCheckpoints(newInvocationStore("scope-a"), handle).(executor.InvocationScoper)
	if !ok || scoped.InvocationScope() != "scope-a" {
		t.Fatalf("guard dropped the scope: ok=%v", ok)
	}
	if _, ok := guardCheckpoints(newResumeMockCheckpointStore(), handle).(executor.InvocationScoper); ok {
		t.Fatal("guard invented a scope for an unscoped store")
	}
}

// A direct guardedCheckpoints literal drops InvocationScoper, which silently
// turns identity recording off. Production code constructs it only through
// guardCheckpoints; the production bind path once did not.
func TestGuardedCheckpointsConstructedOnlyThroughScopePreservingHelper(t *testing.T) {
	fset := token.NewFileSet()
	// Preserve ParseDir's selection, including other platforms and build tags.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, entry.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	sites := 0
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			ast.Inspect(decl, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if ident, ok := lit.Type.(*ast.Ident); ok && ident.Name == "guardedCheckpoints" {
					sites++
					if fn == nil || fn.Name.Name != "guardCheckpoints" {
						t.Errorf("%s: guardedCheckpoints constructed outside guardCheckpoints", fset.Position(lit.Pos()))
					}
				}
				return true
			})
		}
	}
	if sites != 1 {
		t.Fatalf("guardCheckpoints sites = %d, want exactly one", sites)
	}
}
