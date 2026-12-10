package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/executor"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func fencingPtr[T any](v T) *T { return &v }

type fencingUpdateObservation struct {
	acquisition daemonproto.SchedulerAcquisition
	operation   string
}
type fencingObservedStore struct {
	*pluginsqlite.SQLiteStore
	mu      sync.Mutex
	updates []fencingUpdateObservation
}

func (s *fencingObservedStore) UpdateSchedulerAcquisition(ctx context.Context, a daemonproto.SchedulerAcquisition, op string, by time.Duration, now func() time.Time, release func(storage.Store) error) (time.Time, error) {
	s.mu.Lock()
	s.updates = append(s.updates, fencingUpdateObservation{a, op})
	s.mu.Unlock()
	return s.SQLiteStore.UpdateSchedulerAcquisition(ctx, a, op, by, now, release)
}
func fencingObservedFixture(t *testing.T) (*redispatchFixture, *fencingObservedStore) {
	t.Helper()
	var observed *fencingObservedStore
	f, _ := recoveryFixture(t, func(s *pluginsqlite.SQLiteStore) storage.Store {
		observed = &fencingObservedStore{SQLiteStore: s}
		return observed
	})
	return f, observed
}
func fencingHeadAcquisition(t *testing.T, f *redispatchFixture, id string) daemonproto.SchedulerAcquisition {
	t.Helper()
	var a daemonproto.SchedulerAcquisition
	var raw []byte
	var token, claim string
	var generation int64
	if err := f.store.DB().QueryRow(`SELECT binding,handle_token,claim_id,generation FROM dispatch_lifecycle_handles WHERE authority_kind='task_execution' AND task_id=?`, id).Scan(&raw, &token, &claim, &generation); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	a.AcquisitionID = claim
	a.Lease.Token = token
	a.Lease.Generation = strconv.FormatInt(generation, 10)
	return a
}

// Full named-column snapshots keep a typed refusal from hiding collateral
// writes to the successor's head, claim, session, audit or receipt history.
func fencingRows(t *testing.T, f *redispatchFixture, query string, args ...any) [][]any {
	t.Helper()
	rows, err := f.store.DB().QueryContext(t.Context(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out [][]any
	for rows.Next() {
		values := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range dest {
			dest[i] = &values[i]
		}
		if err = rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		for i, v := range values {
			if b, ok := v.([]byte); ok {
				values[i] = string(b)
			}
		}
		out = append(out, values)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
func fencingSnapshot(t *testing.T, f *redispatchFixture, id string) []byte {
	t.Helper()
	task, err := f.store.GetTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	progress, err := f.store.ListTaskProgress(t.Context(), storage.TaskProgressFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := f.store.ListWorkSessions(t.Context(), storage.WorkSessionFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	history, err := f.store.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	work, err := f.store.ListWorkLogs(t.Context(), storage.WorkLogFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	head := fencingRows(t, f, `SELECT authority_kind,authority_id,authority_scope,operation_key,generation,claim_id,handle_token,binding,binding_digest,run_id,provider_namespace,task_id,owns_task,phase,updated_at,acquisition_id,expires_at,session_id,holder_kind,claimant,claimed_at FROM dispatch_lifecycle_handles WHERE task_id=? ORDER BY authority_kind,authority_id,authority_scope,operation_key`, id)
	receipts := fencingRows(t, f, `SELECT authority_kind,authority_id,authority_scope,operation_key,run_id,acquisition_id,subject_id,effect_slot,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at FROM dispatch_lifecycle_receipts WHERE operation_key=? ORDER BY effect_id`, id)
	outbox := fencingRows(t, f, `SELECT pause_id,task_id,project_root,payload_version,event_json,created_at,consumed_at FROM pending_escalations WHERE task_id=? ORDER BY pause_id`, id)
	raw, err := json.Marshal([]any{task, progress, sessions, history, work, head, receipts, outbox, fencingRows(t, f, `SELECT id,name,last_seen,tasks_completed,created_at FROM agents ORDER BY id`)})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func fencingSession(t *testing.T, f *redispatchFixture, w daemon.WorkLease) string {
	t.Helper()
	name := "probe"
	p := fencingCommand(t, w, daemonproto.SchedulerLifecycleCommand{Kind: "session_begin", ExecutorName: &name})
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.backend.handleLifecycleApply(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	r, err := daemonproto.DecodeSchedulerLifecycleApplyResult(result)
	if err != nil {
		t.Fatal(err)
	}
	if r.Receipt.SessionID == nil {
		t.Fatal("session receipt absent")
	}
	return *r.Receipt.SessionID
}
func fencingPublic(t *testing.T, f *redispatchFixture) *Registry {
	t.Helper()
	r := NewRegistry()
	RegisterPluginHandlers(r, f.plugin)
	return r
}

// Reopen through the one production store opener and rebuild the real adapters.
// No surviving scheduler routing cache can authorize the successor.
func fencingReopen(t *testing.T, f *redispatchFixture) *daemonLifecycleBackend {
	t.Helper()
	root := f.store.WorkflowProjectRoot()
	if err := f.plugin.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := storeinit.OpenSQLite(filepath.Join(root, "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	f.store = store.(*pluginsqlite.SQLiteStore)
	f.taskSvc = service.NewTaskService(service.DepsFromFullStore(store))
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	f.plugin = p
	f.backend, err = newDaemonSchedulerBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	life, err := newDaemonLifecycleBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	return life
}

func fencingPublicCall(t *testing.T, r *Registry, method string, p map[string]any) error {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.HandleRequest(t.Context(), "public", "tasks", method, raw)
	return err
}
func assertFencingKind(t *testing.T, err error, kind string) {
	t.Helper()
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != kind {
		t.Fatalf("want typed %s refusal, got %v", kind, err)
	}
}

func TestSchedulerFencing_PublicWritesCannotOverrideCurrentHolder(t *testing.T) {
	f, _ := recoveryFixture(t)
	id := f.createTask(t, "public delayed A")
	a, err := f.lease(t)
	if err != nil {
		t.Fatal(err)
	}
	b := fencingReplacement(t, f, a)
	fencingSession(t, f, b)
	r := fencingPublic(t, f)
	before := fencingSnapshot(t, f, id)
	for _, action := range []string{"log_progress", "complete", "release"} {

		// Only action-specific fields are accepted by the ordinary public API.
		if action == "log_progress" {
			err = fencingPublicCall(t, r, action, map[string]any{"task_id": id, "agent_id": "daemon", "percentage": 43, "notes": "delayed public A"})
		}
		if action == "complete" {
			err = fencingPublicCall(t, r, action, map[string]any{"task_id": id, "agent_id": "daemon", "summary": "delayed public A"})
		}
		if action == "release" {
			err = fencingPublicCall(t, r, action, map[string]any{"task_id": id, "agent_id": "daemon", "reason": "stale"})
		}
		assertFencingKind(t, err, daemonproto.ErrorKindLifecycleFenced)
		if !reflect.DeepEqual(before, fencingSnapshot(t, f, id)) {
			t.Fatalf("public %s changed B", action)
		}
	}
	if _, err = f.store.CreateTaskProgress(t.Context(), model.CreateTaskProgress{TaskID: id, Percentage: 1, Notes: "direct stale INSERT"}); err == nil {
		t.Fatal("unbound root progress INSERT admitted")
	}
	if err = f.store.WithTx(t.Context(), func(tx storage.Store) error {
		_, e := tx.CreateTaskProgress(t.Context(), model.CreateTaskProgress{TaskID: id, Percentage: 1, Notes: "direct tx stale INSERT"})
		return e
	}); err == nil {
		t.Fatal("unbound tx progress INSERT admitted")
	}
	if !reflect.DeepEqual(before, fencingSnapshot(t, f, id)) {
		t.Fatal("direct progress bypass changed B")
	}
}

func TestSchedulerFencing_SameTaskInteractiveHandoff(t *testing.T) {
	for _, actor := range []string{"interactive-owner", "daemon"} {
		t.Run(actor, func(t *testing.T) {
			f, _ := recoveryFixture(t)
			id := f.createTask(t, "scheduler then interactive")
			a, err := f.lease(t)
			if err != nil {
				t.Fatal(err)
			}
			fencingSession(t, f, a)
			oldProgress := fencingCommand(t, a, daemonproto.SchedulerLifecycleCommand{Kind: "progress", Percentage: fencingPtr(17), Notes: fencingPtr("old A")})
			oldTerminal := fencingCommand(t, a, daemonproto.SchedulerLifecycleCommand{Kind: "complete", Summary: fencingPtr("old A")})
			if err = f.backend.queue.Nack(t.Context(), a.LeaseToken, "handoff"); err != nil {
				t.Fatal(err)
			}
			fencingReopen(t, f)
			r := fencingPublic(t, f)
			if err = fencingPublicCall(t, r, "claim", map[string]any{"task_id": id, "agent_id": actor}); err != nil {
				t.Fatal(err)
			}
			life := fencingReopen(t, f)
			r = fencingPublic(t, f)
			var freshGeneration int64
			var freshHolder string
			var expiry, session any
			if err = f.store.DB().QueryRow(`SELECT generation,holder_kind,expires_at,session_id FROM dispatch_lifecycle_handles WHERE authority_kind='task_execution' AND task_id=?`, id).Scan(&freshGeneration, &freshHolder, &expiry, &session); err != nil {
				t.Fatal(err)
			}
			if freshGeneration < 2 || freshHolder != "interactive" || expiry != nil || session != nil {
				t.Fatal("interactive claim inherited scheduler attachment or failed to publish a fresh epoch")
			}
			assertOld := func() {
				t.Helper()
				before := fencingSnapshot(t, f, id)
				for _, p := range []daemonproto.SchedulerLifecycleApplyParams{oldProgress, oldTerminal} {
					assertFencingKind(t, fencingCall(t, f.backend.handleLifecycleApply, p), daemonproto.ErrorKindLifecycleFenced)
				}
				if !reflect.DeepEqual(before, fencingSnapshot(t, f, id)) {
					t.Fatal("old A changed interactive successor")
				}
			}
			assertOld()
			if err = fencingPublicCall(t, r, "log_progress", map[string]any{"task_id": id, "agent_id": actor, "percentage": 68, "notes": "interactive progress"}); err != nil {
				t.Fatal(err)
			}
			assertOld()
			before := fencingSnapshot(t, f, id)
			if err = fencingCall(t, life.handleReleaseClaim, daemonproto.TaskIDParams{TaskID: id}); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, fencingSnapshot(t, f, id)) {
				t.Fatal("scheduler timeout recovery released interactive owner")
			}
			if err = fencingPublicCall(t, r, "update", map[string]any{"task_id": id, "status": "in_progress"}); err != nil {
				t.Fatal(err)
			}
			if err = fencingPublicCall(t, r, "complete", map[string]any{"task_id": id, "agent_id": actor, "summary": "interactive completion"}); err != nil {
				t.Fatal(err)
			}
			f.assertLifecycle(t, id, model.TaskStatusCompleted, "")
			assertOld()
			var generation int64
			var holder string
			if err = f.store.DB().QueryRow(`SELECT generation,holder_kind FROM dispatch_lifecycle_handles WHERE authority_kind='task_execution' AND task_id=?`, id).Scan(&generation, &holder); err != nil {
				t.Fatal(err)
			}
			if generation < 2 || holder != "none" {
				t.Fatal("interactive transfer failed to retain/advance the same head")
			}
			// Settled history also permits an existing lawful transition back to
			// claimable work, followed by the unchanged public ownership flow.
			if _, err = f.taskSvc.TransitionTask(t.Context(), id, service.TaskTransitionCommand{Status: model.TaskStatusTodo, Reason: "interactive reopen", Force: true}); err != nil {
				t.Fatal(err)
			}
			for _, action := range []string{"claim", "log_progress", "update", "complete"} {
				p := map[string]any{"task_id": id, "agent_id": actor}
				if action == "log_progress" {
					p["percentage"] = 83
					p["notes"] = "after settlement"
				}
				if action == "update" {
					delete(p, "agent_id")
					p["status"] = "in_progress"
				}
				if action == "complete" {
					p["summary"] = "after settlement"
				}
				if err = fencingPublicCall(t, r, action, p); err != nil {
					t.Fatalf("settled same-task %s: %v", action, err)
				}
				assertOld()
			}
			never := f.createTask(t, "never scheduled control")
			for _, action := range []string{"claim", "log_progress", "update", "complete"} {
				p := map[string]any{"task_id": never, "agent_id": actor}
				if action == "log_progress" {
					p["percentage"] = 7
					p["notes"] = "never scheduled"
				}
				if action == "update" {
					delete(p, "agent_id")
					p["status"] = "in_progress"
				}
				if action == "complete" {
					p["summary"] = "never scheduled"
				}
				if err = fencingPublicCall(t, r, action, p); err != nil {
					t.Fatalf("never-scheduled %s: %v", action, err)
				}
			}
		})
	}
}

func TestSchedulerFencing_RollbackOwnGrant(t *testing.T) {
	for _, site := range []string{"hydrate", "marshal"} {
		t.Run(site, func(t *testing.T) {
			f, _ := recoveryFixture(t)
			id := f.createTask(t, "own rollback")
			original := f.backend.hydrator
			f.backend.hydrator = fencingHydrator(func(ctx context.Context, args map[string]any) (*executor.Quest, error) {
				if site == "hydrate" {
					return nil, errors.New("own hydrate failure")
				}
				q, e := original.Hydrate(ctx, args)
				if e != nil {
					return nil, e
				}
				if q.Context.Extra == nil {
					q.Context.Extra = map[string]any{}
				}
				q.Context.Extra["fault"] = func() {}
				return q, nil
			})
			if err := fencingCall(t, f.backend.handleLease, daemonproto.SchedulerLeaseParams{Version: 1, Window: daemonproto.FrontierWindow{IDs: []string{f.releaseID}}}); err == nil {
				t.Fatal("lease failure injection did not run")
			}
			f.assertLifecycle(t, id, model.TaskStatusTodo, "")
			b, e := f.lease(t)
			if e != nil {
				t.Fatal(e)
			}
			if b.Generation != "2" {
				t.Fatal("own rollback did not retain generation for successor")
			}
			var receipts int
			if e = f.store.DB().QueryRow(`SELECT count(*) FROM dispatch_lifecycle_receipts WHERE operation_key=?`, id).Scan(&receipts); e != nil {
				t.Fatal(e)
			}
			if receipts != 0 {
				t.Fatal("rollback minted a terminal receipt")
			}
		})
	}
}

type fencingDiagnosticStore struct {
	*pluginsqlite.SQLiteStore
	before func()
}

func (s *fencingDiagnosticStore) WithSchedulerDiagnostic(ctx context.Context, a daemonproto.SchedulerAcquisition, clock func() time.Time, fn func(storage.Store) error) error {
	if s.before != nil {
		before := s.before
		s.before = nil
		before()
	}
	return s.SQLiteStore.WithSchedulerDiagnostic(ctx, a, clock, fn)
}
func TestSchedulerFencing_FailedProgressDiagnostic(t *testing.T) {
	for _, loss := range []bool{false, true} {
		t.Run(map[bool]string{false: "valid_diagnostic", true: "lost_before_diagnostic"}[loss], func(t *testing.T) {
			var observed *fencingDiagnosticStore
			f, _ := recoveryFixture(t, func(s *pluginsqlite.SQLiteStore) storage.Store {
				observed = &fencingDiagnosticStore{SQLiteStore: s}
				return observed
			})
			id := f.createTask(t, "failed state report")
			a, e := f.lease(t)
			if e != nil {
				t.Fatal(e)
			}
			var before []byte
			if loss {
				observed.before = func() { b := fencingReplacement(t, f, a); fencingSession(t, f, b); before = fencingSnapshot(t, f, id) }
			}
			p := fencingCommand(t, a, daemonproto.SchedulerLifecycleCommand{Kind: "workflow_state", From: fencingPtr(""), State: fencingPtr("missing-state")})
			e = fencingCall(t, f.backend.handleLifecycleApply, p)
			if e == nil {
				t.Fatal("invalid workflow entry acknowledged")
			}
			rows, err := f.store.ListTaskProgress(t.Context(), storage.TaskProgressFilter{TaskID: id})
			if err != nil {
				t.Fatal(err)
			}
			if loss {
				var pe *transport.ProtocolError
				if !errors.As(e, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
					t.Fatal("late failure diagnostic lost fencing classification", e)
				}
				if !reflect.DeepEqual(before, fencingSnapshot(t, f, id)) {
					t.Fatal("failed A report diagnosed onto B")
				}
			} else if len(rows) != 1 {
				t.Fatalf("valid failed-report diagnostic not retained: %d, %v", len(rows), e)
			}
			var receipts int
			if err = f.store.DB().QueryRow(`SELECT count(*) FROM dispatch_lifecycle_receipts WHERE authority_kind='task_execution' AND effect_id=?`, p.EffectID).Scan(&receipts); err != nil || receipts != 0 {
				t.Fatal("failed report obtained an applied receipt", receipts, err)
			}
		})
	}
}

func TestSchedulerFencing_InteractiveTransferAtomicity(t *testing.T) {
	f, _ := recoveryFixture(t)
	id := f.createTask(t, "atomic interactive transfer")
	a, e := f.lease(t)
	if e != nil {
		t.Fatal(e)
	}
	if e = f.backend.queue.Nack(t.Context(), a.LeaseToken, "interactive handoff"); e != nil {
		t.Fatal(e)
	}
	before := fencingSnapshot(t, f, id)
	if _, e = f.store.DB().Exec(`CREATE TRIGGER reject_interactive_head BEFORE UPDATE ON dispatch_lifecycle_handles WHEN NEW.holder_kind='interactive' BEGIN SELECT RAISE(FAIL,'interactive head fault'); END`); e != nil {
		t.Fatal(e)
	}
	public := fencingPublic(t, f)
	e = fencingPublicCall(t, public, "claim", map[string]any{"action": "claim", "task_id": id, "agent_id": "interactive"})
	if e == nil {
		t.Fatal("partial interactive transfer acknowledged")
	}
	if !reflect.DeepEqual(before, fencingSnapshot(t, f, id)) {
		t.Fatal("failed head transfer committed claim/audit/counters")
	}
	if _, e = f.store.DB().Exec(`DROP TRIGGER reject_interactive_head`); e != nil {
		t.Fatal(e)
	}
	if e = fencingPublicCall(t, public, "claim", map[string]any{"action": "claim", "task_id": id, "agent_id": "interactive"}); e != nil {
		t.Fatal("restored transfer refused", e)
	}
}

func TestSchedulerFencing_EscalationCrashRecovery(t *testing.T) {
	f, _ := recoveryFixture(t)
	id := f.createTask(t, "scheduler outbox crash")
	a, e := f.lease(t)
	if e != nil {
		t.Fatal(e)
	}
	fencingSession(t, f, a)
	root := f.store.WorkflowProjectRoot()
	blocked := filepath.Join(root, ".weft", "daemon.db")
	if e = os.MkdirAll(blocked, 0755); e != nil {
		t.Fatal(e)
	}
	p := fencingCommand(t, a, fencingTerminal("escalate", id))
	e = fencingCall(t, f.backend.handleLifecycleApply, p)
	if e == nil {
		t.Fatal("unavailable delivery was falsely acknowledged")
	}
	f.assertLifecycle(t, id, model.TaskStatusEscalated, "")
	before := fencingSnapshot(t, f, id)
	if len(fencingRows(t, f, `SELECT pause_id FROM pending_escalations WHERE task_id=? AND consumed_at IS NULL`, id)) != 1 {
		t.Fatal("unacknowledged delivery lost co-committed intent")
	}
	if e = os.Remove(blocked); e != nil {
		t.Fatal(e)
	}
	f.backend.queue.Stop()
	fresh, e := newDaemonSchedulerBackend(f.plugin)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := json.Marshal(daemonproto.SchedulerLeaseParams{Version: 1, Window: daemonproto.FrontierWindow{IDs: []string{f.releaseID}}})
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		if _, e = fresh.handleLease(t.Context(), raw); e == nil {
			t.Fatal("escalated task was issued again")
		}
	}
	if len(fencingRows(t, f, `SELECT pause_id FROM pending_escalations WHERE task_id=? AND consumed_at IS NULL`, id)) != 0 {
		t.Fatal("scheduler startup did not recover pending escalation")
	}
	if rows := readOutboxEscalations(t, root); len(rows) != 1 || rows[0].TaskID != id {
		t.Fatal("outbox recovery did not deliver exactly once")
	}
	// Delivery may mark only its outbox row; terminal replay must not repeat the
	// pause, claim/session cleanup, history or receipt.
	afterDelivery := fencingSnapshot(t, f, id)
	if reflect.DeepEqual(before, afterDelivery) {
		t.Fatal("delivery did not persist its acknowledgement")
	}
	if e = fencingCall(t, fresh.handleLifecycleApply, p); e != nil {
		t.Fatal("committed escalation replay not acknowledged", e)
	}
	if !reflect.DeepEqual(afterDelivery, fencingSnapshot(t, f, id)) {
		t.Fatal("replay repeated terminal effects")
	}
}

func TestSchedulerFencing_StaleCleanup(t *testing.T) {
	for _, method := range []string{daemonproto.MethodSchedulerNack, daemonproto.MethodSchedulerExtend, daemonproto.MethodSchedulerLeaseLost, daemonproto.MethodSchedulerAck} {
		t.Run(method, func(t *testing.T) {
			f, _ := recoveryFixture(t)
			id := f.createTask(t, "late cleanup")
			a, e := f.lease(t)
			if e != nil {
				t.Fatal(e)
			}
			fencingSession(t, f, a)
			b := fencingReplacement(t, f, a)
			fencingSession(t, f, b)
			before := fencingSnapshot(t, f, id)
			acq := hostproto.SchedulerAcquisitionFromLease(a)
			var call MethodHandler
			var params any
			switch method {
			case daemonproto.MethodSchedulerNack:
				call = f.backend.handleNack
				params = daemonproto.SchedulerNackParams{Version: 1, Acquisition: acq, Reason: "late"}
			case daemonproto.MethodSchedulerLeaseLost:
				call = f.backend.handleLeaseLost
				params = daemonproto.SchedulerLeaseLostParams{Version: 1, Acquisition: acq, Reason: "renewal_unavailable"}
			case daemonproto.MethodSchedulerExtend:
				call = f.backend.handleExtend
				params = daemonproto.SchedulerExtendParams{Version: 1, Acquisition: acq, By: time.Second}
			default:
				call = f.backend.handleAck
				params = daemonproto.SchedulerLeaseTokenParams{Version: 1, Acquisition: acq}
			}
			e = fencingCall(t, call, params)
			var pe *transport.ProtocolError
			if !errors.As(e, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
				t.Fatal("late acquisition cleanup was not fenced", e)
			}
			if !reflect.DeepEqual(before, fencingSnapshot(t, f, id)) {
				t.Fatal("late cleanup changed successor")
			}
		})
	}
}

func TestSchedulerFencing_ManualSessionCannotEndCurrentHolder(t *testing.T) {
	f, life := recoveryFixture(t)
	id := f.createTask(t, "session authority")
	manual, e := f.store.BeginWorkSession(t.Context(), model.BeginWorkSession{TaskID: id, RepoRoot: f.store.WorkflowProjectRoot(), AgentID: "manual", ExecutionSource: "manual"})
	if e != nil {
		t.Fatal(e)
	}
	b, e := f.lease(t)
	if e != nil {
		t.Fatal(e)
	}
	sid := fencingSession(t, f, b)
	// The manual caller may close its own unrelated session, but cannot close
	// the current scheduler attachment by selecting the manual daemon API.
	if e = fencingCall(t, life.handleWorkSessionEnd, daemonproto.WorkSessionEndParams{SessionID: manual.ID, Status: "ended"}); e != nil {
		t.Fatal("unrelated manual session control refused", e)
	}
	before := fencingSnapshot(t, f, id)
	if e = fencingCall(t, life.handleWorkSessionEnd, daemonproto.WorkSessionEndParams{SessionID: sid, Status: "ended"}); e == nil {
		t.Error("unbound manual session request closed current scheduler session")
	}
	if !reflect.DeepEqual(before, fencingSnapshot(t, f, id)) {
		t.Fatal("unbound session end changed current scheduler acquisition")
	}
}
