//go:build unix

package pluginserver

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	coord "wefthq.dev/weft/core/plugin/poolcoordproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/poolbackend"
	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/pooltest"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type corePoolFixture struct {
	*poolCharacterization
	store        *poolstore.Store
	coordination *poolbackend.Coordination
	trust        poolCoordinationTrust
}

func newCorePoolFixture(t *testing.T) *corePoolFixture {
	return newCorePoolFixtureWithAdhoc(t, nil)
}

// newCorePoolFixtureWithWorkflow boots the core pool fixture on a caller
// supplied process definition so a test can observe traversal of states the
// stock fixture does not declare.
func newCorePoolFixtureWithWorkflow(t *testing.T, workflow string) *corePoolFixture {
	return newCorePoolFixtureWithAdhoc(t, nil, workflow)
}

func newCorePoolFixtureWithAdhoc(t *testing.T, adhoc *coordFixture, workflow ...string) *corePoolFixture {
	t.Helper()
	wf := poolFixtureWorkflow
	if len(workflow) > 0 {
		wf = workflow[0]
	}
	f := new(corePoolFixture)
	newPoolFixture(t, adhoc, wf, func(h *poolCharacterization, q *mcp.ProtocolEnqueuer) dispatch.TaskEnqueuer {
		f.poolCharacterization = h
		root, err := filepath.EvalSymlinks(h.root)
		poolFixtureOK(t, "resolve project root", err)
		f.store, err = poolstore.Open(t.Context(), root, h.clock.read)
		poolFixtureOK(t, "open core pool", err)
		store := f.store
		h.consumer = corePoolPulse{store}
		t.Cleanup(func() { poolFixtureOK(t, "close core pool", store.Close()) })
		authority, epoch, err := f.store.Authority(t.Context())
		poolFixtureOK(t, "read core pool authority", err)
		namespace, err := sqlite.PoolProviderNamespace(t.Context(), h.provider.Store())
		poolFixtureOK(t, "read pool provider namespace", err)
		id, err := sqlite.AdhocStoreID(t.Context(), h.provider.Store())
		poolFixtureOK(t, "read pool provider identity", err)
		public, private, err := ed25519.GenerateKey(nil)
		poolFixtureOK(t, "create pool issuer", err)
		scope := coord.PoolScope{ProjectRoot: root, Provider: "weft-local", ProviderNamespace: namespace,
			StoreID: id, AuthorityID: authority, AuthorityEpoch: epoch}
		f.trust = poolCoordinationTrust{scope: scope, keyID: "pool-fixture", key: public, now: h.clock.read}
		f.coordination = &poolbackend.Coordination{Store: f.store, Scope: scope, KeyID: f.trust.keyID,
			Key: private}
		f.coordination.Invoke = f.session()
		return poolbackend.Submission{SubmissionProvider: q, Coordination: f.coordination, Target: "local",
			Executors: func() []string { return []string{poolFixtureEngine} }}
	})
	return f
}

type corePoolPulse struct{ store *poolstore.Store }

func (corePoolPulse) ProviderName() string { return "pool" }
func (p corePoolPulse) LastConsumerPulse(ctx context.Context, root string) (host.WorkerLivenessResult, error) {
	result := host.WorkerLivenessResult{ProjectRoot: root}
	worker, stamp, err := p.store.LatestWorkerPulse(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	at, err := timefmt.Parse(stamp)
	result.Found, result.WorkerID, result.LastSeen = err == nil, worker, &at
	return result, err
}

func (f *corePoolFixture) session() func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	registry := NewRegistry()
	registerPoolCoordination(registry, f.provider, &f.trust)
	router := f.framedRouter(registry)
	f.coordination.GateAudit = daemonproto.GateAuditFor(router.Binding("daemon").Capabilities)
	return func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		response, err := router.RouteDaemon(ctx, &plugin.Request{Type: plugin.TypeRequest, Method: method, Params: raw, RequestID: uuid.NewString()})
		if err != nil {
			return nil, err
		}
		return host.DecodeDaemonResponse(method, response)
	}
}

func (f *corePoolFixture) NewWorker(id string) pooltest.Worker {
	w, err := poolbackend.NewCoordinatedWorker(f.coordination, "local", poolFixtureTTL, time.Second)
	poolFixtureOK(f.t, "create core worker", err)
	f.t.Cleanup(func() { poolFixtureOK(f.t, "close core worker", w.Close()) })
	return pooltest.Worker{Identity: worker.WorkerIdentity{WorkerID: id, Engines: []string{poolFixtureEngine}, MaxParallel: 1},
		TaskLeaser: w, TaskSource: poolFixtureReporter{w}, LeaseRenewer: w, LeaseDecliner: w, TaskLocker: w, WorkerLifecycle: w}
}

func (f *corePoolFixture) acquire(id string) (pooltest.Worker, *executor.TaskLease, context.Context) {
	f.t.Helper()
	w := f.NewWorker(id)
	_, err := w.Register(f.t.Context(), w.Identity)
	poolFixtureOK(f.t, "register core worker", err)
	lease, err := w.LeaseTask(f.t.Context())
	poolFixtureOK(f.t, "acquire core grant", err)
	return w, lease, executor.WithLeaseBinding(f.t.Context(), corePoolBinding(lease))
}

func corePoolBinding(lease *executor.TaskLease) executor.LeaseBinding {
	return executor.LeaseBinding{TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: lease.Run.Lease, Run: lease.Run}
}

func TestPoolReclaimAdoptionRejectedLeavesNoProvisionalReservation(t *testing.T) {
	for _, arm := range []string{"revision", "cancel"} {
		t.Run(arm, func(t *testing.T) {
			f := newCorePoolFixture(t)
			d := f.Dispatch()
			old, lease, ctx := f.acquire("old")
			poolFixtureOK(t, "lock old grant", old.LockTask(ctx, d.TaskID, old.Identity.WorkerID))
			poolFixtureOK(t, "ack old grant", old.AckTask(ctx, lease.LeaseToken))
			f.Advance(poolFixtureTTL)
			f.ProveDrain(old, corePoolBinding(lease))
			next, successor, ctx := f.acquire("successor")
			before, err := f.provider.Store().GetTask(ctx, d.TaskID)
			poolFixtureOK(t, "read task before reclaim", err)
			inboxPath := filepath.Join(f.root, ".weft", "daemon.db")
			inbox, err := escalation.NewStore(inboxPath)
			poolFixtureOK(t, "open escalation inbox for historical fixture", err)
			t.Cleanup(func() { poolFixtureOK(t, "close historical inbox store", inbox.Close()) })
			historical, err := inbox.CreateEscalation(ctx, &escalation.Escalation{TaskID: d.TaskID, Question: "Historical decision"})
			poolFixtureOK(t, "seed historical escalation", err)
			_, err = inbox.ResolveEscalation(ctx, historical.ID, "resolved", "fixture-operator")
			poolFixtureOK(t, "resolve historical escalation", err)
			inboxReader, err := sql.Open("sqlite", "file:"+inboxPath+"?mode=ro")
			poolFixtureOK(t, "open read-only escalation inbox", err)
			t.Cleanup(func() { poolFixtureOK(t, "close escalation inbox reader", inboxReader.Close()) })
			evidence := snapshotPoolReclaimEvidence(f, inboxReader, d.TaskID)
			if string(evidence[0]) == "null" || string(evidence[2]) == "[]" || string(evidence[3]) == "[]" {
				t.Fatal("missing predecessor lock, status audit or historical inbox evidence")
			}
			second := f.session()
			first := f.coordination.Invoke
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			f.coordination.Invoke = func(call context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method == coord.MethodPoolTaskCancel {
					return second(call, method, raw)
				}
				if method != coord.MethodPoolTaskApply {
					return first(call, method, raw)
				}
				req, err := coord.DecodeApply(raw)
				poolFixtureOK(t, "decode successor apply", err)
				if arm == "revision" {
					store, err := sqlite.New(filepath.Join(f.root, "escalate-crash.db"), f.root, false)
					poolFixtureOK(t, "open second provider writer", err)
					title := "changed while reclaim was in flight"
					_, err = service.NewTaskService(service.DepsFromFullStore(store)).UpdateData(call, d.TaskID, service.TaskDataUpdate{Fields: service.TaskDataFields{Title: &title}})
					poolFixtureOK(t, "change task revision", err)
					poolFixtureOK(t, "close second writer", store.Close())
					reply, err := first(call, method, raw)
					poolFixtureOK(t, "receive definitive reclaim refusal", err)
					receipt, err := coord.DecodeReceipt(reply, req.Command.Ref, method)
					poolFixtureOK(t, "validate reclaim refusal", err)
					if receipt.Refusal == nil || receipt.Refusal.Code != coord.RevisionChanged {
						t.Fatalf("unexpected reclaim refusal: %+v", receipt)
					}
					return reply, nil
				}
				cancel()
				detached := context.WithoutCancel(call)
				receipt, err := f.coordination.Cancel(detached, req.Command.Ref)
				poolFixtureOK(t, "cancel before delivering apply", err)
				reply, err := first(detached, method, raw)
				poolFixtureOK(t, "deliver delayed apply", err)
				delayed, err := coord.DecodeReceipt(reply, req.Command.Ref, method)
				poolFixtureOK(t, "decode delayed apply", err)
				if receipt.Disposition != coord.Cancelled || !reflect.DeepEqual(receipt, delayed) {
					t.Fatalf("delayed apply did not replay cancellation: %+v, %+v", receipt, delayed)
				}
				return nil, call.Err()
			}
			lockErr := next.LockTask(ctx, d.TaskID, next.Identity.WorkerID)
			if lockErr == nil {
				t.Fatal("reclaim unexpectedly admitted")
			}
			if arm == "cancel" && !errors.Is(lockErr, context.Canceled) {
				t.Errorf("cancelled reclaim lost its context error: %v", lockErr)
			}
			f.coordination.Invoke = first
			pending, err := f.store.ListUnsettled(t.Context())
			poolFixtureOK(t, "read unsettled intents", err)
			if len(pending) != 0 {
				t.Errorf("lingering reclaim intent: got %d unsettled, want zero", len(pending))
			}
			if grant, err := f.store.CurrentGrant(t.Context(), d.RunID); !errors.Is(err, poolstore.ErrNotFound) {
				t.Errorf("current successor grant was retained: generation=%d err=%v", grant.Generation, err)
			}
			after, err := f.provider.Store().GetTask(t.Context(), d.TaskID)
			poolFixtureOK(t, "read task after reclaim", err)
			if before.ClaimedBy != after.ClaimedBy || before.LockedBy != after.LockedBy || before.Status != after.Status {
				t.Error("rejected reclaim changed the predecessor's task ownership")
			}
			afterEvidence := snapshotPoolReclaimEvidence(f, inboxReader, d.TaskID)
			for i, label := range []string{"completion lock", "task claim", "task status audit", "escalation inbox"} {
				if !bytes.Equal(evidence[i], afterEvidence[i]) {
					t.Errorf("rejected reclaim changed %s\nbefore: %s\nafter:  %s", label, evidence[i], afterEvidence[i])
				}
			}
			fresh, err := next.LeaseTask(t.Context())
			if err != nil || fresh == nil || fresh.Run.Attempt != successor.Run.Attempt+1 {
				t.Errorf("same worker's next poll blocked: grant present=%t err=%v", fresh != nil, err)
			}
		})
	}
}

func snapshotPoolReclaimEvidence(f *corePoolFixture, inbox *sql.DB, taskID string) (snapshot [4][]byte) {
	f.t.Helper()
	db := f.provider.Store().(*sqlite.SQLiteStore).DB()
	queries := []string{
		`SELECT COALESCE((SELECT json_array(l.task_id, l.locker_id, l.queue_id, l.lease_generation, l.lease_root, a.lock_operation_id)
			FROM task_completion_locks l LEFT JOIN dispatch_pool_adoptions a ON a.row_key=l.queue_id
			WHERE l.task_id=?), 'null')`,
		`SELECT json_array(id, status, claimed_by, claimed_at, locked_by) FROM tasks WHERE id=?`,
		`SELECT json_group_array(json_array(id, task_id, from_status, to_status, changed_by, changed_at, reason, lifecycle_seq, action_audit))
			FROM (SELECT id, task_id, from_status, to_status, changed_by, changed_at, reason, lifecycle_seq, action_audit
				FROM task_status_log WHERE task_id=? ORDER BY id)`,
	}
	for i, query := range queries {
		poolFixtureOK(f.t, "read reclaim evidence", db.QueryRowContext(f.t.Context(), query, taskID).Scan(&snapshot[i]))
	}
	poolFixtureOK(f.t, "read escalation inbox evidence", inbox.QueryRowContext(f.t.Context(), `
		SELECT json_group_array(json_array(id, task_id, question, options_json, metadata_json, created_at, resolved_at,
			answer, resolved_by, executor_name, context_summary, worktree_path))
		FROM (SELECT id, task_id, question, options_json, metadata_json, created_at, resolved_at,
			answer, resolved_by, executor_name, context_summary, worktree_path FROM decision_inbox ORDER BY id)`).Scan(&snapshot[3]))
	return snapshot
}

func TestPoolOldTerminalVersusDrainedRegrant(t *testing.T) {
	for _, arm := range []struct {
		name          string
		terminalFirst bool
		refusal       executor.LeaseLossReason
	}{
		{"old_terminal_first", true, executor.LeaseLossExpired},
		{"drained_regrant_first", false, executor.LeaseLossOwnerMismatch},
	} {
		t.Run(arm.name, func(t *testing.T) {
			f := newCorePoolFixture(t)
			d := f.Dispatch()
			old, prior, oldCtx := f.acquire("old")
			poolFixtureOK(t, "lock old acquisition", old.LockTask(oldCtx, d.TaskID, old.Identity.WorkerID))
			poolFixtureOK(t, "ack old acquisition", old.AckTask(oldCtx, prior.LeaseToken))
			f.Advance(poolFixtureTTL)
			oldTerminal := func() error {
				return old.Complete(oldCtx, prior.LeaseToken, executor.RunResult{Success: true})
			}

			var refused error
			if arm.terminalFirst {
				refused = oldTerminal()
			}
			f.ProveDrain(old, corePoolBinding(prior))
			next, lease, nextCtx := f.acquire("successor")
			lockErr := next.LockTask(nextCtx, d.TaskID, next.Identity.WorkerID)
			if !arm.terminalFirst {
				refused = oldTerminal()
			}
			var loss *executor.LeaseLostError
			if !errors.As(refused, &loss) || loss.Loss.Reason != arm.refusal ||
				loss.Loss.ExecutionID != prior.ExecutionID || loss.Loss.Lease != prior.Run.Lease {
				t.Errorf("old terminal report: got %v, want typed %s refusal for the original acquisition", refused, arm.refusal)
			}
			if lockErr != nil {
				t.Fatalf("drained successor did not win the lock: %v", lockErr)
			}
			if snap := f.Inspect(d.TaskID, lease.LeaseToken); snap.LockHolder != next.Identity.WorkerID ||
				snap.ClaimHolder != next.Identity.WorkerID || snap.QueueHolder != next.Identity.WorkerID {
				t.Errorf("winner does not own the lock, claim and grant: %+v", snap)
			}
			generation, err := strconv.ParseInt(prior.LeaseGeneration, 10, 64)
			poolFixtureOK(t, "read predecessor generation", err)
			grant, err := f.store.GetGrant(t.Context(), d.RunID, generation)
			poolFixtureOK(t, "read predecessor grant", err)
			if grant.RetiredAt == "" {
				t.Error("old grant was left active")
			}
			poolFixtureOK(t, "complete successor", next.Complete(nextCtx, lease.LeaseToken, executor.RunResult{Success: true}))
			if snap := f.Inspect(d.TaskID, lease.LeaseToken); snap.QueueState != "completed" || snap.LockHolder != "" {
				t.Errorf("winner left a lock or live run behind: %+v", snap)
			}
			if _, err := f.store.CurrentGrant(t.Context(), d.RunID); !errors.Is(err, poolstore.ErrNotFound) {
				t.Errorf("winner left a current grant: %v", err)
			}
			pending, err := f.store.ListUnsettled(t.Context())
			poolFixtureOK(t, "read pending intents after the race", err)
			if len(pending) != 0 {
				t.Errorf("race left %d pending intents", len(pending))
			}
		})
	}
}

func TestCorePoolCharacterization(t *testing.T) {
	pooltest.Run(t, func(t *testing.T) pooltest.Harness { return newCorePoolFixture(t) })
}

type poolFixtureReporter struct{ *poolbackend.Worker }

func (r poolFixtureReporter) Complete(ctx context.Context, token string, result executor.RunResult) error {
	return r.Worker.Complete(executor.WithProcessDrainEvidence(ctx, executor.DrainEvidence{
		State: "proven_drained", Reason: executor.DrainReasonNoEngineLaunch,
	}), token, result)
}

func (f *corePoolFixture) Inspect(task, token string) pooltest.Snapshot {
	f.t.Helper()
	var info model.Task
	f.read("get", map[string]any{"task_id": task}, &info)
	var inbox struct{ Data []struct{ ID string } }
	f.read("list_escalations", map[string]any{"task_id": task}, &inbox)
	snap := pooltest.Snapshot{TaskStatus: string(info.Status), LockHolder: info.LockedBy, ClaimHolder: info.ClaimedBy}
	for _, record := range inbox.Data {
		snap.PendingEscalationIDs = append(snap.PendingEscalationIDs, record.ID)
	}
	ctx := f.t.Context()
	if token == "" {
		rows, err := f.store.InspectTask(ctx, task)
		poolFixtureOK(f.t, "inspect task runs", err)
		if len(rows) != 1 {
			f.t.Fatalf("expected one task run, got %d", len(rows))
		}
		token = rows[0].RowKey
	}
	run, err := f.store.InspectToken(ctx, token)
	poolFixtureOK(f.t, "inspect run", err)
	snap.QueueState = run.Status
	if run.Status == "pending" {
		snap.QueueState = "queued"
	}
	if run.Status == "leased" {
		grant, err := f.store.CurrentGrant(ctx, run.RunID)
		poolFixtureOK(f.t, "inspect grant", err)
		snap.QueueHolder = grant.WorkerID
		snap.ExpiresAt, err = timefmt.Parse(grant.ExpiresAt)
		poolFixtureOK(f.t, "parse expiry", err)
	}
	return snap
}

func TestPoolAdoptionExcludesRegrantAndAdhoc(t *testing.T) {
	for _, adhocFirst := range []bool{true, false} {
		t.Run("adhoc_first="+strconv.FormatBool(adhocFirst), func(t *testing.T) {
			a := newCoordFixtureWithProcess(t, poolFixtureWorkflow)
			f := newCorePoolFixtureWithAdhoc(t, a)
			d := f.Dispatch()
			w, lease, ctx := f.acquire("pool-worker")
			reserve := a.request(t, "reserve")
			lock := func() error { return w.LockTask(ctx, d.TaskID, w.Identity.WorkerID) }
			if adhocFirst {
				_, err := a.adapter.Execute(t.Context(), reserve)
				poolFixtureOK(t, "reserve ad hoc first", err)
				// Two independent fences refuse this lock: the task's lock holder
				// and the ad hoc guard. The public task update refuses to clear the
				// holder under ad hoc custody, so no shipped path reaches a guard
				// without a holder; clear it directly so the one lock attempt (core
				// replays its receipt) proves the guard alone refuses it.
				store := f.provider.Store()
				task, err := store.GetTask(t.Context(), d.TaskID)
				poolFixtureOK(t, "read ad hoc locked task", err)
				empty := ""
				if _, err := store.UpdateTask(t.Context(), d.TaskID, model.UpdateTaskData{LockedBy: &empty, ExpectedUpdatedAt: &task.UpdatedAt}); !errors.Is(err, model.ErrConflict) {
					t.Fatalf("task update cleared the lock holder under ad hoc custody: %v", err)
				}
				_, err = store.(*sqlite.SQLiteStore).DB().ExecContext(t.Context(), `UPDATE tasks SET locked_by='' WHERE id=?`, d.TaskID)
				poolFixtureOK(t, "clear lock holder beneath the ad hoc guard", err)
				if err := lock(); err == nil || !strings.Contains(err.Error(), string(coord.OwnershipConflict)) {
					t.Fatalf("pool lock crossed the signed ad hoc guard: err=%v, want %s", err, coord.OwnershipConflict)
				}
				return
			}
			poolFixtureOK(t, "lock pool grant first", lock())
			if _, err := a.adapter.Execute(t.Context(), reserve); err == nil {
				t.Fatal("ad hoc reservation crossed pool lock")
			}
			poolFixtureOK(t, "settle terminal and release pool lock", w.Complete(ctx, lease.LeaseToken, executor.RunResult{Success: true}))
		})
	}
	t.Run("regrant_and_runstate", func(t *testing.T) {
		f := newCorePoolFixture(t)
		d := f.Dispatch()
		old, lease, ctx := f.acquire("old")
		second, err := poolstore.Open(ctx, f.root, f.clock.read)
		poolFixtureOK(t, "open independent pool writer", err)
		defer func() { poolFixtureOK(t, "close independent pool writer", second.Close()) }()
		generation, err := strconv.ParseInt(lease.LeaseGeneration, 10, 64)
		poolFixtureOK(t, "parse generation", err)
		grant, err := second.GetGrant(ctx, d.RunID, generation)
		poolFixtureOK(t, "read current grant", err)
		ref := poolstore.ExecutionRef{WorkerSession: poolstore.WorkerSession{ProjectRoot: f.root, WorkerID: grant.WorkerID,
			SessionInstance: grant.SessionInstance}, Binding: corePoolBinding(lease)}
		state := runstate.New(filepath.Join(f.root, ".weft", "daemon.db"))
		poolFixtureOK(t, "initialize RunState", state.Initialize(ctx))
		writer, err := runstate.NewWriter(state, executor.RunStateContext{ScopeID: f.root,
			Subject:   executor.RunStateSubject{Owner: "weft-local", Store: f.trust.scope.StoreID, TaskRef: d.TaskID},
			AuthorRef: grant.WorkerID, ExecutionID: lease.ExecutionID, Run: lease.Run,
			Workflow: executor.RunStateWorkflow{Name: "fixture", Version: "1", SHA256: "fixture"}},
			executor.MutationAuthorityFunc(func(context.Context, executor.RunStateOperation, executor.RunStateCommit) error {
				return errors.New("expected the grant-scoped writer")
			}), nil)
		poolFixtureOK(t, "bind RunState writer", err)
		apply := func(store *poolstore.Store) error {
			return store.WithLiveExecution(ctx, ref, func(ctx context.Context, conn *sql.Conn) error {
				_, err := writer.ApplyOn(ctx, conn, 0, executor.RunStateMutation{Kind: "init"})
				return err
			})
		}
		results := make(chan error, 2)
		go func() { results <- apply(f.store) }()
		go func() { results <- apply(second) }()
		errA, errB := <-results, <-results
		oneWinner := errA == nil && errors.Is(errB, runstate.ErrConflict) || errB == nil && errors.Is(errA, runstate.ErrConflict)
		if !oneWinner {
			t.Fatalf("RunState CAS results = %v, %v", errA, errB)
		}
		poolFixtureOK(t, "lock predecessor", old.LockTask(ctx, d.TaskID, old.Identity.WorkerID))
		f.Advance(poolFixtureTTL)
		f.ProveDrain(old, ref.Binding)
		next, _, nextCtx := f.acquire("next")
		invoke := f.coordination.Invoke
		f.coordination.Invoke = func(call context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			if method == coord.MethodPoolTaskApply {
				copy := *f.coordination
				copy.Store = second
				f.Advance(poolFixtureTTL)
				challenger, err := poolbackend.NewCoordinatedWorker(&copy, "local", poolFixtureTTL, time.Second)
				poolFixtureOK(t, "create competing poller", err)
				defer func() { poolFixtureOK(t, "close competing poller", challenger.Close()) }()
				_, err = challenger.Register(call, worker.WorkerIdentity{WorkerID: "challenger", Engines: []string{poolFixtureEngine}})
				poolFixtureOK(t, "register competing poller", err)
				if granted, err := challenger.LeaseTask(call); granted != nil || !errors.Is(err, executor.ErrNoTasks) {
					t.Fatalf("regrant crossed pending reclaim: %v", err)
				}
				f.coordination.Invoke = invoke
			}
			return invoke(call, method, raw)
		}
		if err := next.LockTask(nextCtx, d.TaskID, next.Identity.WorkerID); err == nil {
			t.Fatal("expired reclaim intent unexpectedly applied")
		}
		retry, _, retryCtx := f.acquire("retry")
		poolFixtureOK(t, "adopt drained predecessor", retry.LockTask(retryCtx, d.TaskID, retry.Identity.WorkerID))
		if err := apply(second); !errors.Is(err, poolstore.ErrStaleGrant) {
			t.Fatalf("stale RunState writer: %v", err)
		}
		if err := old.Complete(ctx, lease.LeaseToken, executor.RunResult{Success: true}); err == nil {
			t.Fatal("old terminal won after regrant")
		}
	})
}

func TestPoolLostAckRestart(t *testing.T) {
	t.Run("adoption_before_publication", testPoolLostAdoptionAck)
	t.Run("lock_effect", testPoolLostLockAck)
}

func testPoolLostAdoptionAck(t *testing.T) {
	f := newCorePoolFixture(t)
	ctx := t.Context()
	input := dispatch.EnqueueInput{AdmissionKey: "recover-publication", TaskID: f.taskID, Prompt: "recover publication", Executor: poolFixtureEngine}
	prepared, err := f.dispatch.PrepareEnqueue(ctx, input, dispatch.ConfigSnapshot{})
	poolFixtureOK(t, "prepare dispatch", err)
	defer prepared.FinalizeSession(ctx)
	invoke := f.coordination.Invoke
	f.coordination.Invoke = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		reply, err := invoke(ctx, method, raw)
		if err == nil && method == coord.MethodPoolTaskApply {
			return nil, errors.New("adoption acknowledgement lost")
		}
		return reply, err
	}
	if _, err := prepared.Submit(ctx); err == nil {
		t.Fatal("dispatch acknowledged acceptance before core publication")
	}
	rows, err := f.store.InspectTask(ctx, f.taskID)
	poolFixtureOK(t, "read provisional run", err)
	if len(rows) != 1 || rows[0].Status != "provisional" {
		t.Fatalf("lost adoption ack changed core publication: %+v", rows)
	}
	f.coordination.Invoke = f.session()
	retry, err := f.dispatch.PrepareEnqueue(ctx, input, dispatch.ConfigSnapshot{})
	poolFixtureOK(t, "reopen dispatch occurrence", err)
	defer retry.FinalizeSession(ctx)
	if _, err := retry.Submit(ctx); err != nil {
		t.Fatalf("recover accepted provider snapshot: %v", err)
	}
	run, err := f.store.InspectToken(ctx, rows[0].RowKey)
	poolFixtureOK(t, "read recovered run", err)
	if run.Status != "pending" {
		t.Fatalf("recovered acceptance left core run %s", run.Status)
	}
}

func testPoolLostLockAck(t *testing.T) {
	f := newCorePoolFixture(t)
	ctx := t.Context()
	d := f.Dispatch()
	w, lease, bound := f.acquire("recovery")
	first := f.coordination.Invoke
	lost := errors.New("reply lost after provider commit")
	f.coordination.Invoke = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		reply, err := first(ctx, method, raw)
		if err == nil && method == coord.MethodPoolTaskApply {
			return nil, lost
		}
		return reply, err
	}
	if err := w.LockTask(bound, d.TaskID, w.Identity.WorkerID); !errors.Is(err, lost) {
		t.Fatalf("lock without reply: %v", err)
	}
	pending, err := f.store.ListUnsettled(ctx)
	poolFixtureOK(t, "read pending recovery", err)
	if len(pending) != 1 {
		t.Fatalf("expected one pending intent, got %d", len(pending))
	}
	var cmd coord.PoolCommand
	poolFixtureOK(t, "decode frozen command", json.Unmarshal(pending[0].Request.Payload, &cmd))
	reopened, err := sqlite.New(filepath.Join(f.root, "escalate-crash.db"), f.root, false)
	poolFixtureOK(t, "reopen provider store", err)
	provider, err := weftlocal.New("", weftlocal.WithStore(reopened), weftlocal.WithProjectRoot(f.root))
	poolFixtureOK(t, "recreate provider", err)
	t.Cleanup(func() { poolFixtureOK(t, "close reopened provider", provider.Close()) })
	f.provider = provider
	second, err := poolstore.Open(ctx, f.root, f.clock.read)
	poolFixtureOK(t, "reopen core store", err)
	t.Cleanup(func() { poolFixtureOK(t, "close reopened core store", second.Close()) })
	f.coordination.Store, f.coordination.Invoke = second, f.session()
	saved, err := f.coordination.Inspect(ctx, cmd.Ref)
	poolFixtureOK(t, "inspect applied effect after reopen", err)
	replay, err := f.coordination.Apply(ctx, cmd)
	poolFixtureOK(t, "replay applied effect after reopen", err)
	if saved.Disposition != coord.Applied || !reflect.DeepEqual(saved, replay) {
		t.Fatalf("lost receipt did not replay exactly: %+v, %+v", saved, replay)
	}
	poolFixtureOK(t, "settle recovered lock and ack", w.LockTask(bound, d.TaskID, w.Identity.WorkerID))
	poolFixtureOK(t, "complete recovered lease", w.Complete(bound, lease.LeaseToken, executor.RunResult{Success: true}))
	if snap := f.Inspect(d.TaskID, lease.LeaseToken); snap.QueueState != "completed" || snap.LockHolder != "" {
		t.Fatalf("terminal release after recovery: %+v", snap)
	}
}

// poolProgressWorkflow declares observation states that reach the status
// history through the pool placement without a status projection.
const poolProgressWorkflow = `process: {name: fixture-workflow}
initial: in_progress
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: claimed}
 - {name: in_progress, executor_action: execute}
 - {name: verified}
 - {name: reviewing}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: blocked}
 - {name: escalated, escalation_handler: escalated}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [in_progress, todo, blocked]}
 - {from: in_progress, to: [verified, reviewing, completed, blocked, escalated]}
 - {from: verified, to: [reviewing, in_progress, todo]}
 - {from: reviewing, to: [completed, in_progress, todo]}
 - {from: completed, to: [todo]}
 - {from: blocked, to: [todo]}
 - {from: escalated, to: [in_progress]}
`

// The pool placement drives the same EnterWorkflowState use case as ad hoc and
// the scheduler, so an unchanged-status edge must reach list_status_history
// there too.
func TestPoolWorkflowTraversalRecordsStatusHistory(t *testing.T) {
	f := newCorePoolFixtureWithWorkflow(t, poolProgressWorkflow)
	d := f.Dispatch()
	w, lease, ctx := f.acquire("pool-worker")
	poolFixtureOK(t, "lock pool grant", w.LockTask(ctx, d.TaskID, w.Identity.WorkerID))
	poolFixtureOK(t, "ack pool grant", w.AckTask(ctx, lease.LeaseToken))
	reporter, ok := w.TaskSource.(interface {
		EnterWorkflowState(ctx context.Context, token, from, state string) error
	})
	if !ok {
		t.Fatal("pool task source does not report workflow state")
	}
	for _, edge := range [][2]string{{"claimed", "in_progress"}, {"in_progress", "verified"}, {"verified", "reviewing"}} {
		if err := reporter.EnterWorkflowState(ctx, lease.LeaseToken, edge[0], edge[1]); err != nil {
			t.Fatalf("pool enter %s from %s: %v", edge[1], edge[0], err)
		}
	}
	history, err := f.provider.Store().ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: d.TaskID, Descending: true})
	if err != nil {
		t.Fatal(err)
	}
	byReason := map[string]model.StatusTransition{}
	for _, h := range history {
		byReason[h.Reason] = h
	}
	for _, edge := range [][2]string{{"in_progress", "verified"}, {"verified", "reviewing"}} {
		wantReason := "workflow entered " + edge[1] + " from " + edge[0]
		got, ok := byReason[wantReason]
		if !ok {
			t.Fatalf("pool status history missing %q: %+v", wantReason, history)
		}
		if got.FromStatus != string(model.TaskStatusInProgress) || got.ToStatus != string(model.TaskStatusInProgress) {
			t.Errorf("%s recorded %s->%s, want unchanged in_progress", wantReason, got.FromStatus, got.ToStatus)
		}
	}
}

func TestPoolCoordinationWithoutIssuerRefusesBeforeStore(t *testing.T) {
	registry := NewRegistry()
	registerPoolCoordination(registry, nil, nil)
	for _, method := range []string{coord.MethodPoolTaskContract, coord.MethodPoolTaskApply, coord.MethodPoolTaskInspect, coord.MethodPoolTaskCancel} {
		if _, err := registry.HandleRequest(t.Context(), "untrusted", host.ComponentDaemon, method, json.RawMessage("{}")); err == nil {
			t.Errorf("%s accepted a session without an issuer", method)
		}
	}
}

// The adoption row has no physical foreign key into the lifecycle ledger, so a
// canonical ledger rebuild (copy, drop, rename) must leave a real adoption
// resolving its exact acceptance receipt and the task's lifecycle intact.
func TestPoolAdoptionResolvesAcceptanceReceiptAcrossLedgerRebuild(t *testing.T) {
	f := newCorePoolFixture(t)
	d := f.Dispatch()
	db := f.provider.Store().(interface{ DB() *sql.DB }).DB()
	ctx := t.Context()
	resolve := func() (string, error) {
		var effect, command string
		err := db.QueryRowContext(ctx, `SELECT r.effect_id, r.command_digest FROM dispatch_pool_adoptions a
			JOIN dispatch_lifecycle_receipts r ON r.effect_id=a.acceptance_effect_id AND r.run_id=a.run_id
			AND r.effect_kind='acceptance' WHERE a.task_id=? AND a.phase='adopted'`, d.TaskID).Scan(&effect, &command)
		return effect + "/" + command, err
	}
	before, err := resolve()
	poolFixtureOK(t, "resolve adoption before rebuild", err)

	conn, err := db.Conn(ctx)
	poolFixtureOK(t, "pin rebuild connection", err)
	var ddl string
	poolFixtureOK(t, "read ledger definition", conn.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_schema WHERE type='table' AND name='dispatch_lifecycle_receipts'`).Scan(&ddl))
	var triggers []string
	rows, err := conn.QueryContext(ctx, `SELECT sql FROM sqlite_schema WHERE type IN ('trigger','index')
		AND tbl_name='dispatch_lifecycle_receipts' AND sql IS NOT NULL`)
	poolFixtureOK(t, "read ledger dependents", err)
	for rows.Next() {
		var stmt string
		poolFixtureOK(t, "scan ledger dependent", rows.Scan(&stmt))
		triggers = append(triggers, stmt)
	}
	poolFixtureOK(t, "close ledger dependents", rows.Close())
	rebuild := append([]string{"PRAGMA foreign_keys=OFF", "BEGIN",
		strings.Replace(ddl, "dispatch_lifecycle_receipts", "_dispatch_lifecycle_receipts_rebuild", 1),
		"INSERT INTO _dispatch_lifecycle_receipts_rebuild SELECT * FROM dispatch_lifecycle_receipts",
		"DROP TABLE dispatch_lifecycle_receipts",
		"ALTER TABLE _dispatch_lifecycle_receipts_rebuild RENAME TO dispatch_lifecycle_receipts"}, triggers...)
	for _, stmt := range append(rebuild, "COMMIT", "PRAGMA foreign_keys=ON") {
		_, err := conn.ExecContext(ctx, stmt)
		poolFixtureOK(t, "rebuild lifecycle ledger: "+stmt, err)
	}
	poolFixtureOK(t, "release rebuild connection", conn.Close())

	after, err := resolve()
	if err != nil || after != before {
		t.Fatalf("adoption after ledger rebuild resolved %q, want %q: %v", after, before, err)
	}
	w, lease, leaseCtx := f.acquire("after-rebuild")
	poolFixtureOK(t, "lock after rebuild", w.LockTask(leaseCtx, d.TaskID, w.Identity.WorkerID))
	poolFixtureOK(t, "ack after rebuild", w.AckTask(leaseCtx, lease.LeaseToken))
	poolFixtureOK(t, "complete after rebuild", w.Complete(leaseCtx, lease.LeaseToken, executor.RunResult{Success: true}))
	if snap := f.Inspect(d.TaskID, lease.LeaseToken); snap.QueueState != "completed" || snap.LockHolder != "" {
		t.Fatalf("lifecycle after ledger rebuild: %+v", snap)
	}
}

func TestCoordinatedWorker_GateAuditProfileBeforeDigest(t *testing.T) {
	for _, tc := range []struct {
		name, effort string
		legacy       bool
		version      int
	}{
		{"current", "high", false, 2}, {"unset", "", false, 2}, {"legacy", "", true, 1}, {"incompatible", "high", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCorePoolFixture(t)
			if tc.legacy {
				f.coordination.GateAudit = daemonproto.GateAuditProfile{}
			}
			d := f.Dispatch()
			w, lease, ctx := f.acquire("owner")
			poolFixtureOK(t, "lock", w.LockTask(ctx, d.TaskID, w.Identity.WorkerID))
			poolFixtureOK(t, "ack", w.AckTask(ctx, lease.LeaseToken))
			calls := 0
			var sent *executor.GateEvaluationRecord
			invoke := f.coordination.Invoke
			f.coordination.Invoke = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				calls++
				if method == coord.MethodPoolTaskApply {
					req, err := coord.DecodeApply(raw)
					if err != nil {
						return nil, err
					}
					sent = req.Command.Progress.Gate
					digest, err := coord.CommandDigest(req.Command)
					if err != nil || digest != req.Command.Ref.Digest {
						t.Fatal("projected digest mismatch", err)
					}
				}
				return invoke(ctx, method, raw)
			}
			record := executor.GateEvaluationRecord{TaskID: d.TaskID, SchemaVersion: 2, Effort: tc.effort, GateName: "check", EvaluationID: "audit", Attempt: 1, Outcome: "passed", Passed: true, PolicyAction: "none"}
			err := executor.PersistGateEvaluation(ctx, w.TaskSource, record, nil)
			if tc.version == 0 {
				var recovery *executor.GateEvaluationRecoveryError
				if calls != 0 || !errors.As(err, &recovery) || !strings.Contains(err.Error(), daemonproto.CapabilityGateEvaluationV2) {
					t.Fatalf("calls=%d error=%v", calls, err)
				}
				return
			}
			if err != nil || sent == nil || sent.SchemaVersion != tc.version || sent.Effort != tc.effort {
				t.Fatalf("sent=%+v err=%v", sent, err)
			}
		})
	}
}
