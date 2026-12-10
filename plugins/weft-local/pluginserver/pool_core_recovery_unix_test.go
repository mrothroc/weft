//go:build unix

package pluginserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	coord "wefthq.dev/weft/core/plugin/poolcoordproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/poolbackend"
	"wefthq.dev/weft/internal/daemon/poolstore"
	hostexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/testutil/pooltest"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

var errPoolReplyLost = errors.New("pool recovery fixture lost the reply")

func TestPoolLostRepliesRecovery(t *testing.T) {
	t.Run("durable_reservation", func(t *testing.T) { testLostPoolSubmission(t, true) })
	t.Run("provisional_core_acceptance", func(t *testing.T) { testLostPoolSubmission(t, false) })
	t.Run("plugin_task_effect", func(t *testing.T) { testLostPoolTerminal(t, coord.KindComplete) })
	t.Run("core_settlement", func(t *testing.T) { testLostPoolTerminal(t, coord.KindRelease) })
	t.Run("expired_task_effect", testExpiredPoolTerminal)
}

func testLostPoolSubmission(t *testing.T, reserveFirst bool) {
	f := newCorePoolFixture(t)
	ctx := t.Context()
	input := dispatch.EnqueueInput{AdmissionKey: "lost-pool-submission", TaskID: f.taskID, Prompt: "restart dispatch", Executor: poolFixtureEngine}
	var reserveRequest, reserveReply json.RawMessage
	var provisional poolstore.Run
	var intercept func(mcp.DaemonInvoke) mcp.DaemonInvoke
	if reserveFirst {
		intercept = func(next mcp.DaemonInvoke) mcp.DaemonInvoke {
			return func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				reply, err := next(ctx, method, raw)
				if method == public.MethodWorkSessionReserve && err == nil {
					reserveRequest, reserveReply = bytes.Clone(raw), bytes.Clone(reply)
					return nil, errPoolReplyLost
				}
				return reply, err
			}
		}
	} else {
		invoke := f.coordination.Invoke
		f.coordination.Invoke = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			if method == coord.MethodPoolTaskContract {
				runs, err := f.store.InspectTask(ctx, f.taskID)
				poolFixtureOK(t, "read durable provisional acceptance", err)
				if len(runs) == 1 && runs[0].Status == "provisional" {
					provisional = runs[0]
					return nil, errPoolReplyLost
				}
			}
			return invoke(ctx, method, raw)
		}
	}
	initial, _ := recoveryDispatch(f, intercept)
	prepared, err := initial.PrepareEnqueue(ctx, input, dispatch.ConfigSnapshot{})
	if reserveFirst {
		if err == nil || len(reserveReply) == 0 {
			t.Fatalf("durable reservation reply was not lost: prepare err=%v", err)
		}
	} else {
		poolFixtureOK(t, "prepare dispatch before provisional acceptance", err)
		// A crash leaves this prepared handle without a finalizer.
		if _, err := prepared.Submit(ctx); err == nil || provisional.RowKey == "" {
			t.Fatalf("provisional acceptance reply was not lost: submit err=%v", err)
		}
	}
	setup := f.provider.Store().(*sqlite.SQLiteStore).DB()
	var originalSession string
	poolFixtureOK(t, "read original durable preparation", setup.QueryRowContext(ctx,
		`SELECT session_id FROM dispatch_session_reservations WHERE task_id=?`, f.taskID).Scan(&originalSession))
	assertPoolCount(t, setup, 1, "pre-crash preparation", `SELECT count(*) FROM dispatch_session_reservations WHERE task_id=?`, f.taskID)
	pending, err := f.store.ListUnsettled(ctx)
	poolFixtureOK(t, "read intents at submission checkpoint", err)
	if len(pending) != 0 {
		t.Fatalf("submission checkpoint has %d intents before an adoption could be sent", len(pending))
	}

	recoverers := reopenPoolRecovery(f)
	var services [2]*dispatch.Service
	for i, c := range recoverers {
		var invoke mcp.DaemonInvoke
		services[i], invoke = recoveryDispatch(c, nil)
		if i == 0 {
			f.control = c.control
		}
		if reserveFirst && i == 0 {
			replay, err := invoke(ctx, public.MethodWorkSessionReserve, reserveRequest)
			poolFixtureOK(t, "replay exact lost reservation through reopened framed session", err)
			if !bytes.Equal(reserveReply, replay) {
				t.Error("durable reservation reply changed across restart")
			}
		}
	}

	outcomes := runPoolRecoverers(func(i int) poolRetry {
		retry, err := services[i].PrepareEnqueue(ctx, input, dispatch.ConfigSnapshot{})
		if err != nil {
			return poolRetry{err: err}
		}
		defer retry.FinalizeSession(ctx)
		result, err := retry.Submit(ctx)
		return poolRetry{result, err}
	})
	// A concurrent recoverer either completes the recovery or meets the
	// preparation lock's typed refusal; at least one must complete it.
	succeeded := 0
	var refused *transport.ProtocolError
	for i, outcome := range outcomes {
		switch {
		case outcome.err == nil:
			succeeded++
		case errors.Is(outcome.err, admissionstore.ErrPreparationBusy):
		case errors.As(outcome.err, &refused) && refused.Code == transport.ProtocolCodeConflict &&
			refused.Message == "dispatch lifecycle request refused":
		default:
			t.Errorf("dispatch recoverer %d failed without a typed concurrency refusal: %v", i, outcome.err)
		}
	}
	if succeeded == 0 {
		t.Fatal("no dispatch recoverer completed the recovery")
	}
	runs, err := f.store.InspectTask(ctx, f.taskID)
	poolFixtureOK(t, "read runs after submission recovery", err)
	if len(runs) != 1 || runs[0].Status != "pending" {
		t.Fatalf("submission recovery produced %d runs, want one published run", len(runs))
	}
	run := runs[0]
	if !reserveFirst && run.RowKey != provisional.RowKey {
		t.Errorf("recovery replaced provisional run %q with %q", provisional.RowKey, run.RowKey)
	}
	for i, outcome := range outcomes {
		if outcome.err == nil && outcome.result.RunID != run.RunID {
			t.Errorf("recoverer %d published run %q, want the single recovered run %q", i, outcome.result.RunID, run.RunID)
		}
	}
	// The original preparation is replayed and released before a new identity
	// is minted (dispatch's documented crash-successor contract).
	recovered := f.provider.Store().(*sqlite.SQLiteStore).DB()
	var originalState string
	poolFixtureOK(t, "read original preparation state", recovered.QueryRowContext(ctx,
		`SELECT state FROM dispatch_session_reservations WHERE session_id=?`, originalSession).Scan(&originalState))
	if reserveFirst && originalState != "released" {
		t.Errorf("original preparation state = %q, want released before a new identity", originalState)
	}
	assertPoolCount(t, recovered, 1, "live preparation after submission recovery",
		`SELECT count(*) FROM dispatch_session_reservations WHERE task_id=? AND state<>'released'`, f.taskID)
	w, lease, bound := f.acquire("recovered-submission")
	if lease.Run.RunID != run.RunID {
		t.Fatalf("leased run %q, want recovered run %q", lease.Run.RunID, run.RunID)
	}
	poolFixtureOK(t, "lock recovered submission", w.LockTask(bound, f.taskID, w.Identity.WorkerID))
	poolFixtureOK(t, "complete recovered submission", w.Complete(bound, lease.LeaseToken, executor.RunResult{Success: true}))
	assertRecoveredPoolRun(f, run.RunID, lease, nil)
	assertFreshPoolDispatch(f, services[0])
}

type poolRetry struct {
	result dispatch.EnqueueOutcome
	err    error
}

func testLostPoolTerminal(t *testing.T, lostKind coord.PoolKind) {
	f := newCorePoolFixture(t)
	ctx := t.Context()
	d, w, lease, bound := enterPoolTerminal(f)
	invoke := f.coordination.Invoke
	var lostRef coord.PoolOperationRef
	var savedTerminal json.RawMessage
	f.coordination.Invoke = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != coord.MethodPoolTaskApply {
			return invoke(ctx, method, raw)
		}
		req, err := coord.DecodeApply(raw)
		if err != nil {
			return nil, err
		}
		ref := req.Command.Ref
		if ref.Kind == coord.KindRelease && lostKind == coord.KindRelease {
			// The terminal core transaction stages release before this first provider call.
			lostRef = ref
			return nil, errPoolReplyLost
		}
		reply, err := invoke(ctx, method, raw)
		if ref.Kind == coord.KindComplete && err == nil {
			savedTerminal = bytes.Clone(reply)
			if lostKind == coord.KindComplete {
				lostRef = ref
				return nil, errPoolReplyLost
			}
		}
		return reply, err
	}
	if err := (poolFixtureReporter{w}).Complete(bound, lease.LeaseToken, executor.RunResult{Success: true}); !errors.Is(err, errPoolReplyLost) {
		t.Fatalf("terminal call did not lose its reply at %s: %v", lostKind, err)
	}
	pending, err := f.store.ListUnsettled(ctx)
	poolFixtureOK(t, "read durable checkpoint intent", err)
	if len(pending) != 1 || len(savedTerminal) == 0 || lostRef.Kind != lostKind {
		t.Fatalf("checkpoint %s did not leave the expected durable evidence: %d intents", lostKind, len(pending))
	}
	frozen := decodePoolRecoveryCommand(t, pending[0])
	if !reflect.DeepEqual(frozen.Ref, lostRef) {
		t.Fatal("unsettled checkpoint lost the original operation identity")
	}
	run, err := f.store.InspectToken(ctx, lease.LeaseToken)
	poolFixtureOK(t, "read core state at crash", err)
	wantStatus := "leased"
	if lostKind == coord.KindRelease {
		wantStatus = "completed"
	}
	if run.Status != wantStatus {
		t.Fatalf("core state at %s = %q, want %q", lostKind, run.Status, wantStatus)
	}

	recoverers := reopenPoolRecovery(f)
	inspected, err := recoverers[0].coordination.Inspect(ctx, frozen.Ref)
	poolFixtureOK(t, "inspect original checkpoint after both stores reopened", err)
	wantDisposition := coord.Applied
	if lostKind == coord.KindRelease {
		wantDisposition = coord.Absent
	}
	if inspected.Disposition != wantDisposition {
		t.Fatalf("provider checkpoint disposition = %q, want %q", inspected.Disposition, wantDisposition)
	}
	type outcome struct {
		report poolbackend.RecoveryReport
		err    error
	}
	results := runPoolRecoverers(func(i int) outcome {
		report, err := recoverers[i].coordination.Recover(ctx)
		return outcome{report, err}
	})
	for i, result := range results {
		if result.err != nil || result.report.Cancelled != 0 || result.report.Fenced != 0 {
			t.Errorf("recoverer %d failed to recover the original %s checkpoint: %+v, %v", i, lostKind, result.report, result.err)
		}
	}
	after, err := f.store.InspectOperation(ctx, pending[0].Request)
	poolFixtureOK(t, "inspect recovered original operation", err)
	if after.Result.State != poolstore.OperationApplied || after.Digest != pending[0].Digest {
		t.Fatalf("original %s still has state %q; want applied with the original digest", lostKind, after.Result.State)
	}
	assertRecoveredPoolRun(f, d.RunID, lease, savedTerminal)
	restarted, _ := recoveryDispatch(f, nil)
	assertFreshPoolDispatch(f, restarted)
}

// enterPoolTerminal leases, locks and acks the fixture's run on a worker that
// a crash will lose: it never sends CloseSession.
func enterPoolTerminal(f *corePoolFixture) (pooltest.Dispatch, *poolbackend.Worker, *executor.TaskLease, context.Context) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	d := f.Dispatch()
	w, err := poolbackend.NewCoordinatedWorker(f.coordination, "local", poolFixtureTTL, time.Second)
	poolFixtureOK(t, "create worker at crash checkpoint", err)
	_, err = w.Register(ctx, worker.WorkerIdentity{WorkerID: "before-crash", Engines: []string{poolFixtureEngine}, MaxParallel: 1})
	poolFixtureOK(t, "register worker at crash checkpoint", err)
	lease, err := w.LeaseTask(ctx)
	poolFixtureOK(t, "acquire worker grant", err)
	if lease == nil || lease.Run.RunID != d.RunID {
		t.Fatalf("worker did not acquire the original run: %+v", lease)
	}
	bound := executor.WithLeaseBinding(ctx, corePoolBinding(lease))
	poolFixtureOK(t, "lock original acquisition", w.LockTask(bound, d.TaskID, "before-crash"))
	poolFixtureOK(t, "ack original acquisition", w.AckTask(bound, lease.LeaseToken))
	return d, w, lease, bound
}

// testExpiredPoolTerminal loses a terminal before the provider sees it and
// recovers after its admission deadline: the provider refuses the replay, and
// recovery records that refusal as the settled outcome, not as a failure.
func testExpiredPoolTerminal(t *testing.T) {
	f := newCorePoolFixture(t)
	ctx := t.Context()
	_, w, lease, bound := enterPoolTerminal(f)
	invoke := f.coordination.Invoke
	f.coordination.Invoke = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == coord.MethodPoolTaskApply {
			if req, err := coord.DecodeApply(raw); err == nil && req.Command.Ref.Kind == coord.KindComplete {
				return nil, errPoolReplyLost
			}
		}
		return invoke(ctx, method, raw)
	}
	if err := (poolFixtureReporter{w}).Complete(bound, lease.LeaseToken, executor.RunResult{Success: true}); !errors.Is(err, errPoolReplyLost) {
		t.Fatalf("terminal call was not lost before the provider: %v", err)
	}
	pending, err := f.store.ListUnsettled(ctx)
	poolFixtureOK(t, "read unsent terminal intent", err)
	if len(pending) != 1 {
		t.Fatalf("unsent terminal left %d intents, want 1", len(pending))
	}
	f.Advance(poolFixtureTTL)
	recoverer := reopenPoolRecovery(f)[0]
	report, err := recoverer.coordination.Recover(ctx)
	if err != nil || report != (poolbackend.RecoveryReport{Settled: 1}) {
		t.Fatalf("Recover = %+v, %v; want the refused replay settled", report, err)
	}
	after, err := f.store.InspectOperation(ctx, pending[0].Request)
	poolFixtureOK(t, "inspect refused terminal", err)
	var receipt coord.PoolReceipt
	poolFixtureOK(t, "decode refused terminal receipt", json.Unmarshal(after.Result.Payload, &receipt))
	if after.Result.State != poolstore.OperationRefused || receipt.Refusal == nil || receipt.Refusal.Code != coord.AuthorityExpired {
		t.Fatalf("terminal settled as %q (%+v), want refused %s", after.Result.State, receipt.Refusal, coord.AuthorityExpired)
	}
	remaining, err := f.store.ListUnsettled(ctx)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("refused terminal left %d intents, err=%v", len(remaining), err)
	}
}

func reopenPoolRecovery(f *corePoolFixture) [2]*corePoolFixture {
	f.t.Helper()
	ctx := f.t.Context()
	poolFixtureOK(f.t, "close original provider", f.provider.Close())
	poolFixtureOK(f.t, "close original core pool", f.store.Close())
	var recoverers [2]*corePoolFixture
	for i := range recoverers {
		db, err := sqlite.New(filepath.Join(f.root, "escalate-crash.db"), f.root, false)
		poolFixtureOK(f.t, "reopen provider database", err)
		p := poolRecoveryProvider(f, db)
		core, err := poolstore.Open(ctx, f.root, f.clock.read)
		poolFixtureOK(f.t, "reopen core pool", err)
		f.t.Cleanup(func() { poolFixtureOK(f.t, "close reopened pool", core.Close()) })
		copyFixture := *f
		copyCharacterization := *f.poolCharacterization
		copyFixture.poolCharacterization = &copyCharacterization
		copyFixture.provider, copyFixture.store = p, core
		c := *f.coordination
		c.Store, c.Invoke = core, copyFixture.session()
		copyFixture.coordination = &c
		recoverers[i] = &copyFixture
		if i == 0 {
			f.provider, f.store, f.coordination = p, core, &c
		}
	}
	return recoverers
}

func poolRecoveryProvider(f *corePoolFixture, db *sqlite.SQLiteStore) *weftlocal.Plugin {
	f.t.Helper()
	p, err := weftlocal.New("", weftlocal.WithStore(db), weftlocal.WithProjectRoot(f.root))
	if err != nil {
		_ = db.Close()
		f.t.Fatalf("recreate provider: %v", err)
	}
	f.t.Cleanup(func() { poolFixtureOK(f.t, "close reopened provider", p.Close()) })
	return p
}

func recoveryDispatch(f *corePoolFixture, intercept func(mcp.DaemonInvoke) mcp.DaemonInvoke) (*dispatch.Service, mcp.DaemonInvoke) {
	f.t.Helper()
	registry := NewRegistry()
	RegisterPluginHandlers(registry, f.provider)
	_, err := RegisterDaemonDispatchMCPHandlers(registry, f.provider)
	poolFixtureOK(f.t, "register restarted dispatch handlers", err)
	_, err = RegisterDaemonLifecycleHandlers(registry, f.provider)
	poolFixtureOK(f.t, "register restarted lifecycle handlers", err)
	f.control = registry
	router := f.framedRouter(registry)
	var invoke mcp.DaemonInvoke = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		response, err := router.RouteDaemon(ctx, &plugin.Request{Type: plugin.TypeRequest, Method: method, Params: raw, RequestID: uuid.NewString()})
		if err != nil {
			return nil, err
		}
		return host.DecodeDaemonResponse(method, response)
	}
	if intercept != nil {
		invoke = intercept(invoke)
	}
	engines := func() []string { return []string{poolFixtureEngine} }
	queue := poolbackend.Submission{SubmissionProvider: mcp.NewProtocolEnqueuer(invoke, engines), Coordination: f.coordination, Target: "local", Executors: engines}
	executors := hostexecutor.NewExecutorRegistry()
	executors.RegisterAdapter("pool-fixture", func(hostexecutor.ExecutorConfig) (hostexecutor.Executor, error) {
		return hostexecutor.NewMockExecutor(), nil
	})
	poolFixtureOK(f.t, "configure restarted engine", executors.LoadFromConfig([]hostexecutor.ExecutorConfig{{Name: poolFixtureEngine, Adapter: "pool-fixture"}}))
	return dispatch.NewService(dispatch.Deps{
		ProjectRoot: f.root, Registry: executors, Enqueuer: queue,
		ProcessResolver:  fixtureresolver.ActiveAtRoot(f.t, f.root),
		AdmissionJournal: admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")),
		Hydration: &dispatch.DispatchDeps{
			Lifecycle: pluginruntime.NewProtocolDispatchLifecycle(router),
			Hydrator:  pluginruntime.NewProtocolHydrator(router),
		},
		PrerequisitePolicy:         pluginruntime.NewProtocolPrerequisitePolicy(router),
		WorkflowStartStateResolver: pluginruntime.NewProtocolWorkflowStartStateResolver(router),
		WorkSessionBeginner:        pluginruntime.NewProtocolWorkSessionBeginner(router),
		ConsumerLiveness:           corePoolPulse{f.store},
	}), invoke
}

func runPoolRecoverers[T any](recover func(int) T) [2]T {
	start := make(chan struct{})
	var replies [2]chan T
	for i := range replies {
		replies[i] = make(chan T, 1)
		go func() {
			<-start
			replies[i] <- recover(i)
		}()
	}
	close(start)
	return [2]T{<-replies[0], <-replies[1]}
}

func decodePoolRecoveryCommand(t *testing.T, record poolstore.OperationRecord) coord.PoolCommand {
	t.Helper()
	var cmd coord.PoolCommand
	poolFixtureOK(t, "decode original frozen command", json.Unmarshal(record.Request.Payload, &cmd))
	return cmd
}

func assertPoolCount(t *testing.T, db *sql.DB, want int, label, query string, args ...any) {
	t.Helper()
	var got int
	poolFixtureOK(t, "count "+label, db.QueryRowContext(t.Context(), query, args...).Scan(&got))
	if got != want {
		t.Errorf("%s count = %d, want %d", label, got, want)
	}
}

func assertRecoveredPoolRun(f *corePoolFixture, runID string, lease *executor.TaskLease, terminal json.RawMessage) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	db := f.provider.Store().(*sqlite.SQLiteStore).DB()
	// Release-and-recreate is the dispatch recovery contract: released originals
	// stay as history, and exactly one preparation remains live.
	assertPoolCount(t, db, 1, "live durable preparation", `SELECT count(*) FROM dispatch_session_reservations WHERE task_id=? AND state<>'released'`, lease.TaskID)
	assertPoolCount(t, db, 1, "provider completion audit", `SELECT count(*) FROM task_status_log WHERE task_id=? AND to_status='completed'`, lease.TaskID)
	runs, err := f.store.InspectTask(ctx, lease.TaskID)
	poolFixtureOK(t, "read recovered task runs", err)
	if len(runs) != 1 || runs[0].RunID != runID || runs[0].Status != "completed" {
		t.Errorf("expected one completed original run, got %+v", runs)
	}
	if _, err := f.store.CurrentGrant(ctx, runID); !errors.Is(err, poolstore.ErrNotFound) {
		t.Errorf("recovery retained a current grant: %v", err)
	}
	pending, err := f.store.ListUnsettled(ctx)
	poolFixtureOK(t, "read pending intents after recovery", err)
	if len(pending) != 0 {
		t.Errorf("recovery left %d unsettled intents", len(pending))
	}
	assertPoolCount(t, db, 0, "completion lock", `SELECT count(*) FROM task_completion_locks WHERE task_id=?`, lease.TaskID)
	assertPoolCount(t, db, 5, "provider effect receipts", `SELECT count(*) FROM dispatch_pool_receipts WHERE row_key=?`, lease.LeaseToken)
	for _, slot := range []string{"0/adopt", lease.LeaseGeneration + "/lock", lease.LeaseGeneration + "/ack",
		lease.LeaseGeneration + "/terminal", lease.LeaseGeneration + "/release"} {
		record, err := f.store.EffectAt(ctx, lease.LeaseToken, slot)
		poolFixtureOK(t, "read settled "+slot, err)
		if record.Result.State != poolstore.OperationApplied {
			t.Errorf("effect %s = %q, want applied", slot, record.Result.State)
			continue
		}
		cmd := decodePoolRecoveryCommand(t, record)
		var before []byte
		poolFixtureOK(t, "read durable provider receipt", db.QueryRowContext(ctx,
			`SELECT receipt FROM dispatch_pool_receipts WHERE operation_id=?`, cmd.Ref.OperationID).Scan(&before))
		saved, err := f.coordination.Inspect(ctx, cmd.Ref)
		poolFixtureOK(t, "inspect "+slot, err)
		replayed, err := f.coordination.Apply(ctx, cmd)
		poolFixtureOK(t, "replay "+slot, err)
		encoded, err := json.Marshal(replayed)
		poolFixtureOK(t, "encode replayed "+slot, err)
		if !reflect.DeepEqual(saved, replayed) || !bytes.Equal(before, encoded) || !bytes.Equal(record.Result.Payload, encoded) {
			t.Errorf("receipt %s changed between durable provider storage, core settlement, inspect and replay", slot)
		}
		if cmd.Ref.Kind == coord.KindComplete && terminal != nil && !bytes.Equal(terminal, encoded) {
			t.Error("terminal effect replay changed the lost framed receipt")
		}
		if cmd.Ref.Kind == coord.KindRelease && replayed.Result.Release.Mode != coord.ReleaseTerminal {
			t.Errorf("release receipt mode = %q, want terminal", replayed.Result.Release.Mode)
		}
	}
	assertPoolCount(t, db, 1, "provider completion audit after replay", `SELECT count(*) FROM task_status_log WHERE task_id=? AND to_status='completed'`, lease.TaskID)
}

func assertFreshPoolDispatch(f *corePoolFixture, dispatcher *dispatch.Service) {
	f.t.Helper()
	t := f.t
	ctx := t.Context()
	old, err := f.provider.Store().GetTask(ctx, f.taskID)
	poolFixtureOK(t, "read original task project", err)
	task, err := service.NewTaskService(service.DepsFromFullStore(f.provider.Store())).Create(ctx,
		model.CreateTask{ProjectID: old.ProjectID, Title: "fresh work after recovery", Status: string(model.TaskStatusTodo)})
	poolFixtureOK(t, "create fresh task", err)
	prepared, err := dispatcher.PrepareEnqueue(ctx, dispatch.EnqueueInput{TaskID: task.ID, Prompt: "fresh work", Executor: poolFixtureEngine}, dispatch.ConfigSnapshot{})
	poolFixtureOK(t, "prepare fresh dispatch", err)
	defer prepared.FinalizeSession(ctx)
	d, err := prepared.Submit(ctx)
	poolFixtureOK(t, "submit fresh dispatch", err)
	w, lease, bound := f.acquire("fresh-after-recovery")
	if lease.Run.RunID != d.RunID || lease.TaskID != task.ID {
		t.Fatalf("fresh dispatch leased a different run %q", lease.Run.RunID)
	}
	poolFixtureOK(t, "lock fresh dispatch", w.LockTask(bound, task.ID, w.Identity.WorkerID))
	poolFixtureOK(t, "complete fresh dispatch", w.Complete(bound, lease.LeaseToken, executor.RunResult{Success: true}))
	if snap := f.Inspect(task.ID, lease.LeaseToken); snap.QueueState != "completed" || snap.TaskStatus != "completed" || snap.LockHolder != "" {
		t.Errorf("fresh dispatch did not complete and release: %+v", snap)
	}
}
