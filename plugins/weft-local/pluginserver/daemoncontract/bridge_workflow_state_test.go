package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	publicproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

type workflowStateSource struct {
	h                    *servertest.WorkerHarness
	states, snapshots    []string
	refused              error
	refusedStatus        model.TaskStatus
	fails, completes     int
	progressAfterRefusal bool
	onComplete           func()
}

func (s *workflowStateSource) AckTask(_ context.Context, token string) error {
	return responseError(s.h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: token}))
}

func (s *workflowStateSource) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	return responseError(s.h.Call("worker_gate_evaluation", hostGateEvaluationParams{Record: record}))
}

// Forward the actual execution edge through the production stdio handler.
func (s *workflowStateSource) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	resp := s.h.Call("worker_workflow_state", map[string]string{"lease_token": token, "from": from, "state": state})
	err := daemonproto.DecodeProgressReportError(ctx, responseError(resp))
	var taskID string
	if err := s.h.Store.DB().QueryRow(`SELECT task_id FROM task_queue WHERE id=?`, token).Scan(&taskID); err != nil {
		return err
	}
	row, getErr := s.h.TaskSvc.Get(ctx, taskID)
	if getErr != nil {
		return getErr
	}
	if err != nil {
		s.refused = err
		s.refusedStatus = row.Status
		return err
	}
	var echo struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(resp.Result, &echo); err != nil {
		return err
	}
	if echo.State != state {
		return errors.New("workflow state echo mismatch")
	}
	s.states = append(s.states, state)
	s.snapshots = append(s.snapshots, string(row.Status))
	if row.ClaimedBy != servertest.WorkerID {
		s.h.T.Errorf("state entry lost owner: %+v", row)
	}
	return nil
}
func (s *workflowStateSource) Progress(ctx context.Context, token string, pct int, msg string) error {
	if s.refused != nil {
		s.progressAfterRefusal = true
	}
	return daemonproto.DecodeProgressReportError(ctx, responseError(s.h.Call("worker_progress", hostProgressParams{LeaseToken: token, Percentage: pct, Message: msg})))
}
func (s *workflowStateSource) Fail(_ context.Context, token, reason string) error {
	s.fails++
	return responseError(s.h.Call("worker_fail", hostFailParams{LeaseToken: token, Reason: reason}))
}
func (s *workflowStateSource) Complete(_ context.Context, token string, result executor.RunResult) error {
	s.completes++
	err := responseError(s.h.Call("worker_complete", hostCompleteParams{LeaseToken: token, Result: result}))
	if err == nil && s.onComplete != nil {
		s.onComplete()
	}
	return err
}
func (s *workflowStateSource) Escalate(context.Context, string, executor.EscalationEvent) error {
	return errors.New("unexpected escalation")
}

type workflowStateEngine struct {
	run func(executor.TaskLease) error
}

func (e workflowStateEngine) Execute(_ context.Context, l executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{}, e.run(l)
}

func newWorkflowStateRun(t *testing.T, declared ...bool) (*servertest.WorkerHarness, *workflowStateSource, *executor.TaskLease) {
	t.Helper()
	h := servertest.NewWorkerHarness(t)
	if len(declared) != 0 && !declared[0] {
		registerLegacyTestWorker(h, t)
	} else {
		registerTestWorker(h, t)
	}
	ctx := context.Background()
	proj, err := service.NewProjectService(h.Store).Create(ctx, model.CreateProject{Name: "state-entry"})
	if err != nil {
		t.Fatal(err)
	}
	rel, err := service.NewReleaseService(h.Store).Create(ctx, model.CreateRelease{ProjectID: proj.ID, Name: "active", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	row, err := h.TaskSvc.Create(ctx, model.CreateTask{ProjectID: proj.ID, ReleaseID: rel.ID, Title: "design origin", Status: "needs_design"}, activeReleaseFixtureApproval("in_progress"))
	if err != nil {
		t.Fatal(err)
	}
	bundled, err := workflows.Bundled()
	if err != nil {
		t.Fatal(err)
	}
	wf := &executor.WorkflowSpec{ProcessName: model.TaskProcessName, ProcessYAML: string(stateGateFixtureWorkflow(bundled[model.TaskProcessName])), StartState: "needs_design", TargetState: "completed"}
	if wf.ProcessYAML == "" {
		t.Fatal("missing stock workflow")
	}
	payload := servertest.MustEncodeQueuePayload(t, queuepayload.Spec{TaskSpec: json.RawMessage(`{"task":{"description":"state entry test"}}`), RequiredEngine: "test", Workflow: wf})
	if err := h.Leaser.Enqueue(ctx, sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: row.ID, RawPayload: payload}); err != nil {
		t.Fatal(err)
	}
	var wire hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", publicproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &wire); err != nil {
		t.Fatal(err)
	}
	source := &workflowStateSource{h: h}
	if err := source.AckTask(ctx, wire.LeaseToken); err != nil {
		t.Fatal(err)
	}
	claimed, err := h.TaskSvc.Get(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.Status != model.TaskStatusClaimed {
		t.Fatalf("normal design claim failed: %+v", claimed)
	}
	return h, source, &executor.TaskLease{Run: wire.Run, TaskID: row.ID, ExecutionID: wire.ExecutionID, LeaseToken: wire.LeaseToken, LeaseGeneration: wire.LeaseGeneration, LeaseTimeout: wire.LeaseTimeout, RequiredEngine: "test", TaskSpec: json.RawMessage(`{"task":{"description":"state entry test"}}`), Workflow: wf}
}
func runWorkflowState(t *testing.T, h *servertest.WorkerHarness, source *workflowStateSource, lease *executor.TaskLease, run func(executor.TaskLease) error) error {
	t.Helper()
	runner := worker.NewWorkflowRunner(source, func(string) (executor.RuntimeEngine, error) { return workflowStateEngine{run}, nil }, progressTestWorkspace{h.Root}, progressTestGates{})
	return runner.RunWorkflow(context.Background(), lease)
}

var errDesignObserved = errors.New("design observed; stop before gate")

func TestWorkflowState_DesignOriginNoApproval_DaemonRun(t *testing.T) {
	h, source, lease := newWorkflowStateRun(t)
	designCalls := 0
	err := runWorkflowState(t, h, source, lease, func(l executor.TaskLease) error {
		designCalls++
		row, getErr := h.TaskSvc.Get(context.Background(), l.TaskID)
		if getErr != nil {
			return getErr
		}
		if row.Status != model.TaskStatusNeedsDesign {
			t.Errorf("design execution observed %s; want needs_design before implementation", row.Status)
		}
		if !strings.Contains(string(l.TaskSpec), "DESIGN stage") {
			t.Error("missing design prompt")
		}
		return errDesignObserved
	})
	if !errors.Is(err, errDesignObserved) || designCalls != 1 || source.fails != 0 {
		t.Fatalf("design refused before approval: err=%v executions=%d fails=%d", err, designCalls, source.fails)
	}
}
func TestWorkflowState_ImplementationEntryWithoutApprovalRefused(t *testing.T) {
	h, source, lease := newWorkflowStateRun(t)
	implemented := 0
	err := runWorkflowState(t, h, source, lease, func(l executor.TaskLease) error {
		if !strings.Contains(string(l.TaskSpec), "DESIGN stage") {
			implemented++
		}
		return nil
	})
	if implemented != 0 {
		t.Errorf("implementation executed without an approved design; want refused state entry")
	}
	var report *executor.ProgressReportError
	if !errors.As(err, &report) || report.Outcome != "refused" || !strings.Contains(err.Error(), "approved design") {
		t.Errorf("want approved-design refused entry, got %v", err)
	}
	if source.fails != 1 || source.completes != 0 || source.progressAfterRefusal {
		t.Errorf("expected one Fail and no later progress/Complete; fails=%d completes=%d progress=%v", source.fails, source.completes, source.progressAfterRefusal)
	}
	if source.refusedStatus != model.TaskStatusClaimed {
		t.Errorf("entry refusal storage = %s, want claimed before Fail", source.refusedStatus)
	}
	receipts, receiptErr := h.Store.ListTaskProgress(context.Background(), storage.TaskProgressFilter{TaskID: lease.TaskID})
	if receiptErr != nil {
		t.Fatal(receiptErr)
	}
	foundReceipt := false
	for _, receipt := range receipts {
		if strings.Contains(receipt.Notes, "progress_report_failure") && strings.Contains(receipt.Notes, "workflow_state") && strings.Contains(receipt.Notes, "in_progress") && strings.Contains(receipt.Notes, "refused") {
			foundReceipt = true
		}
	}
	if !foundReceipt {
		t.Error("refused workflow entry missing durable failure receipt")
	}
	row, getErr := h.TaskSvc.Get(context.Background(), lease.TaskID)
	if getErr != nil {
		t.Fatal(getErr)
	}
	if row.Status != model.TaskStatusBlocked || row.ClaimedBy != "" {
		t.Errorf("ordinary Fail did not block and clear claim: %+v", row)
	}
	var disposition string
	if err := h.Store.DB().QueryRowContext(context.Background(), "SELECT status FROM task_queue WHERE task_id = ?", lease.TaskID).Scan(&disposition); err != nil {
		t.Fatal(err)
	}
	if disposition != "failed" {
		t.Errorf("queue disposition = %s, want failed", disposition)
	}
}
func TestWorkflowState_ApprovedReviewProceeds(t *testing.T) {
	h, source, lease := newWorkflowStateRun(t)
	implemented := 0
	err := runWorkflowState(t, h, source, lease, func(l executor.TaskLease) error {
		if strings.Contains(string(l.TaskSpec), "DESIGN stage") {
			return attestWorkerDesign(t, h.Store, h.TaskSvc, l.TaskID, servertest.WorkerID)
		}
		implemented++
		return nil
	})
	if err != nil || implemented != 1 || source.completes != 1 || source.fails != 0 {
		t.Fatalf("approved review did not proceed: err=%v implement=%d complete=%d fail=%d", err, implemented, source.completes, source.fails)
	}
}
func TestWorkflowState_StorageTracksStages(t *testing.T) {
	h, source, lease := newWorkflowStateRun(t)
	if err := runWorkflowState(t, h, source, lease, func(l executor.TaskLease) error {
		if strings.Contains(string(l.TaskSpec), "DESIGN stage") {
			return attestWorkerDesign(t, h.Store, h.TaskSvc, l.TaskID, servertest.WorkerID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"needs_design", "design_ready", "ready_for_implementation", "claimed", "in_progress"} {
		found := false
		observed := want
		if want == "design_ready" {
			observed = "ready_for_implementation"
		}
		for i, state := range source.states {
			if state == want && source.snapshots[i] == observed {
				found = true
			}
		}
		if !found {
			t.Errorf("storage never tracked entered workflow state %s: states=%v storage=%v", want, source.states, source.snapshots)
		}
	}
	rows, err := h.Store.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: lease.TaskID})
	if err != nil {
		t.Fatal(err)
	}
	for _, edge := range [][2]string{{"claimed", "needs_design"}, {"needs_design", "design_ready"}, {"design_ready", "ready_for_implementation"}, {"ready_for_implementation", "claimed"}, {"claimed", "in_progress"}} {
		count := 0
		for _, r := range rows {
			if r.FromStatus == edge[0] && r.ToStatus == edge[1] {
				count++
			}
		}
		if count != 1 {
			t.Errorf("edge %s -> %s count=%d, want once", edge[0], edge[1], count)
		}
	}
	for _, observation := range []string{"verified", "reviewing", "completed"} {
		seen := false
		for i, state := range source.states {
			if state == observation {
				seen = true
				if source.snapshots[i] != "in_progress" {
					t.Errorf("observation %s prematurely changed storage to %s", state, source.snapshots[i])
				}
			}
		}
		if !seen {
			t.Errorf("missing no-change observation %s", observation)
		}
	}
	var sequence []string
	for _, row := range rows {
		edge := row.FromStatus + "->" + row.ToStatus
		if row.ActionAudit != nil && row.ActionAudit.RunEntry != "" {
			check := row.ActionAudit.ReleaseCheck
			if row.ActionAudit.Event != "release_checked_work" || check == nil ||
				check.Outcome != "passed" || check.Status != "in_progress" {
				t.Fatalf("workflow run entry did not record a successful release check: %+v", row.ActionAudit)
			}
			edge += " (dispatch entry)"
		}
		sequence = append(sequence, edge)
	}
	// The unchanged-status rows are the traversal history #379 records for already-satisfied workflow edges.
	wanted := []string{
		"needs_design->claimed",
		"claimed->claimed (dispatch entry)",
		"claimed->needs_design",
		"needs_design->design_ready",
		"design_ready->ready_for_implementation",
		"ready_for_implementation->ready_for_implementation",
		"ready_for_implementation->ready_for_implementation",
		"ready_for_implementation->claimed",
		"claimed->in_progress",
		"in_progress->in_progress",
		"in_progress->in_progress",
		"in_progress->completed",
	}
	if strings.Join(sequence, ",") != strings.Join(wanted, ",") {
		t.Errorf("lifecycle sequence = %v, want %v", sequence, wanted)
	}
	completed, err := h.TaskSvc.Get(context.Background(), lease.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if completed.Status != model.TaskStatusCompleted || completed.ClaimedBy != "" {
		t.Errorf("Complete did not own terminal cleanup: %+v", completed)
	}

}
func TestLogProgress_DoesNotTransition(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusClaimed, model.TaskStatusInProgress} {
		t.Run(string(status), func(t *testing.T) {
			h, _, lease := newWorkflowStateRun(t)
			if status == model.TaskStatusInProgress {
				if _, err := h.TaskSvc.TransitionTask(context.Background(), lease.TaskID, service.TaskTransitionCommand{Status: status, Reason: "progress fixture"}); err != nil {
					t.Fatal(err)
				}
			}
			row, err := h.TaskSvc.LogProgress(context.Background(), lease.TaskID, servertest.WorkerID, 10, "ordinary progress")
			if err != nil {
				t.Fatal(err)
			}
			if row.Status != status {
				t.Errorf("LogProgress changed %s to %s; want status-neutral progress", status, row.Status)
			}
		})
	}
}

// The existing progress-refusal fixture accepts entry to isolate progress failure.
// New state-entry tests use workflowStateSource, which calls the actual producer.
func (*progressStdioSource) EnterWorkflowState(context.Context, string, string, string) error {
	return nil
}

func TestWorkflowState_LifecycleProducerEnforcesApproval(t *testing.T) {
	t.Parallel()
	h := newLifecycleTestHarness(t)
	ctx := context.Background()
	project, err := h.projSvc.Create(ctx, model.CreateProject{Name: "lifecycle entry"})
	if err != nil {
		t.Fatal(err)
	}
	rel, err := h.relSvc.Create(ctx, model.CreateRelease{ProjectID: project.ID, Name: "active", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	row, err := h.taskSvc.Create(ctx, model.CreateTask{ProjectID: project.ID, ReleaseID: rel.ID, Title: "needs design", Status: "needs_design"}, activeReleaseFixtureApproval("in_progress"))
	if err != nil {
		t.Fatal(err)
	}
	grant := func() publicproto.SchedulerAcquisition {
		a, _, e := h.store.GrantSchedulerAcquisition(ctx, row.ID, h.root, "daemon", time.Minute, time.Now, func(tx storage.Store) error {
			_, e := h.taskSvc.InTransaction(tx).Claim(ctx, row.ID, "daemon")
			return e
		})
		if e != nil {
			t.Fatal(e)
		}
		return a
	}
	acquisition := grant()
	from := ""
	for _, state := range []string{"needs_design", "design_ready", "ready_for_implementation", "claimed"} {
		if err := h.applyScheduler(acquisition, publicproto.SchedulerLifecycleCommand{Kind: "workflow_state", From: &from, State: &state}); err != nil {
			t.Fatalf("design entry %s refused: %v", state, err)
		}
		from = state
	}
	state := "in_progress"
	err = h.applyScheduler(acquisition, publicproto.SchedulerLifecycleCommand{Kind: "workflow_state", From: &from, State: &state})
	if err == nil || !strings.Contains(err.Error(), "approved design") {
		t.Fatalf("implementation must refuse missing approval: %v", err)
	}
	// Independent design attestation follows a completed scheduler release, so it
	// cannot borrow that holder's proof. The approved task is then reacquired.
	if _, err = h.store.UpdateSchedulerAcquisition(ctx, acquisition, publicproto.MethodSchedulerNack, 0, time.Now, func(tx storage.Store) error {
		_, e := h.taskSvc.InTransaction(tx).Release(ctx, row.ID, "daemon", "design review handoff")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = h.taskSvc.TransitionTask(ctx, row.ID, service.TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, ChangedBy: "daemon"}); err != nil {
		t.Fatal(err)
	}
	if err = attestWorkerDesign(t, h.store, h.taskSvc, row.ID, "daemon"); err != nil {
		t.Fatal(err)
	}
	acquisition = grant()
	from = "claimed"
	if err = h.applyScheduler(acquisition, publicproto.SchedulerLifecycleCommand{Kind: "workflow_state", From: &from, State: &state}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkflowState_AttestedDesignToolsAdvanceBeforeReceipt(t *testing.T) {
	h, source, lease := newWorkflowStateRun(t)
	ctx := context.Background()
	err := runWorkflowState(t, h, source, lease, func(l executor.TaskLease) error {
		if !strings.Contains(string(l.TaskSpec), "DESIGN stage") {
			return nil
		}
		if err := attestWorkerDesign(t, h.Store, h.TaskSvc, l.TaskID, servertest.WorkerID); err != nil {
			return err
		}
		row, err := h.TaskSvc.Get(ctx, l.TaskID)
		if err != nil {
			return err
		}
		if row.Status != model.TaskStatusReadyForImplementation {
			t.Errorf("design tooling did not advance: %s", row.Status)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	history, err := h.Store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: lease.TaskID})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range history {
		if row.FromStatus == "ready_for_implementation" && (row.ToStatus == "needs_design" || row.ToStatus == "design_ready") {
			t.Error("state receipt rewound design tools")
		}
	}
}

type workflowStateLeaser struct {
	h     *servertest.WorkerHarness
	first *executor.TaskLease
	polls int
}

func (l *workflowStateLeaser) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	l.polls++
	if l.first != nil {
		first := l.first
		l.first = nil
		return first, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resp := l.h.Call("worker_lease", publicproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(l.h.T), RunContractVersion: daemonproto.RunContractVersion})
	if resp.Error != nil {
		return nil, executor.ErrNoTasks
	}
	var wire hostPluginWorkerLease
	if err := json.Unmarshal(resp.Result, &wire); err != nil {
		return nil, err
	}
	lease := wire.ToTaskLease()
	return &lease, nil
}
func TestWorkflowState_DaemonWorkerKeepsPollingAfterRefusal(t *testing.T) {
	h, source, lease := newWorkflowStateRun(t, false)
	// AC 9: preserve the original undeclared-provider refusal/polling control.
	second := h.SeedTask(json.RawMessage(`{"task":{"description":"independent flat run"}}`), executor.TaskContract{}, "test", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	source.onComplete = cancel
	leaser := &workflowStateLeaser{h: h, first: lease}
	implemented := 0
	engine := workflowStateEngine{run: func(l executor.TaskLease) error {
		if l.TaskID == lease.TaskID && !strings.Contains(string(l.TaskSpec), "DESIGN stage") {
			implemented++
		}
		return nil
	}}
	loop := worker.NewWorkerLoop(leaser, source, workflowRenewLifecycle{h}, func(string) (executor.RuntimeEngine, error) { return engine, nil }, progressTestWorkspace{h.Root}, progressTestGates{}, worker.WorkerIdentity{Engines: []string{"codex", "engine"}}, 1, time.Millisecond, time.Millisecond)
	if err := loop.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if source.fails != 1 || source.completes != 1 || leaser.polls < 2 || implemented != 0 {
		t.Fatalf("worker did not fail once and keep polling: fail=%d complete=%d polls=%d implementation=%d", source.fails, source.completes, leaser.polls, implemented)
	}
	row, err := h.TaskSvc.Get(context.Background(), second)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != model.TaskStatusCompleted {
		t.Errorf("second lease not completed: %s", row.Status)
	}
}

func TestWorkflowState_CustomBindingProducerRefused(t *testing.T) {
	h, source, lease := newWorkflowStateRun(t)
	ctx := context.Background()
	row, err := h.TaskSvc.Get(ctx, lease.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	planned := "planned"
	if _, err := h.Store.UpdateRelease(ctx, row.ReleaseID, model.UpdateRelease{Status: &planned}); err != nil {
		t.Fatal(err)
	}
	const definition = `process: {name: custom-entry}
initial: prepared
states:
 - {name: prepared}
 - {name: working, executor_action: execute}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: prepared, to: [working]}
 - {from: working, to: [checked]}
preconditions:
 - transition: {from: prepared, to: working}
   check: release_in_progress
`
	if err := os.MkdirAll(filepath.Join(h.Root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.Root, ".weft", "process.yaml"), []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}
	lease.Workflow = &executor.WorkflowSpec{ProcessName: "custom-entry", ProcessYAML: definition, StartState: "prepared", TargetState: "checked"}
	executed := 0
	err = runWorkflowState(t, h, source, lease, func(executor.TaskLease) error { executed++; return nil })
	var report *executor.ProgressReportError
	if !errors.As(err, &report) || report.Outcome != executor.ProgressReportRefused || !strings.Contains(err.Error(), `still in "planned"`) {
		t.Fatalf("custom predicate refusal did not cross the wire: %v", err)
	}
	if executed != 0 || source.fails != 1 || source.completes != 0 {
		t.Fatalf("refused producer executed=%d fails=%d completes=%d", executed, source.fails, source.completes)
	}
}

func TestWorkflowState_StockImplementationPoolDispatchAdmitted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	ctx := context.Background()
	session := startDaemonStdioSession(t, func(r *pluginserver.Registry, p *weftlocal.Plugin) ([]string, error) {
		dispatch, err := pluginserver.RegisterDaemonDispatchMCPHandlers(r, p)
		if err != nil {
			return nil, err
		}
		locks, err := pluginserver.RegisterDaemonLockHandlers(r, p)
		if err != nil {
			return nil, err
		}
		return pluginserver.MergeComponents(pluginserver.MergeComponents(dispatch, locks), pluginserver.RegisterDaemonWorkerHandlers(r, p)), nil
	})
	dh := &dispatchMCPTestHarness{daemonStdioSession: session}
	id := dh.seedTask(t, "already working", model.TaskStatusNeedsDesign)
	if err := attestWorkerDesign(t, session.store, session.taskSvc, id, servertest.WorkerID); err != nil {
		t.Fatal(err)
	}
	if _, err := session.taskSvc.Claim(ctx, id, servertest.WorkerID); err != nil {
		t.Fatal(err)
	}
	if _, err := session.taskSvc.TransitionTask(ctx, id, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "earlier guarded arrival"}); err != nil {
		t.Fatal(err)
	}
	result, queue, _ := lateEntryEnqueue(t, dh, id, true)
	// An artifact declaration behind a proven revision edge does not refuse
	// an already-approved implementation start (KB dad785d8).
	if result.IsError || queue.calls != 1 || queue.request.Workflow == nil || queue.request.Workflow.StartState != "in_progress" {
		t.Fatalf("stock implementation was refused: result=%+v queue=%+v", result, queue)
	}
}

func (l *workflowStateLeaser) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	raw, _ := json.Marshal(publicproto.BindingFromContext(ctx))
	reply, err := l.h.Registry.HandleRequest(ctx, "fixture-renew", daemonproto.ComponentDaemon, publicproto.MethodWorkerRenew, raw)
	if err != nil {
		return worker.LeaseRenewal{}, cli.MapPluginWorkerError(ctx, err)
	}
	var ack worker.LeaseRenewal
	err = json.Unmarshal(reply, &ack)
	return ack, err
}

type workflowRenewLifecycle struct{ h *servertest.WorkerHarness }

func (l workflowRenewLifecycle) Register(context.Context, worker.WorkerIdentity) (worker.RegisterResponse, error) {
	response := l.h.Call(daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: servertest.WorkerIdentity()})
	if response.Error != nil {
		return worker.RegisterResponse{}, response.Error
	}
	var reply worker.RegisterResponse
	err := json.Unmarshal(response.Result, &reply)
	return reply, err
}
func (workflowRenewLifecycle) Heartbeat(context.Context) (worker.HeartbeatResponse, error) {
	return worker.HeartbeatResponse{OK: true}, nil
}
func (workflowRenewLifecycle) Close() error { return nil }

const workerAttestationContent = `<problem_analysis>context</problem_analysis><proposed_solution>existing solution<alternatives_considered>other</alternatives_considered></proposed_solution><implementation_plan>implement<phases>test</phases></implementation_plan><technical_decisions>reuse</technical_decisions><testing_strategy>verify</testing_strategy><risk_assessment>compatibility</risk_assessment>`

func attestWorkerDesign(t *testing.T, store *sqlite.SQLiteStore, tasks *service.TaskService, taskID, author string) error {
	t.Helper()
	ctx := context.Background()
	designs := service.NewDesignService(store, service.WithTaskLifecyclePort(tasks), service.WithReviewResultStore(store))
	design, err := designs.Create(ctx, model.CreateDesign{TaskID: taskID, Content: workerAttestationContent, Author: author})
	if err != nil {
		return err
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	structural, err := designgate.NewDesignReviewPipeline("local", service.NewKnowledgeService(store).SearchDesignDecisions).Run(ctx, designgate.DesignInput{Document: designgate.ParseSections(design.Content), TaskID: taskID, ProjectID: task.ProjectID})
	if err != nil {
		return err
	}
	receipt, err := service.NewReviewResultService(store).RecordStructuralDesignReview(ctx, design, structural)
	if err != nil {
		return err
	}
	_, err = service.NewDesignAttestationService(store, tasks).Attest(ctx, service.DesignAttestationCommand{TaskID: taskID, StructuralReviewID: receipt.ID, ReviewerID: "independent-reviewer", ReviewerKind: "agent", Verdict: "APPROVED"})
	return err
}
