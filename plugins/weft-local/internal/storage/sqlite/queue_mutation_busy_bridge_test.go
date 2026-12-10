//go:build unix

package sqlite_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	modernsqlite "modernc.org/sqlite"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/runstate"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

type mutationFault struct {
	code int
}

func (e *mutationFault) Error() string {
	if e == nil {
		return "nil mutation fault"
	}
	return fmt.Sprintf("mutation store fault (%d)", e.code)
}
func (e *mutationFault) Code() int {
	if e == nil {
		return 0
	}
	return e.code
}

type mutationBridge struct {
	t        *testing.T
	root     string
	store    *sqlite.SQLiteStore
	trace    *sqlite.RenewalSQLTrace
	registry *pluginserver.Registry
	lease    public.WorkerLeaseResult
	taskID   string
	wrapper  *mutationBridgeStore
	before   model.Task
}

// Embedding the concrete store preserves its optional ports. Only test-owned
// barriers intercept transactions; callbacks receive the real concrete txStore.
type mutationBridgeStore struct {
	*sqlite.SQLiteStore
	before func(context.Context)
	after  func(context.Context, error)
	body   func(context.Context, storage.Store) error
	start  func(context.Context, storage.Store)
}

func (s *mutationBridgeStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	if s.before != nil {
		s.before(ctx)
	}
	err := s.SQLiteStore.WithTx(ctx, func(tx storage.Store) error {
		if s.start != nil {
			s.start(ctx, tx)
		}
		if err := fn(tx); err != nil {
			return err
		}
		if s.body != nil {
			return s.body(ctx, tx)
		}
		return nil
	})
	if s.after != nil {
		s.after(ctx, err)
	}
	return err
}

func newMutationBridge(t *testing.T, scheduler, exports bool) *mutationBridge {
	t.Helper()
	root := t.TempDir()
	s, trace := sqlite.NewRenewalTraceStoreForTest(t, root, exports)
	f := &mutationBridge{t: t, root: root, store: s, trace: trace, registry: pluginserver.NewRegistry()}
	f.wrapper = &mutationBridgeStore{SQLiteStore: s}
	p, err := weftlocal.New("", weftlocal.WithStore(f.wrapper), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	pluginserver.RegisterDaemonWorkerHandlers(f.registry, p)
	f.must(daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{WorkerID: "holder", Engines: []string{"engine"}, Labels: map[string]string{worker.ProjectRootLabel: root}}})
	project, err := service.NewProjectService(s).Create(t.Context(), model.CreateProject{Name: "mutation recovery"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := service.NewTaskService(service.DepsFromFullStore(s)).Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "mutation", Status: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	f.taskID = task.ID
	spec := queuepayload.Spec{RequiredEngine: "engine", TaskSpec: json.RawMessage(`{"prompt":"mutation"}`), Workflow: &executor.WorkflowSpec{ProcessName: "mutation", ProcessYAML: "process: {name: mutation, version: '1'}\ninitial: work\nstates:\n - {name: work, executor_action: implement}\n - {name: done, terminal: true, terminal_kind: success}\ntransitions:\n - {from: work, to: [done]}\n"}}
	leaser := sqlite.NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", root, []string{"engine"})
	if scheduler {
		f.enqueueScheduler(spec)
	} else {
		raw, e := queuepayload.EncodeQueuePayload(spec)
		if e != nil {
			t.Fatal(e)
		}
		if e = leaser.Enqueue(t.Context(), sqlite.QueueTaskRecord{TaskID: task.ID, ProjectRoot: root, AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), RawPayload: raw}); e != nil {
			t.Fatal(e)
		}
	}
	if err = json.Unmarshal(f.must(public.MethodWorkerLease, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: nativeProcessRecoveryTestHost(t), RunContractVersion: daemonproto.RunContractVersion}), &f.lease); err != nil {
		t.Fatal(err)
	}
	if f.lease.TaskID != f.taskID {
		t.Fatal("fixture did not acquire the expected task")
	}
	f.must(daemonproto.MethodDaemonLock, daemonproto.LockParams{WorkerExecutionBinding: f.binding(), TaskID: f.taskID, LockerID: "holder"})
	f.must(daemonproto.MethodWorkerAck, daemonproto.LeaseTokenParams{WorkerExecutionBinding: f.binding(), LeaseToken: f.lease.LeaseToken})
	f.must(public.MethodWorkerWorkflowState, daemonproto.BoundWorkerWorkflowStateParams{
		WorkerExecutionBinding: f.binding(),
		WorkerWorkflowStateParams: public.WorkerWorkflowStateParams{
			LeaseToken: f.lease.LeaseToken, From: "claimed", State: "in_progress",
		},
	})
	before, err := s.GetTask(t.Context(), f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	f.before = *before
	trace.Reset(nil)
	return f
}

func (f *mutationBridge) enqueueScheduler(spec queuepayload.Spec) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	s := f.store
	contract, err := s.SchedulerLifecycleContract(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p := public.SchedulerLeaseParams{Version: 2, Action: "acquire", ReservationID: "mutation-selection", ProviderNamespace: contract.ProviderNamespace, RepoRoot: f.root, ProducerID: "mutation-producer"}
	p.RequestDigest, err = public.SchedulerLeaseRequestDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := s.ResolveSchedulerLease(ctx, p, "daemon", time.Minute, time.Now, func(storage.Store) (public.WorkItem, error) {
		return public.WorkItem{Key: f.taskID, Kind: "task", Engine: "engine", Payload: json.RawMessage(`{}`)}, nil
	}, func(tx storage.Store, _ public.WorkItem) error {
		_, e := service.NewTaskService(service.DepsFromFullStore(tx)).InTransaction(tx).Claim(ctx, f.taskID, "daemon")
		return e
	})
	if err != nil || selection.Grant == nil {
		t.Fatalf("scheduler selection: %v", err)
	}
	origin := public.SchedulerDispatchOrigin{ProviderNamespace: contract.ProviderNamespace, RepoRoot: f.root, WorkKey: f.taskID, OccurrenceID: selection.OccurrenceID, AdmissionKey: selection.AdmissionKey}
	prep := public.SchedulerDispatchPreparation{Version: 1, PreparationID: "mutation-preparation", ExpectedProviderNamespace: contract.ProviderNamespace, Begin: public.DispatchSessionBegin{TaskID: f.taskID, RepoRoot: f.root, AgentID: "dispatcher", ExecutionSource: "enqueue", Metadata: map[string]string{}}, Scheduler: &public.SchedulerDispatchSelection{Origin: origin, Source: selection.Grant.Acquisition}}
	reserved, err := s.TransferSchedulerDispatch(ctx, public.SchedulerDispatchTransferParams{Version: 1, Preparation: &prep}, time.Now, nil)
	if err != nil || reserved.Preparation == nil {
		t.Fatalf("scheduler preparation: %v", err)
	}
	held := reserved.Preparation
	binding := public.DispatchLifecycleBinding{AuthorityID: "mutation-authority", Scope: "mutation-scope", AdmissionKey: origin.AdmissionKey, ProviderAdmissionKey: "mutation-provider-key", RunID: "mutation-run", InputDigest: strings.Repeat("a", 64), TaskID: f.taskID, SessionID: held.SessionID, PreparationID: held.PreparationID, RepoRoot: f.root}
	target := public.DispatchLifecycleOpenParams{Version: 1, Binding: binding, Generation: "1", ClaimID: "mutation-claim", OwnershipToken: held.OwnershipToken, ExpectedProviderNamespace: contract.ProviderNamespace}
	transfer := public.SchedulerDispatchTransferParams{Version: 1, Target: target, Origin: origin, Source: selection.Grant.Acquisition, EffectID: "mutation-transfer"}
	transfer.CommandDigest, err = public.SchedulerDispatchTransferDigest(transfer)
	if err != nil {
		t.Fatal(err)
	}
	transferred, err := s.TransferSchedulerDispatch(ctx, transfer, time.Now, func(tx storage.Store) error {
		_, e := service.NewTaskService(service.DepsFromFullStore(tx)).InTransaction(tx).Release(ctx, f.taskID, "daemon", "transfer")
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	spec.TaskSpec = mutationJSON(t, map[string]any{"prompt": "mutation", "context": map[string]any{"extra": map[string]any{"work_session_id": binding.SessionID}}})
	admission := executor.RunAdmission{RunID: binding.RunID, Placement: "pool", DispatchedAt: time.Now().UTC()}
	request := mutationJSON(t, map[string]any{"task_id": f.taskID, "admission_key": binding.ProviderAdmissionKey, "run_admission": admission, "task_spec": []byte(spec.TaskSpec), "required_engine": spec.RequiredEngine, "labels": map[string]string{"project_root": f.root}, "workflow": spec.Workflow, "contract": map[string]any{"execution_timeout": "1m"}})
	digest, err := public.DispatchRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	raw := mutationJSON(t, map[string]any{"run_contract_version": 1, "request": json.RawMessage(request), "available_executors": []string{"engine"}, "expected_dedup_namespace_id": contract.ProviderNamespace, "lifecycle_binding": binding, "lifecycle_handle": transferred.Target.Handle, "acceptance_effect_id": "mutation-acceptance", "request_digest": digest, "session_ownership_token": held.OwnershipToken})
	// Fresh scheduler acceptance requires the same transaction-backed policy
	// as the production guarded enqueue handler, not the legacy payload helper.
	if _, err = s.SubmitDispatch(ctx, raw, service.SchedulerDispatchAdmissionPolicy(f.root)); err != nil {
		t.Fatal(err)
	}
}

func (f *mutationBridge) binding() public.WorkerExecutionBinding {
	return public.WorkerExecutionBinding{ExecutionID: f.lease.ExecutionID, Lease: &f.lease.Run.Lease, Run: &f.lease.Run}
}

func (f *mutationBridge) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	return f.registry.HandleRequest(ctx, "mutation-test", daemonproto.ComponentDaemon, method, mutationJSON(f.t, params))
}

func (f *mutationBridge) must(method string, params any) json.RawMessage {
	f.t.Helper()
	raw, err := f.call(f.t.Context(), method, params)
	if err != nil {
		f.t.Fatalf("fixture %s: %v", method, err)
	}
	return raw
}

func (f *mutationBridge) report(ctx context.Context, kind string) error {
	b := f.binding()
	drain := &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "mutation-fixture", NotStarted: true, DrainKnown: true}}}
	var method string
	var params any
	switch kind {
	case "progress":
		method, params = daemonproto.MethodWorkerProgress, daemonproto.WorkerProgressParams{WorkerExecutionBinding: b, LeaseToken: f.lease.LeaseToken, Percentage: 42, Message: "mutation progress"}
	case "complete":
		method, params = public.MethodWorkerComplete, public.WorkerCompleteParams{WorkerExecutionBinding: b, LeaseToken: f.lease.LeaseToken, Result: executor.RunResult{Success: true}}
	case "fail":
		method, params = public.MethodWorkerFail, public.WorkerFailParams{WorkerExecutionBinding: b, LeaseToken: f.lease.LeaseToken, Reason: "requested failure", ProcessDrain: drain}
	case "escalate":
		method, params = public.MethodWorkerEscalate, public.WorkerEscalateParams{WorkerExecutionBinding: b, LeaseToken: f.lease.LeaseToken, Event: executor.EscalationEvent{TaskID: f.taskID, Reason: executor.EscalationReasonHumanReviewRequest, Question: "choose"}, ProcessDrain: drain}
	default:
		panic("unknown mutation report")
	}
	_, err := f.call(ctx, method, params)
	return err
}

func mutationPoint(q, point string) bool {
	switch point {
	case "begin", "commit":
		return q == point
	case "reservation":
		return q == "update task_queue set id=id where 0"
	case "progress":
		return strings.HasPrefix(q, "insert into task_progress")
	case "feedback":
		return strings.HasPrefix(q, "insert into dispatch_lifecycle_receipts")
	case "lock":
		return strings.HasPrefix(q, "delete from task_completion_locks")
	case "authority":
		return strings.HasPrefix(q, "update task_queue set lease_expires_at=lease_expires_at")
	case "diagnostic":
		return strings.HasPrefix(q, "select status,") && strings.Contains(q, "from task_queue where id=?")
	case "sweep":
		return strings.HasPrefix(q, "update task_queue set status = ?") && strings.Contains(q, "where id=")
	case "pause":
		return strings.HasPrefix(q, "update task_queue set status = ?") && strings.Contains(q, "where task_id")
	case "task":
		return strings.HasPrefix(q, "select ") && strings.Contains(q, "from tasks where id = ?")
	}
	return false
}

func mutationCount(statements []string, point string) int {
	n := 0
	for _, q := range statements {
		if mutationPoint(q, point) {
			n++
		}
	}
	return n
}

func (f *mutationBridge) scalar(query string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.store.DB().QueryRowContext(f.t.Context(), query, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *mutationBridge) assertUncommitted() {
	f.t.Helper()
	task, err := f.store.GetTask(f.t.Context(), f.taskID)
	if err != nil {
		f.t.Fatal(err)
	}
	if task.Status != f.before.Status || task.ClaimedBy != f.before.ClaimedBy || task.LockedBy != f.before.LockedBy {
		f.t.Errorf("failed attempt published task/claim/lock: %+v", task)
	}
	if n := f.scalar("SELECT count(*) FROM task_queue WHERE id=? AND status='leased'", f.lease.LeaseToken); n != 1 {
		f.t.Error("failed attempt committed queue terminalization")
	}
	if n := f.scalar("SELECT count(*) FROM task_completion_locks WHERE task_id=?", f.taskID); n != 1 {
		f.t.Error("failed attempt retired completion lock")
	}
}

func TestMutationBusyRecovery(t *testing.T) {
	for _, kind := range []string{"progress", "complete", "fail", "escalate"} {
		points := []string{"begin", "reservation", "lock", "feedback"}
		if kind == "progress" {
			points = []string{"begin", "reservation", "progress"}
		}
		for _, point := range points {
			for _, code := range []int{5, 261} {
				t.Run(fmt.Sprintf("%s/%s/%d", kind, point, code), func(t *testing.T) {
					f := newMutationBridge(t, kind != "progress", false)
					// Outbox delivery opens a separate post-commit transaction.
					attempts := 0
					f.wrapper.before = func(context.Context) { attempts++ }
					fault := &mutationFault{code: code}
					var hit atomic.Bool
					f.trace.Reset(func(_ context.Context, q string) error {
						if mutationPoint(q, point) && hit.CompareAndSwap(false, true) {
							return fault
						}
						return nil
					})
					err := f.report(t.Context(), kind)
					f.wrapper.before = nil
					statements := f.trace.Statements()
					f.trace.Reset(nil)
					if !hit.Load() {
						t.Fatalf("intended %s fault was not witnessed", point)
					}
					if err != nil {
						t.Fatalf("transient busy must be recovered before acknowledgment: %v", err)
					}
					if attempts != 2 {
						t.Errorf("one-shot busy must use exactly two attempts: %v", statements)
					}
					if kind == "progress" {
						f.assertUncommitted()
						if n := f.scalar("SELECT count(*) FROM task_progress WHERE task_id=? AND notes='mutation progress'", f.taskID); n != 1 {
							t.Errorf("progress must commit exactly once: %d", n)
						}
						if n := f.scalar("SELECT count(*) FROM task_progress WHERE task_id=? AND notes LIKE '%progress_report_failure%'", f.taskID); n != 0 {
							t.Error("recovered busy created failure evidence")
						}
					} else {
						want := map[string]model.TaskStatus{"complete": model.TaskStatusCompleted, "fail": model.TaskStatusBlocked, "escalate": model.TaskStatusEscalated}[kind]
						task, e := f.store.GetTask(t.Context(), f.taskID)
						if e != nil || task.Status != want || task.LockedBy != "" {
							t.Errorf("recovered terminal outcome/lock changed: task=%+v err=%v", task, e)
						}
						if kind == "escalate" && f.scalar("SELECT count(*) FROM pending_escalations WHERE task_id=? AND consumed_at IS NOT NULL", f.taskID) != 1 {
							t.Error("recovered escalation must deliver exactly one outbox intent")
						}
						if n := f.scalar("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_feedback'", f.lease.Run.RunID); n != 1 {
							t.Errorf("terminal feedback must commit exactly once: %d", n)
						}
						f.trace.Reset(nil)
						if err = f.report(t.Context(), kind); err != nil {
							t.Fatalf("identical terminal redelivery refused: %v", err)
						}
						for _, q := range f.trace.Statements() {
							if mutationPoint(q, "lock") || mutationPoint(q, "feedback") {
								t.Errorf("duplicate repeated terminal effects: %s", q)
							}
						}
						f.trace.Reset(nil)
					}
				})
			}
		}
	}
}

func TestMutationPermanentCauses(t *testing.T) {
	for _, kind := range []string{"progress", "complete", "fail", "escalate"} {
		for _, point := range []string{"reservation", "body"} {
			t.Run(kind+"/"+point, func(t *testing.T) {
				f := newMutationBridge(t, false, false)
				target := "lock"
				if point == "reservation" {
					target = point
				} else if kind == "progress" {
					target = "progress"
				}
				fault := &mutationFault{code: 11}
				var hit atomic.Bool
				f.trace.Reset(func(_ context.Context, q string) error {
					if mutationPoint(q, target) && hit.CompareAndSwap(false, true) {
						return fault
					}
					return nil
				})
				err := f.report(t.Context(), kind)
				statements := f.trace.Statements()
				f.trace.Reset(nil)
				if !hit.Load() || err == nil {
					t.Fatalf("permanent control missed fault or acknowledged: hit=%t err=%v", hit.Load(), err)
				}
				if !errors.Is(err, fault) {
					t.Errorf("permanent typed cause must survive protocol mapping: %v", err)
				}
				if mutationCount(statements, "begin") != 1 {
					t.Error("permanent fault must never replay")
				}
				var wire *transport.ProtocolError
				want := "INTERNAL"
				if point == "reservation" {
					want = public.CodeLeaseLost
				} else if kind == "progress" {
					want = daemonproto.CodeReportUnavailable
				}
				if !errors.As(err, &wire) || wire.Code != want || wire.ErrorKind() != "" {
					t.Errorf("permanent failure changed established wire classification: %v", err)
				} else if point == "body" && kind != "progress" && (wire.Message != fault.Error() || len(wire.Details) != 0) {
					t.Errorf("lock cause wrapper changed selected protocol envelope: %+v", wire)
				}
				if kind != "progress" {
					f.assertUncommitted()
				}
			})
		}
	}
}

func TestMutationDualCauseDominance(t *testing.T) {
	for _, pair := range []string{"authority-diagnostic", "reporter-sweep"} {
		for _, permanentFirst := range []bool{false, true} {
			for _, code := range []int{5, 261} {
				t.Run(fmt.Sprintf("%s/permanent-first=%t/%d", pair, permanentFirst, code), func(t *testing.T) {
					f := newMutationBridge(t, false, false)
					busy, permanent := &mutationFault{code: code}, &mutationFault{code: 11}
					first, second := error(busy), error(permanent)
					if permanentFirst {
						first, second = second, first
					}
					a, b, kind := "authority", "diagnostic", "progress"
					if pair == "reporter-sweep" {
						a, b, kind = "pause", "sweep", "escalate"
					}
					var hitsA, hitsB int
					f.trace.Reset(func(_ context.Context, q string) error {
						if mutationPoint(q, a) {
							hitsA++
							return first
						}
						if mutationPoint(q, b) {
							hitsB++
							return second
						}
						return nil
					})
					err := f.report(t.Context(), kind)
					statements := f.trace.Statements()
					f.trace.Reset(nil)
					if hitsA != 1 || hitsB != 1 {
						t.Fatalf("both causal sites must be witnessed once: %d/%d: %v", hitsA, hitsB, statements)
					}
					if !errors.Is(err, permanent) || !errors.Is(err, busy) {
						t.Errorf("both typed causes must survive with permanent dominance: %v", err)
					}
					if mutationCount(statements, "begin") != 1 {
						t.Error("mixed permanent/busy causes must never replay")
					}
					var wire *transport.ProtocolError
					want := public.CodeLeaseLost
					if pair == "reporter-sweep" {
						want = "INTERNAL"
					}
					if !errors.As(err, &wire) || wire.Code != want {
						t.Errorf("dual cause changed primary wire classification: %v", err)
					}
					f.assertUncommitted()
				})
			}
		}
	}
}

func TestMutationPermanentTerminalPrecheck(t *testing.T) {
	for _, kind := range []string{"complete", "fail"} {
		for _, code := range []int{5, 261} {
			t.Run(fmt.Sprintf("%s/%d", kind, code), func(t *testing.T) {
				f := newMutationBridge(t, false, false)
				permanent, busy := &mutationFault{code: 11}, &mutationFault{code: code}
				reads, reporterHits := 0, 0
				f.trace.Reset(func(_ context.Context, q string) error {
					if mutationPoint(q, "task") {
						reads++
						if reads == 2 {
							return permanent
						}
						if reads == 3 {
							reporterHits++
							return busy
						}
					}
					return nil
				})
				err := f.report(t.Context(), kind)
				statements := f.trace.Statements()
				f.trace.Reset(nil)
				if reads < 2 {
					t.Fatal("terminal precheck injection not reached")
				}
				if reporterHits != 0 {
					t.Error("failed terminal precheck must not enter reporter")
				}
				if !errors.Is(err, permanent) {
					t.Errorf("terminal precheck must retain permanent typed cause: %v", err)
				}
				if mutationCount(statements, "begin") != 1 {
					t.Error("permanent terminal precheck must not replay")
				}
				f.assertUncommitted()
			})
		}
	}
}

func TestMutationCommitEntryNoReplay(t *testing.T) {
	for _, kind := range []string{"progress", "complete", "fail", "escalate"} {
		for _, code := range []int{5, 261} {
			t.Run(fmt.Sprintf("%s/%d", kind, code), func(t *testing.T) {
				f := newMutationBridge(t, false, false)
				fault := &mutationFault{code: code}
				f.trace.Reset(func(_ context.Context, q string) error {
					if q == "commit" {
						return fault
					}
					return nil
				})
				err := f.report(t.Context(), kind)
				statements := f.trace.Statements()
				f.trace.Reset(nil)
				if mutationCount(statements, "commit") != 1 || mutationCount(statements, "begin") != 1 {
					t.Errorf("COMMIT entry must veto replay: %v", statements)
				}
				if err == nil || !errors.Is(err, fault) {
					t.Errorf("COMMIT uncertainty must fail closed with typed cause: %v", err)
				}
				f.assertUncommitted()
			})
		}
	}
}

func TestMutationBusyExhaustion(t *testing.T) {
	for _, point := range []string{"begin", "reservation", "progress", "lock", "feedback"} {
		for _, code := range []int{5, 261} {
			t.Run(fmt.Sprintf("%s/%d", point, code), func(t *testing.T) {
				kind := "complete"
				if point == "progress" {
					kind = "progress"
				}
				f := newMutationBridge(t, point == "feedback", false)
				fault := &mutationFault{code: code}
				f.trace.Reset(func(_ context.Context, q string) error {
					if mutationPoint(q, point) {
						return fault
					}
					return nil
				})
				err := f.report(t.Context(), kind)
				statements := f.trace.Statements()
				f.trace.Reset(nil)
				if n := mutationCount(statements, point); n != 4 {
					t.Errorf("persistent busy must exhaust exactly four attempts: got %d", n)
				}
				if err == nil || !errors.Is(err, fault) {
					t.Errorf("busy exhaustion must retain typed cause and refuse acknowledgment: %v", err)
				}
				f.assertUncommitted()
			})
		}
	}
}

func TestMutationTerminalReadControls(t *testing.T) {
	for _, kind := range []string{"complete", "fail"} {
		for _, site := range []string{"precheck", "reporter", "healthy"} {
			t.Run(kind+"/"+site, func(t *testing.T) {
				f := newMutationBridge(t, false, false)
				reads, hits := 0, 0
				f.trace.Reset(func(_ context.Context, q string) error {
					if mutationPoint(q, "task") {
						reads++
						target := 2
						if site == "reporter" {
							target = 3
						}
						if site != "healthy" && reads == target {
							hits++
							return &mutationFault{code: 261}
						}
					}
					return nil
				})
				err := f.report(t.Context(), kind)
				statements := f.trace.Statements()
				f.trace.Reset(nil)
				if site == "healthy" {
					if err != nil || reads < 3 {
						t.Fatalf("healthy terminal precheck/reporter must be reachable: reads=%d err=%v", reads, err)
					}
				} else {
					if hits != 1 {
						t.Fatalf("expected terminal read injection not reached: %v", statements)
					}
					if err != nil || mutationCount(statements, "begin") != 2 {
						t.Fatalf("busy terminal read must roll back and retry once: err=%v statements=%v", err, statements)
					}
				}
			})
		}
	}
}

func TestMutationProgressEvidenceDeadline(t *testing.T) {
	for _, mode := range []string{"expires", "timely", "no-deadline", "early-expiry"} {
		t.Run(mode, func(t *testing.T) {
			f := newMutationBridge(t, false, false)
			permanent := &mutationFault{code: 11}
			ctx := t.Context()
			cancel := func() {}
			if mode != "no-deadline" {
				ctx, cancel = context.WithTimeout(ctx, 150*time.Millisecond)
			}
			defer cancel()
			deadline, hasDeadline := ctx.Deadline()
			inserts := 0
			deadlineMatched := false
			f.trace.Reset(func(sqlctx context.Context, q string) error {
				if !mutationPoint(q, "progress") {
					return nil
				}
				inserts++
				if inserts == 1 {
					if mode == "early-expiry" {
						cancel()
					}
					return permanent
				}
				got, ok := sqlctx.Deadline()
				if hasDeadline {
					deadlineMatched = ok && got.Equal(deadline)
				} else {
					deadlineMatched = ok && time.Until(got) > 9*time.Second && time.Until(got) <= 10*time.Second
				}
				if mode == "expires" {
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			})
			err := f.report(ctx, "progress")
			statements := f.trace.Statements()
			f.trace.Reset(nil)
			if inserts == 0 {
				t.Fatal("primary progress fault not reached")
			}
			if mode != "early-expiry" && (inserts != 2 || !deadlineMatched) {
				t.Errorf("failure evidence must inherit the operation deadline: inserts=%d matched=%t", inserts, deadlineMatched)
			}
			if !errors.Is(err, permanent) {
				t.Errorf("progress evidence path must retain permanent cause: %v", err)
			}
			if mode == "expires" || mode == "early-expiry" {
				if err == nil {
					t.Error("expired evidence must not acknowledge progress")
				}
				if mutationCount(statements, "commit") != 0 {
					t.Error("expired progress must not enter native COMMIT")
				}
			}
			if mutationCount(statements, "begin") != 1 {
				t.Error("nonbusy progress failure must never replay")
			}
			f.assertUncommitted()
		})
	}
}

func TestMutationExportBodyDeadline(t *testing.T) {
	for _, remove := range []bool{false, true} {
		t.Run(fmt.Sprintf("remove=%t", remove), func(t *testing.T) {
			root := t.TempDir()
			s, trace := sqlite.NewRenewalTraceStoreForTest(t, root, true)
			p, err := s.CreateProject(t.Context(), model.CreateProject{Name: "export context"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
			defer cancel()
			deadline, _ := ctx.Deadline()
			hit, matched := false, false
			trace.Reset(func(sqlctx context.Context, q string) error {
				if q == "pragma database_list" {
					hit = true
					got, ok := sqlctx.Deadline()
					matched = ok && got.Equal(deadline)
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			})
			err = s.WithTx(ctx, func(tx storage.Store) error {
				if remove {
					return tx.DeleteProject(ctx, p.ID)
				}
				_, e := tx.CreateProject(ctx, model.CreateProject{Name: "must not export"})
				return e
			})
			statements := trace.Statements()
			trace.Reset(nil)
			if !hit {
				t.Fatal("export setup PRAGMA barrier not reached")
			}
			if !matched {
				t.Error("export PRAGMA must inherit the body deadline")
			}
			if err == nil || mutationCount(statements, "commit") != 0 {
				t.Errorf("expired export body must not commit or acknowledge: %v", err)
			}
			if _, err = s.GetProject(t.Context(), p.ID); err != nil {
				t.Errorf("expired export removal changed committed data: %v", err)
			}
		})
	}
}

func (f *mutationBridge) stateParams(revision uint64, kind string) public.WorkerRunStateParams {
	m := executor.RunStateMutation{Kind: kind}
	if kind == "begin_visit" {
		m.Stage = "work"
	}
	return public.WorkerRunStateParams{WorkerExecutionBinding: f.binding(), Version: 1, Operation: "apply", ExpectedRevision: &revision, Mutation: &m, Digest: executor.RunStateMutationDigest(revision, m)}
}

func (f *mutationBridge) apply(ctx context.Context, revision uint64, kind string) error {
	_, err := f.call(ctx, public.MethodWorkerRunState, f.stateParams(revision, kind))
	return err
}

func (f *mutationBridge) revision() (uint64, error) {
	state, err := runstate.New(filepath.Join(f.root, ".weft", "daemon.db")).ReadStageBinding(f.t.Context(), executor.ArtifactBinding{RunID: f.lease.Run.RunID})
	return state.Revision, err
}

func TestMutationRunStatePhysicalCommitWitness(t *testing.T) {
	for _, code := range []int{5, 261, 11} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f := newMutationBridge(t, false, false)
			if err := f.apply(t.Context(), 0, "init"); err != nil {
				t.Fatal(err)
			}
			fault := &mutationFault{code: code}
			witnessed := false
			f.trace.Reset(func(_ context.Context, q string) error {
				if q == "commit" {
					state, err := runstate.New(filepath.Join(f.root, ".weft", "daemon.db")).ReadStageBinding(t.Context(), executor.ArtifactBinding{RunID: f.lease.Run.RunID})
					if err != nil || state.Revision != 2 || len(state.StageVisits) != 1 || state.StageVisits[0].Stage != "work" {
						return fmt.Errorf("physical Apply contents witness missing: revision=%d err=%w", state.Revision, err)
					}
					witnessed = true
					return fault
				}
				return nil
			})
			err := f.apply(t.Context(), 1, "begin_visit")
			statements := f.trace.Statements()
			f.trace.Reset(nil)
			var wire *transport.ProtocolError
			if !witnessed || mutationCount(statements, "commit") != 1 || !errors.As(err, &wire) || wire.ErrorKind() != "run_state_recovery" {
				t.Errorf("outer fault must follow witnessed physical Apply without replay: witness=%t err=%v", witnessed, err)
			}
			if revision, e := f.revision(); e != nil || revision != 2 {
				t.Errorf("physical Apply must remain committed exactly once: revision=%d err=%v", revision, e)
			}
		})
	}
}

func TestMutationHealthyApplyOverFiveSeconds(t *testing.T) {
	f := newMutationBridge(t, false, false)
	if err := f.apply(t.Context(), 0, "init"); err != nil {
		t.Fatal(err)
	}
	// Initialization is another provider mutation. Measure only the next Apply;
	// its physical RunState BEGIN IMMEDIATE uses a separate, untraced database.
	f.trace.Reset(nil)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	matched := false
	f.wrapper.body = func(bodyctx context.Context, _ storage.Store) error {
		got, ok := bodyctx.Deadline()
		matched = ok && got.Equal(deadline)
		close(entered)
		select {
		case <-release:
			return nil
		case <-bodyctx.Done():
			return bodyctx.Err()
		}
	}
	done, finished := make(chan error, 1), make(chan struct{})
	go func() { defer close(finished); done <- f.apply(ctx, 1, "begin_visit") }()
	defer func() { cancel(); unblock(); <-finished }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("healthy Apply did not reach post-physical barrier: %v", err)
	case <-ctx.Done():
		t.Fatal("Apply barrier not entered")
	}
	timer := time.NewTimer(6 * time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		unblock()
		<-done
		t.Fatal("test deadline expired before six-second preservation control")
	}
	unblock()
	err := <-done
	f.wrapper.body = nil
	statements := f.trace.Statements()
	f.trace.Reset(nil)
	begins := mutationCount(statements, "begin")
	if err != nil || !matched || begins != 1 {
		t.Errorf("healthy non-terminal Apply must retain original permission beyond five seconds: matched=%t err=%v begins=%d", matched, err, begins)
	}
	if revision, e := f.revision(); e != nil || revision != 2 {
		t.Errorf("healthy delayed Apply revision=%d err=%v", revision, e)
	}
}

func TestMutationRunStateMissingMapping(t *testing.T) {
	for _, absent := range []string{"database", "schema", "row"} {
		t.Run(absent, func(t *testing.T) {
			f := newMutationBridge(t, false, false)
			path := filepath.Join(f.root, ".weft", "daemon.db")
			switch absent {
			case "schema":
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "row":
				if err := runstate.New(path).Initialize(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			p := f.stateParams(0, "init")
			p.Operation, p.ExpectedRevision, p.Mutation, p.Digest = "load", nil, nil, ""
			p.RunID = f.lease.Run.RunID
			_, err := f.call(t.Context(), public.MethodWorkerRunState, p)
			var wire *transport.ProtocolError
			if !errors.As(err, &wire) || wire.Code != "NOT_FOUND" || wire.ErrorKind() != "run_state_not_found" {
				t.Fatalf("cold RunState absence must preserve not-found mapping: %v", err)
			}
			if err = f.apply(t.Context(), 0, "init"); err != nil {
				t.Fatalf("not-found must permit initialization: %v", err)
			}
		})
	}
}

func mutationChild(t *testing.T, name string) bool {
	t.Helper()
	if os.Getenv("WEFT_MUTATION_CHILD") == name {
		return true
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, mutationTestExecutable(t), "-test.run=^"+name+"$", "-test.count=1", "-test.timeout=18s")
	cmd.Env = append(os.Environ(), "WEFT_MUTATION_CHILD="+name)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated mutation control failed: %v\n%s", err, out)
	}
	return false
}

func TestMutationRunStateOpenBusy(t *testing.T) {
	if !mutationChild(t, "TestMutationRunStateOpenBusy") {
		return
	}
	for _, operation := range []string{"load", "lookup", "apply"} {
		for _, code := range []int{5, 261} {
			t.Run(fmt.Sprintf("%s/%d", operation, code), func(t *testing.T) {
				f := newMutationBridge(t, false, false)
				if err := f.apply(t.Context(), 0, "init"); err != nil {
					t.Fatal(err)
				}
				contextParams := f.stateParams(0, "init")
				contextParams.Operation, contextParams.ExpectedRevision, contextParams.Mutation, contextParams.Digest = "context", nil, nil, ""
				contextRaw := f.must(public.MethodWorkerRunState, contextParams)
				contextResult, contextErr := public.DecodeWorkerRunStateResult(contextRaw, contextParams)
				if contextErr != nil || contextResult.Context == nil {
					t.Fatalf("RunState context fixture: %v", contextErr)
				}
				stateContext := contextResult.Context
				f.trace.Reset(nil)
				fault := &mutationFault{code: code}
				var armed atomic.Bool
				armed.Store(true)
				modernsqlite.RegisterConnectionHook(func(_ modernsqlite.ExecQuerierContext, dsn string) error {
					location, parseErr := url.Parse(dsn)
					if parseErr == nil && location.Query().Get("mode") == "rw" && strings.Contains(dsn, filepath.Join(stateContext.ScopeID, ".weft", "daemon.db")) && armed.CompareAndSwap(true, false) {
						return fault
					}
					return nil
				})
				p := f.stateParams(1, "begin_visit")
				if operation != "apply" {
					p.Operation, p.ExpectedRevision, p.Mutation, p.Digest = operation, nil, nil, ""
					if operation == "load" {
						p.RunID = f.lease.Run.RunID
					} else {
						scope := executor.ScopeTask{ScopeID: stateContext.ScopeID, Subject: stateContext.Subject}
						p.Scope = &scope
					}
				}
				_, err := f.call(t.Context(), public.MethodWorkerRunState, p)
				statements := f.trace.Statements()
				f.trace.Reset(nil)
				if armed.Load() {
					t.Fatal("real RunState open hook was not reached")
				}
				if operation == "apply" {
					if err == nil || mutationCount(statements, "begin") != 1 {
						t.Errorf("entered Apply must not replay: %v", err)
					}
				} else if err != nil || mutationCount(statements, "begin") != 2 {
					t.Errorf("read-only RunState busy must recover once: %v", err)
				}
				if revision, e := f.revision(); e != nil || revision != 1 {
					t.Errorf("open-fault control changed physical revision: %d %v", revision, e)
				}
			})
		}
	}
}

type mutationLossKey struct{}

func TestMutationRootLossWithValidSQL(t *testing.T) {
	for _, name := range []string{"begin-between-5", "begin-between-261", "between-5", "between-261", "first-callback", "retry-callback-5", "retry-callback-261"} {
		t.Run(name, func(t *testing.T) {
			code := 261
			if strings.HasSuffix(name, "-5") {
				code = 5
			}
			checkpoint := strings.TrimSuffix(strings.TrimSuffix(name, "-261"), "-5")
			f := newMutationBridge(t, false, false)
			if err := f.apply(t.Context(), 0, "init"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			entered, resume := make(chan struct{}), make(chan struct{})
			lossEntered, lossResume := make(chan struct{}), make(chan struct{})
			var resumeOnce, lossOnce, enterOnce sync.Once
			release := func() { resumeOnce.Do(func() { close(resume) }) }
			releaseLoss := func() { lossOnce.Do(func() { close(lossResume) }) }
			f.wrapper.before = func(callctx context.Context) {
				if marked, _ := callctx.Value(mutationLossKey{}).(bool); marked {
					close(lossEntered)
					select {
					case <-lossResume:
					case <-callctx.Done():
					}
				}
			}
			var busy atomic.Bool
			var callbackSQL atomic.Int32
			barrier := func() {
				enterOnce.Do(func() {
					close(entered)
					select {
					case <-resume:
					case <-ctx.Done():
					}
				})
			}
			f.trace.Reset(func(_ context.Context, q string) error {
				if strings.HasPrefix(q, "select task_spec,") {
					callbackSQL.Add(1)
				}
				point := "reservation"
				if checkpoint == "begin-between" {
					point = "begin"
				}
				if checkpoint != "first-callback" && mutationPoint(q, point) && busy.CompareAndSwap(false, true) {
					return &mutationFault{code: code}
				}
				if checkpoint == "between" && q == "rollback" {
					barrier()
				}
				return nil
			})
			if checkpoint == "begin-between" {
				f.wrapper.after = func(callctx context.Context, err error) {
					if marked, _ := callctx.Value(mutationLossKey{}).(bool); !marked && err != nil {
						barrier()
					}
				}
			} else if checkpoint != "between" {
				f.trace.AfterRowsClose(func(_ context.Context, q string) {
					if mutationPoint(q, "authority") {
						barrier()
					}
				})
			}
			done, finished := make(chan error, 1), make(chan struct{})
			go func() { defer close(finished); done <- f.apply(ctx, 1, "begin_visit") }()
			var lossFinished chan struct{}
			defer func() {
				cancel()
				release()
				releaseLoss()
				<-finished
				if lossFinished != nil {
					<-lossFinished
				}
				f.trace.Reset(nil)
			}()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("retry must reach root callback-admission barrier: %v", err)
			case <-ctx.Done():
				t.Fatal("root-admission barrier not reached")
			}
			lossFinished = make(chan struct{})
			loss := public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: f.lease.ExecutionID, TaskID: f.taskID, Lease: f.lease.Run.Lease, Reason: executor.LeaseLossCancelled}, ProcessDrain: &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "root-loss", NotStarted: true, DrainKnown: true}}}}
			go func() {
				defer close(lossFinished)
				_, _ = f.call(context.WithValue(ctx, mutationLossKey{}, true), public.MethodWorkerLeaseLost, loss)
			}()
			select {
			case <-lossEntered:
			case <-ctx.Done():
				t.Fatal("production loss latch not witnessed before SQL")
			}
			release()
			var err error
			select {
			case err = <-done:
			case <-ctx.Done():
				t.Fatal("mutation did not return after explicit root loss")
			}
			statements := f.trace.Statements()
			f.trace.Reset(nil)
			var wire *transport.ProtocolError
			if !errors.As(err, &wire) || wire.Code != public.CodeLeaseLost || wire.Details["reason"] == executor.LeaseLossRenewalUnavailable {
				t.Errorf("root loss must dominate prior busy with definite refusal: %v", err)
			}
			if callbackSQL.Load() != 0 {
				t.Errorf("latched root loss must prevent callback body entry: %d", callbackSQL.Load())
			}
			if (checkpoint == "between" || checkpoint == "begin-between") && mutationCount(statements, "begin") != 1 {
				t.Error("root loss between attempts must prevent another BEGIN")
			}
			leaser := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "holder", f.root, []string{"engine"})
			bound := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{TaskID: f.taskID, ExecutionID: f.lease.ExecutionID, Lease: f.lease.Run.Lease, Run: f.lease.Run})
			if reason, e := leaser.CheckLeaseRef(bound, f.lease.Run.Lease); reason != "" || e != nil {
				t.Errorf("control requires still-valid SQL authority: %s %v", reason, e)
			}
			if revision, e := f.revision(); e != nil || revision != 1 {
				t.Errorf("latched root loss must prevent physical Apply revision: %d %v", revision, e)
			}
		})
	}
}

func TestMutationSuccessCallbacksReleasePool(t *testing.T) {
	if !mutationChild(t, "TestMutationSuccessCallbacksReleasePool") {
		return
	}
	defer mutationCallbackReleaseWatchdog(t)()
	for _, kind := range []string{"complete", "escalate"} {
		t.Run(kind, func(t *testing.T) {
			f := newMutationBridge(t, true, true)
			observed := false
			f.wrapper.start = func(_ context.Context, tx storage.Store) {
				if !sqlite.AfterCommit(tx, func() {
					observed = true
					if f.store.DB().Stats().InUse != 0 {
						t.Fatal("connection must be released before post-commit callbacks")
					}
				}) {
					t.Error("post-commit observation requires concrete transaction")
				}
			}
			if err := f.report(t.Context(), kind); err != nil {
				t.Fatalf("successful terminal callbacks must finish: %v", err)
			}
			f.wrapper.start = nil
			if !observed {
				t.Error("post-commit callback did not run")
			}
			raw, err := os.ReadFile(filepath.Join(f.root, ".weft", "tasks", f.taskID+".json"))
			var mirrored model.Task
			if err != nil || json.Unmarshal(raw, &mirrored) != nil {
				t.Fatalf("export callback did not publish task mirror: %v", err)
			}
			task, err := f.store.GetTask(t.Context(), f.taskID)
			if err != nil || mirrored.Status != task.Status || mirrored.LockedBy != "" {
				t.Errorf("export mirror does not match committed terminal task: %v", err)
			}
			if kind == "escalate" && f.scalar("SELECT count(*) FROM pending_escalations WHERE task_id=? AND consumed_at IS NOT NULL", f.taskID) != 1 {
				t.Error("escalation callback must deliver and consume exactly one intent")
			}
		})
	}
}

func TestMutationAdmittedRetryKeepsPermission(t *testing.T) {
	f := newMutationBridge(t, false, false)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	want, _ := ctx.Deadline()
	var busy atomic.Bool
	f.trace.Reset(func(_ context.Context, q string) error {
		if mutationPoint(q, "reservation") && busy.CompareAndSwap(false, true) {
			return &mutationFault{code: 5}
		}
		return nil
	})
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	matched := false
	f.wrapper.body = func(body context.Context, _ storage.Store) error {
		got, ok := body.Deadline()
		matched = ok && got.Equal(want)
		close(entered)
		select {
		case <-release:
			return nil
		case <-body.Done():
			return body.Err()
		}
	}
	done := make(chan error, 1)
	go func() { defer close(finished); done <- f.report(ctx, "progress") }()
	defer func() { cancel(); unblock(); <-finished }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("busy retry must admit a callback with original permission: %v", err)
	case <-ctx.Done():
		t.Fatal("retry callback not entered")
	}
	timer := time.NewTimer(300 * time.Millisecond)
	defer timer.Stop()
	<-timer.C
	unblock()
	if err := <-done; err != nil || !matched {
		t.Errorf("admitted callback must survive campaign-window expiry: matched=%t err=%v", matched, err)
	}
}

func TestMutationNonretryableFaultControls(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fault error
	}{{"locked", &mutationFault{code: 6}}, {"other-busy-extension", &mutationFault{code: 517}}, {"message-only", errors.New("database is locked (5) (SQLITE_BUSY)")}, {"deadline", context.DeadlineExceeded}, {"canceled", context.Canceled}, {"typed-nil", (*mutationFault)(nil)}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMutationBridge(t, false, false)
			hits := 0
			f.trace.Reset(func(_ context.Context, q string) error {
				if mutationPoint(q, "reservation") {
					hits++
					return tc.fault
				}
				return nil
			})
			err := f.report(t.Context(), "progress")
			f.trace.Reset(nil)
			if hits != 1 || err == nil {
				t.Errorf("noneligible cause must fail closed without replay: hits=%d err=%v", hits, err)
			}
			f.assertUncommitted()
		})
	}
}

type mutationRunReporter struct {
	*commitReporter
	active atomic.Int32
	failed atomic.Int32
}

func (r *mutationRunReporter) Progress(ctx context.Context, token string, percentage int, message string) error {
	r.active.Store(1)
	defer r.active.Store(0)
	return r.commitReporter.Progress(ctx, token, percentage, message)
}

func (r *mutationRunReporter) Complete(ctx context.Context, token string, result executor.RunResult) error {
	r.active.Store(2)
	defer r.active.Store(0)
	return r.commitReporter.Complete(ctx, token, result)
}

func (r *mutationRunReporter) Fail(ctx context.Context, token, reason string) error {
	r.failed.Add(1)
	return r.commitReporter.Fail(ctx, token, reason)
}

type mutationRunEngine struct {
	reporter executor.TaskSource
	entries  atomic.Int32
}

func (e *mutationRunEngine) Execute(ctx context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.entries.Add(1)
	err := executor.ReportProgress(ctx, e.reporter, lease.LeaseToken, 42, "engine progress")
	return gate.StageOutput{}, err
}

func TestMutationBusyComposedRunOnce(t *testing.T) {
	for _, point := range []string{"healthy", "progress", "feedback", "lock"} {
		for _, code := range []int{5, 261} {
			t.Run(fmt.Sprintf("%s/%d", point, code), func(t *testing.T) {
				f := newMutationBridge(t, true, false)
				authority := &commitAuthority{registry: f.registry, returned: make(chan struct{})}
				ready := make(chan struct{})
				close(ready)
				reporter := &mutationRunReporter{commitReporter: &commitReporter{commitAuthority: authority, lost: ready}}
				engine := &mutationRunEngine{reporter: reporter}
				var hit atomic.Bool
				f.trace.Reset(func(_ context.Context, q string) error {
					active := reporter.active.Load()
					wanted := active == 1 && point == "progress" || active == 2 && (point == "feedback" || point == "lock")
					if wanted && mutationPoint(q, point) && hit.CompareAndSwap(false, true) {
						return &mutationFault{code: code}
					}
					return nil
				})
				lease := f.lease.ToTaskLease()
				lease.Workflow = nil
				runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: reporter, Provisioner: &composedRenewalProvisioner{root: t.TempDir()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, Locker: reporter, LockerID: "holder"})
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				observation, err := runner.RunOnce(ctx, worker.RunInput{Lease: lease, Authority: authority, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
				f.trace.Reset(nil)
				if point != "healthy" && !hit.Load() {
					t.Fatal("composed run did not reach intended mutation fault")
				}
				if err != nil || !observation.Terminal.Confirmed || reporter.failed.Load() != 0 || engine.entries.Load() != 1 {
					t.Errorf("transient mutation must not fail the composed run: engine=%d failed=%d confirmed=%t err=%v", engine.entries.Load(), reporter.failed.Load(), observation.Terminal.Confirmed, err)
				}
				if reporter.reports.Load() != 1 {
					t.Errorf("composed run must submit one terminal report: %d", reporter.reports.Load())
				}
			})
		}
	}
}

func TestMutationDuplicateAndFenceControls(t *testing.T) {
	for _, mode := range []string{"duplicate", "changed-kind", "generation", "expiry"} {
		t.Run(mode, func(t *testing.T) {
			f := newMutationBridge(t, true, false)
			if mode == "duplicate" || mode == "changed-kind" {
				if err := f.report(t.Context(), "complete"); err != nil {
					t.Fatal("healthy terminal control", err)
				}
			} else {
				query := "UPDATE task_queue SET lease_generation=lease_generation+1 WHERE id=?"
				if mode == "expiry" {
					query = "UPDATE task_queue SET lease_expires_at='2000-01-01T00:00:00.000000000Z' WHERE id=?"
				}
				if _, err := f.store.DB().ExecContext(t.Context(), query, f.lease.LeaseToken); err != nil {
					t.Fatal(err)
				}
			}
			f.trace.Reset(nil)
			kind := "complete"
			if mode == "changed-kind" {
				kind = "fail"
			}
			err := f.report(t.Context(), kind)
			statements := f.trace.Statements()
			f.trace.Reset(nil)
			if mode == "duplicate" && err != nil || mode != "duplicate" && err == nil {
				t.Errorf("duplicate/fence policy changed for %s: %v", mode, err)
			}
			if mutationCount(statements, "lock") != 0 || mutationCount(statements, "feedback") != 0 {
				t.Error("duplicate or refused fence must not repeat terminal effects")
			}
		})
	}
}

func TestMutationDuplicateLossBeforeAcknowledgment(t *testing.T) {
	f := newMutationBridge(t, false, false)
	if err := f.report(t.Context(), "complete"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	f.trace.Reset(nil)
	f.trace.AfterRowsClose(func(_ context.Context, q string) {
		if mutationPoint(q, "authority") {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	})
	done := make(chan error, 1)
	go func() { defer close(finished); done <- f.report(ctx, "complete") }()
	defer func() { cancel(); unblock(); <-finished; f.trace.Reset(nil) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal("duplicate authority barrier not reached", err)
	case <-ctx.Done():
		t.Fatal("duplicate barrier timed out")
	}
	_, err := f.call(ctx, public.MethodWorkerLeaseLost, public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: f.lease.ExecutionID, TaskID: f.taskID, Lease: f.lease.Run.Lease, Reason: executor.LeaseLossCancelled}})
	if err != nil {
		t.Fatal("settled loss latch must finish without SQL", err)
	}
	unblock()
	if err = <-done; err == nil {
		t.Error("root loss before duplicate acknowledgment must refuse success")
	}
}

func TestMutationUnprovenRollbackNoReplay(t *testing.T) {
	f := newMutationBridge(t, false, false)
	busy, rollback := &mutationFault{code: 261}, &mutationFault{code: 11}
	f.trace.Reset(func(_ context.Context, q string) error {
		if mutationPoint(q, "reservation") {
			return busy
		}
		if q == "rollback" {
			return rollback
		}
		return nil
	})
	err := f.report(t.Context(), "complete")
	statements := f.trace.Statements()
	f.trace.Reset(nil)
	// The fixture's driver deliberately left the native transaction open.
	// This is test cleanup, never a requested production repair or new owner.
	if _, cleanupErr := f.store.DB().ExecContext(t.Context(), "ROLLBACK"); cleanupErr != nil {
		t.Fatal("test could not settle its injected rollback failure", cleanupErr)
	}
	if err == nil || mutationCount(statements, "begin") != 1 || mutationCount(statements, "reservation") != 1 {
		t.Errorf("failed rollback must veto replay: %v", err)
	}
	f.assertUncommitted()
}

func TestMutationTerminalCancellationOwnerUnjoined(t *testing.T) {
	f := newMutationBridge(t, false, false)
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
	defer cancel()
	bodyEntered, bodyRelease := make(chan struct{}), make(chan struct{})
	rollbackEntered, rollbackRelease := make(chan struct{}), make(chan struct{})
	var bodyOnce, rollbackOnce sync.Once
	releaseBody := func() { bodyOnce.Do(func() { close(bodyRelease) }) }
	releaseRollback := func() { rollbackOnce.Do(func() { close(rollbackRelease) }) }
	f.wrapper.body = func(body context.Context, _ storage.Store) error {
		close(bodyEntered)
		<-body.Done()
		<-bodyRelease
		return nil
	}
	f.trace.Reset(func(_ context.Context, q string) error {
		if q == "rollback" {
			close(rollbackEntered)
			<-rollbackRelease
		}
		return nil
	})
	done, finished := make(chan error, 1), make(chan struct{})
	go func() { defer close(finished); done <- f.report(ctx, "complete") }()
	defer func() {
		cancel()
		releaseBody()
		releaseRollback()
		<-finished
		f.trace.Reset(nil)
		f.wrapper.body = nil
		f.assertUncommitted()
	}()
	select {
	case <-bodyEntered:
	case err := <-done:
		t.Fatal("terminal body did not reach cancellation barrier", err)
	case <-ctx.Done():
		t.Fatal("terminal body entry timed out")
	}
	select {
	case <-rollbackEntered:
	case <-ctx.Done():
		t.Fatal("terminal cancellation rollback not entered")
	}
	releaseBody()
	select {
	case err := <-done:
		if err == nil {
			t.Error("expired terminal body must not acknowledge")
		}
	case <-time.After(time.Second):
		releaseRollback()
		<-done
		t.Fatal("terminal request must return before background rollback release")
	}
}

func TestMutationRetainedHoldDigestFence(t *testing.T) {
	f := newMutationBridge(t, false, false)
	p := public.WorkerFailParams{WorkerExecutionBinding: f.binding(), LeaseToken: f.lease.LeaseToken, Reason: "original failure", ProcessDrain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}}
	if _, err := f.call(t.Context(), public.MethodWorkerFail, p); err != nil {
		t.Fatal("retained-hold terminal control", err)
	}
	if _, err := f.call(t.Context(), public.MethodWorkerFail, p); err != nil {
		t.Fatal("identical retained-hold receipt must replay", err)
	}
	p.Reason = "changed failure"
	if _, err := f.call(t.Context(), public.MethodWorkerFail, p); err == nil {
		t.Error("changed process-hold digest must refuse terminal redelivery")
	}
}

func TestMutationRetryRechecksSQLFence(t *testing.T) {
	for _, mode := range []string{"generation", "expiry"} {
		t.Run(mode, func(t *testing.T) {
			f := newMutationBridge(t, false, false)
			var busy, changed atomic.Bool
			f.trace.Reset(func(_ context.Context, q string) error {
				if mutationPoint(q, "reservation") && busy.CompareAndSwap(false, true) {
					return &mutationFault{code: 261}
				}
				return nil
			})
			f.wrapper.after = func(ctx context.Context, err error) {
				if err != nil && changed.CompareAndSwap(false, true) {
					query := "UPDATE task_queue SET lease_generation=lease_generation+1 WHERE id=?"
					if mode == "expiry" {
						query = "UPDATE task_queue SET lease_expires_at='2000-01-01T00:00:00.000000000Z' WHERE id=?"
					}
					if _, e := f.store.DB().ExecContext(ctx, query, f.lease.LeaseToken); e != nil {
						t.Error("test could not change SQL fence after rollback", e)
					}
				}
			}
			err := f.report(t.Context(), "progress")
			statements := f.trace.Statements()
			f.trace.Reset(nil)
			want := executor.LeaseLossRenewalRefused
			if mode == "expiry" {
				want = executor.LeaseLossExpired
			}
			var wire *transport.ProtocolError
			if !changed.Load() || !errors.As(err, &wire) || wire.Code != public.CodeLeaseLost || wire.Details["reason"] != want {
				t.Errorf("next attempt must sample SQL fence after writer reservation: %v", err)
			}
			if mutationCount(statements, "progress") != 0 {
				t.Error("stale retry must not enter progress callback")
			}
		})
	}
}
