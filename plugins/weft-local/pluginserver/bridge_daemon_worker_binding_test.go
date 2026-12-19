package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func assertWorkerBindingError(t *testing.T, err error, code, kind string) {
	t.Helper()
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.Code != code || pe.Details[daemonproto.ErrorKindDetailKey] != kind {
		t.Fatalf("worker binding refusal=%v, want %s/%s", err, code, kind)
	}
}
func newWorkerBindingFixture(t *testing.T) *bindingCharacterizationFixture {
	t.Helper()
	f := newBindingCharacterizationFixture(t)
	for _, m := range []daemonMethod{
		{hostproto.MethodWorkerHeartbeat, f.b.handleHeartbeat},
		{hostproto.MethodWorkerDeregister, f.b.handleDeregister},
		{daemonproto.MethodWorkerDecline, f.b.handleDecline},
		{daemonproto.MethodWorkerRenew, f.b.handleRenew},
		{daemonproto.MethodWorkerEscalate, f.b.handleEscalate},
		{hostproto.MethodDaemonLock, f.b.handleExecutionLock},
	} {
		f.registry.Register(hostproto.ComponentDaemon, m.method, m.handler)
	}
	return f
}
func bindingRegisterParams(id, root string) hostproto.WorkerRegisterParams {
	return hostproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: id, Labels: map[string]string{coreworker.ProjectRootLabel: root}}}
}
func bindingChangedRegistration(t *testing.T, f *bindingCharacterizationFixture) error {
	t.Helper()
	_, err := f.call(t, hostproto.MethodWorkerRegister, bindingRegisterParams("worker-b", f.rootB))
	return err
}
func bindingRefusalKeeps(t *testing.T, f *bindingCharacterizationFixture, kind string) {
	t.Helper()
	before := f.b.snapshotBinding()
	code := "CONFLICT"
	if kind == workerBindingUnavailableErrorKind {
		code = hostproto.CodeInternal
	}
	assertWorkerBindingError(t, bindingChangedRegistration(t, f), code, kind)
	if f.b.snapshotBinding() != before {
		t.Fatal("refusal replaced binding")
	}
}

func TestWorkerBinding_RegisterHeldLease(t *testing.T) {
	for _, name := range []string{"id_changed", "root_changed", "both_changed", "root_to_empty", "empty_to_root", "placeholder"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			id, root := "worker-a", f.rootA
			if name == "empty_to_root" {
				root = ""
			}
			if name == "placeholder" {
				id, root = defaultPlaceholderWorkerID, ""
			}
			f.register(t, id, root)
			lease := f.acquire(t)
			before := f.b.snapshotBinding()
			nextID, nextRoot := id, root
			switch name {
			case "id_changed":
				nextID = "worker-b"
			case "root_changed", "empty_to_root":
				nextRoot = f.rootB
			case "both_changed", "placeholder":
				nextID, nextRoot = "worker-b", f.rootB
			case "root_to_empty":
				nextRoot = ""
			}
			_, err := f.call(t, hostproto.MethodWorkerRegister, bindingRegisterParams(nextID, nextRoot))
			assertWorkerBindingError(t, err, "CONFLICT", workerBindingHeldErrorKind)
			if f.b.snapshotBinding() != before {
				t.Fatal("held registration replaced binding")
			}
			f.liveGrant(t, lease.TaskID)
			f.ack(t, lease)
			f.must(t, hostproto.MethodWorkerProgress, hostproto.WorkerProgressParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken, Percentage: 10, Message: "old binding remains usable"})
		})
	}
}

func TestWorkerBinding_HeldRefusalNamesCapacityChange(t *testing.T) {
	f := newWorkerBindingFixture(t)
	f.b.processDrainDeclared = true
	id, root := "worker-a", f.rootA
	f.register(t, id, root)
	f.acquire(t)
	// Only MaxParallel differs; identity, root, engines and profile are unchanged.
	params := hostproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: id, MaxParallel: 2, Labels: map[string]string{coreworker.ProjectRootLabel: root}}}
	_, err := f.call(t, hostproto.MethodWorkerRegister, params)
	assertWorkerBindingError(t, err, "CONFLICT", workerBindingHeldErrorKind)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) {
		t.Fatalf("refusal=%v", err)
	}
	if !strings.Contains(refusal.Message, "worker capacity") {
		t.Fatalf("held refusal message=%q, want it to name the capacity change", refusal.Message)
	}
	if refusal.Message == "" || strings.HasPrefix(refusal.Message, " ") {
		t.Fatalf("held refusal message=%q, want a non-empty, non-space-prefixed message", refusal.Message)
	}
}

func TestWorkerBinding_SameIdentityIdempotent(t *testing.T) {
	for _, name := range []string{"held", "unheld", "held_state_read_unavailable", "placeholder_same_pair"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			id, root := "worker-a", f.rootA
			if name == "placeholder_same_pair" {
				id, root = defaultPlaceholderWorkerID, ""
			}
			f.register(t, id, root)
			if name == "held" {
				f.acquire(t)
			}
			if name == "held_state_read_unavailable" {
				f.b.store = &bindingInventoryStore{SQLiteStore: f.store, read: func(context.Context, storage.QueueReadFilter) ([]storage.QueueReadRow, error) {
					return nil, errors.New("inventory unavailable")
				}}
			}
			before := f.b.snapshotBinding()
			f.b.buildBinding = func(string, string, []string, *workerBinding) (*workerBinding, error) {
				t.Error("idempotent registration invoked builder")
				return nil, errors.New("builder forbidden")
			}
			f.register(t, id, root)
			if f.b.snapshotBinding() != before {
				t.Fatal("same identity replaced binding")
			}
		})
	}
}

func TestWorkerBinding_RebindFailureKeepsOldBinding(t *testing.T) {
	for _, name := range []string{"before_build", "after_candidate_components"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			f.register(t, "worker-a", f.rootA)
			before := f.b.snapshotBinding()
			f.b.buildBinding = func(id, root string, engines []string, old *workerBinding) (*workerBinding, error) {
				if name == "after_candidate_components" {
					if _, err := f.b.buildWorkerBinding(id, root, engines, old); err != nil {
						return nil, err
					}
				}
				return nil, errors.New("injected candidate failure")
			}
			bindingCharacterizationError(t, bindingChangedRegistration(t, f), hostproto.CodeStorageInitFailed)
			if f.b.snapshotBinding() != before || !f.b.isRegistered() {
				t.Fatal("failed construction changed published state")
			}
			lease := f.acquire(t)
			f.ack(t, lease)
			f.fail(t, lease)
		})
	}
}

func TestWorkerBinding_RegisterAfterRelease(t *testing.T) {
	for _, name := range []string{"complete", "fail", "escalate", "decline", "confirmed_expiry", "superseded", "superseded_non_managed"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			if name == "superseded_non_managed" {
				registration := bindingRegisterParams("worker-a", f.rootA)
				// Non-managed re-grant: an expired tmpdir grant is held instead.
				registration.Identity.Labels[daemonproto.ExternalEffectWorkspaceKindLabel] = daemonproto.ExternalEffectWorkspaceProject
				f.must(t, hostproto.MethodWorkerRegister, registration)
			} else {
				f.register(t, "worker-a", f.rootA)
			}
			lease := f.acquire(t)
			f.ack(t, lease)
			switch name {
			case "complete":
				redispatchRaceMustCall(t, f.b.handleWorkflowState, hostproto.BoundWorkerWorkflowStateParams{
					WorkerExecutionBinding:    characterizationBinding(lease),
					WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: lease.LeaseToken, From: "claimed", State: "in_progress"},
				})
				f.must(t, daemonproto.MethodWorkerComplete, daemonproto.WorkerCompleteParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken, Result: executor.RunResult{Success: true}})
			case "fail":
				f.fail(t, lease)
			case "escalate":
				f.must(t, daemonproto.MethodWorkerEscalate, daemonproto.WorkerEscalateParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken, Event: outboxEvent()})
			case "decline":
				f.must(t, daemonproto.MethodWorkerDecline, characterizationBinding(lease))
			case "confirmed_expiry":
				bindingExpire(t, f, lease.TaskID)
			case "superseded":
				fixtureWithoutEffectOrigin(t, f.store, lease.LeaseToken)
				bindingExpire(t, f, lease.TaskID)
				if grant, err := f.b.ownerLeaser().LeaseTask(t.Context()); grant != nil || !errors.Is(err, sqlite.ErrQueueEmpty) {
					t.Fatalf("unclassified expiry admitted a replacement: %v", err)
				}
				assertEffectHoldReason(t, f.store, lease.LeaseToken, "runtime_origin_unverified")

			case "superseded_non_managed":
				bindingExpire(t, f, lease.TaskID)
				successor, err := f.b.caps.NewTaskLeaser("successor", f.rootA, []string{"codex", "engine"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := successor.LeaseTask(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			f.register(t, "worker-b", f.rootB)
		})
	}
}
func bindingExpire(t *testing.T, f *bindingCharacterizationFixture, id string) {
	t.Helper()
	if _, err := f.store.DB().Exec(`UPDATE task_queue SET lease_expires_at=? WHERE task_id=?`, timefmt.Format(time.Now().UTC().Add(-time.Hour)), id); err != nil {
		t.Fatal(err)
	}
}

type bindingInventoryStore struct {
	*sqlite.SQLiteStore
	read    func(context.Context, storage.QueueReadFilter) ([]storage.QueueReadRow, error)
	deliver func(context.Context, string, func(storage.PendingEscalation) error) error
}

func (s *bindingInventoryStore) ListQueueRows(ctx context.Context, f storage.QueueReadFilter) ([]storage.QueueReadRow, error) {
	if s.read != nil {
		return s.read(ctx, f)
	}
	return s.SQLiteStore.ListQueueRows(ctx, f)
}
func (s *bindingInventoryStore) DeliverPendingEscalation(ctx context.Context, id string, deliver func(storage.PendingEscalation) error) error {
	if s.deliver != nil {
		return s.deliver(ctx, id, deliver)
	}
	return s.SQLiteStore.DeliverPendingEscalation(ctx, id, deliver)
}

func TestWorkerBinding_HeldState(t *testing.T) {
	for _, name := range []string{"issued_live", "settled_but_sql_live", "lost_but_sql_live", "grant_without_capture", "grant_session_bind_failure", "retained_terminal_receipt", "declined_unsettled_capture", "expired_stale_active_row", "superseded_generation", "superseded_generation_non_managed", "unknown_expiry", "malformed_inventory", "inventory_error", "authority_read_error", "missing_queue_reader", "unexpected_pending_mutation", "same_id_other_root_inventory", "deregister_keeps_held"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			if name == "superseded_generation_non_managed" {
				registration := bindingRegisterParams("worker-a", f.rootA)
				// Non-managed re-grant: an expired tmpdir grant is held instead.
				registration.Identity.Labels[daemonproto.ExternalEffectWorkspaceKindLabel] = daemonproto.ExternalEffectWorkspaceProject
				f.must(t, hostproto.MethodWorkerRegister, registration)
			} else {
				f.register(t, "worker-a", f.rootA)
			}
			want := workerBindingHeldErrorKind
			switch name {
			case "grant_without_capture", "same_id_other_root_inventory":
				f.seed(t)
				leaser := f.b.ownerLeaser()
				if name == "same_id_other_root_inventory" {
					var err error
					leaser, err = f.b.caps.NewTaskLeaser("worker-a", f.rootB, []string{"codex", "engine"})
					if err != nil {
						t.Fatal(err)
					}
					if _, err = f.store.DB().Exec(`UPDATE task_queue SET project_root=?`, f.rootB); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := leaser.LeaseTask(t.Context()); err != nil {
					t.Fatal(err)
				}
			case "grant_session_bind_failure":
				id := bindingSeedBadSession(t, f)
				_, err := f.call(t, daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion})
				bindingCharacterizationError(t, err, daemonproto.CodeLeasePreparationFailed)
				f.unissuedRedispatchGrant(t, id)
				want = ""
				if len(f.b.executions) != 0 {
					t.Fatal("failed session bind published capture")
				}
			case "malformed_inventory", "inventory_error", "missing_queue_reader":
				want = workerBindingUnavailableErrorKind
				if name == "missing_queue_reader" {
					f.b.store = struct{ storage.Store }{f.store}
				} else {
					f.b.store = &bindingInventoryStore{SQLiteStore: f.store, read: func(context.Context, storage.QueueReadFilter) ([]storage.QueueReadRow, error) {
						if name == "inventory_error" {
							return nil, errors.New("inventory read failure")
						}
						return []storage.QueueReadRow{{}}, nil
					}}
				}
			default:
				lease := f.acquire(t)
				capture := f.b.executions[lease.ExecutionID]
				switch name {
				case "settled_but_sql_live":
					capture.settled = true
					capture.terminalKind = "fail"
					f.b.executions[lease.ExecutionID] = capture
				case "lost_but_sql_live":
					capture.lost = executor.LeaseLossExpired
					f.b.executions[lease.ExecutionID] = capture
				case "retained_terminal_receipt":
					f.ack(t, lease)
					f.fail(t, lease)
					want = ""
				case "declined_unsettled_capture":
					f.must(t, daemonproto.MethodWorkerDecline, characterizationBinding(lease))
					want = ""
				case "expired_stale_active_row":
					bindingExpire(t, f, lease.TaskID)
					want = ""
				case "superseded_generation":
					fixtureWithoutEffectOrigin(t, f.store, lease.LeaseToken)
					bindingExpire(t, f, lease.TaskID)
					if grant, err := f.b.ownerLeaser().LeaseTask(t.Context()); grant != nil || !errors.Is(err, sqlite.ErrQueueEmpty) {
						t.Fatalf("unclassified expiry admitted a replacement: %v", err)
					}
					assertEffectHoldReason(t, f.store, lease.LeaseToken, "runtime_origin_unverified")
					want = ""

				case "superseded_generation_non_managed":
					bindingExpire(t, f, lease.TaskID)
					if _, err := f.b.ownerLeaser().LeaseTask(t.Context()); err != nil {
						t.Fatal(err)
					}
				case "unknown_expiry":
					if _, err := f.store.DB().Exec(`UPDATE task_queue SET lease_expires_at=NULL WHERE task_id=?`, lease.TaskID); err != nil {
						t.Fatal(err)
					}
					want = workerBindingUnavailableErrorKind
				case "authority_read_error":
					if _, err := f.store.DB().Exec(`ALTER TABLE task_queue RENAME TO temporarily_missing_queue`); err != nil {
						t.Fatal(err)
					}
					want = workerBindingUnavailableErrorKind
				case "unexpected_pending_mutation":
					capture.pendingMutations = 1
					f.b.executions[lease.ExecutionID] = capture
					want = workerBindingUnavailableErrorKind
				case "deregister_keeps_held":
					f.must(t, hostproto.MethodWorkerDeregister, nil)
				}
			}
			if want == "" {
				f.register(t, "worker-b", f.rootB)
			} else {
				bindingRefusalKeeps(t, f, want)
			}
		})
	}
}

func bindingSeedBadSession(t *testing.T, f *bindingCharacterizationFixture) string {
	t.Helper()
	id := f.seed(t)
	payload, err := queuepayload.EncodeQueuePayload(queuepayload.Spec{TaskSpec: json.RawMessage(`{"context":{"extra":{"work_session_id":"missing-session"}}}`), RequiredEngine: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`UPDATE task_queue SET task_spec=? WHERE task_id=?`, payload, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestWorkerBinding_LazyEscalation(t *testing.T) {
	for _, name := range []string{"fixed_old_root", "unopenable_destination", "same_binding_retains_dependency"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			f.register(t, "worker-a", f.rootA)
			old := f.b.snapshotBinding()
			if name == "same_binding_retains_dependency" {
				f.register(t, "worker-a", f.rootA)
				if f.b.snapshotBinding() != old {
					t.Fatal("same binding retired dependency")
				}
				return
			}
			if name == "unopenable_destination" {
				if err := os.MkdirAll(filepath.Join(f.rootB, ".weft", "daemon.db"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			f.register(t, "worker-b", f.rootB)
			next := f.b.snapshotBinding()
			if old.escalation == next.escalation || old.escalation.root != f.rootA || next.escalation.root != f.rootB || next.escalation.store != nil {
				t.Fatal("lazy fixed-root dependency drift")
			}
			f.acquire(t)
		})
	}
}

func bindingWait(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timeout waiting for %s", what)
	}
}
func bindingResult(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("request did not drain")
		return nil
	}
}
func bindingHeartbeat(t *testing.T, f *bindingCharacterizationFixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := f.registry.HandleRequest(ctx, "heartbeat", "daemon", hostproto.MethodWorkerHeartbeat, nil)
		result <- err
	}()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("heartbeat stalled behind registration")
	}
	pulse, err := f.b.caps.ReadWorkerPulse(t.Context(), f.rootA)
	if err != nil || pulse.WorkerID != "worker-a" {
		t.Fatalf("heartbeat attribution=%+v err=%v", pulse, err)
	}
}

func TestWorkerBinding_RegisterDoesNotStarveHeartbeat(t *testing.T) {
	f := newWorkerBindingFixture(t)
	f.register(t, "worker-a", f.rootA)
	lease := f.acquire(t)
	f.ack(t, lease)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	f.b.store = &bindingInventoryStore{SQLiteStore: f.store, deliver: func(ctx context.Context, id string, deliver func(storage.PendingEscalation) error) error {
		close(entered)
		<-release
		return f.store.DeliverPendingEscalation(ctx, id, deliver)
	}}
	report := make(chan error, 1)
	go func() {
		_, err := f.call(t, daemonproto.MethodWorkerEscalate, daemonproto.WorkerEscalateParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken, Event: outboxEvent()})
		report <- err
	}()
	bindingWait(t, entered, "after-commit delivery")
	before := f.b.snapshotBinding()
	assertWorkerBindingError(t, bindingChangedRegistration(t, f), "CONFLICT", workerBindingBusyErrorKind)
	bindingHeartbeat(t, f)
	if f.b.snapshotBinding() != before {
		t.Fatal("slow report lost binding")
	}
	// Release explicitly while retaining a failure cleanup path.
	release <- struct{}{}
	if err := bindingResult(t, report); err != nil {
		t.Fatal(err)
	}
	f.register(t, "worker-b", f.rootB)
	rows := readOutboxEscalations(t, f.rootA)
	if len(rows) != 1 || rows[0].TaskID != lease.TaskID {
		t.Fatalf("report root attribution=%+v", rows)
	}
}

func TestWorkerBinding_RegisterAdmissionBudget(t *testing.T) {
	for _, name := range []string{"default", "caller_deadline"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			f.register(t, "worker-a", f.rootA)
			entered := make(chan struct{})
			f.b.store = &bindingInventoryStore{SQLiteStore: f.store, read: func(ctx context.Context, _ storage.QueueReadFilter) ([]storage.QueueReadRow, error) {
				close(entered)
				<-ctx.Done()
				return nil, ctx.Err()
			}}
			ctx := t.Context()
			var cancel context.CancelFunc
			var preparationDeadline *fixtureDeadline
			if name == "default" {
				preparationDeadline = newFixtureDeadline(ctx, time.Hour)
				f.b.admissionDeadline = func(context.Context) (context.Context, context.CancelFunc) {
					return preparationDeadline, func() { preparationDeadline.stop() }
				}
			}
			if name == "caller_deadline" {
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
			}
			raw, _ := json.Marshal(bindingRegisterParams("worker-b", f.rootB))
			result := make(chan error, 1)
			go func() {
				_, err := f.registry.HandleRequest(ctx, "budget", "daemon", hostproto.MethodWorkerRegister, raw)
				result <- err
			}()
			bindingWait(t, entered, "budget preflight")
			bindingHeartbeat(t, f)
			if preparationDeadline != nil {
				preparationDeadline.expire()
			}
			assertWorkerBindingError(t, bindingResult(t, result), "CONFLICT", workerBindingBusyErrorKind)
			if f.b.snapshotBinding().workerID != "worker-a" {
				t.Fatal("expired preparation published")
			}
		})
	}
}

func TestWorkerBinding_RegisterPreflightDoesNotBlockHeartbeat(t *testing.T) {
	f := newWorkerBindingFixture(t)
	f.register(t, "worker-a", f.rootA)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	f.b.store = &bindingInventoryStore{SQLiteStore: f.store, read: func(ctx context.Context, filter storage.QueueReadFilter) ([]storage.QueueReadRow, error) {
		close(entered)
		<-release
		return f.store.ListQueueRows(ctx, filter)
	}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	raw, _ := json.Marshal(bindingRegisterParams("worker-b", f.rootB))
	result := make(chan error, 1)
	go func() {
		_, err := f.registry.HandleRequest(ctx, "preflight", "daemon", hostproto.MethodWorkerRegister, raw)
		result <- err
	}()
	bindingWait(t, entered, "context-free preflight adapter")
	cancel()
	bindingHeartbeat(t, f)
	release <- struct{}{}
	assertWorkerBindingError(t, bindingResult(t, result), "CONFLICT", workerBindingBusyErrorKind)
}

func TestWorkerBinding_SlowBuilderDoesNotBlockHeartbeat(t *testing.T) {
	f := newWorkerBindingFixture(t)
	f.register(t, "worker-a", f.rootA)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	f.b.buildBinding = func(string, string, []string, *workerBinding) (*workerBinding, error) {
		close(entered)
		<-release
		return nil, errors.New("slow builder failed")
	}
	result := make(chan error, 1)
	go func() { result <- bindingChangedRegistration(t, f) }()
	bindingWait(t, entered, "builder")
	bindingHeartbeat(t, f)
	release <- struct{}{}
	bindingCharacterizationError(t, bindingResult(t, result), hostproto.CodeStorageInitFailed)
}

func TestWorkerBinding_PreflightRevision(t *testing.T) {
	for _, name := range []string{"failed_preparation_crosses_inventory", "renew_crosses_inventory", "heartbeat_crosses_preflight", "already_active_request", "revision_exhausted"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			f.register(t, "worker-a", f.rootA)
			f.b.admissionDeadline = cancelOnlyAdmissionDeadline
			if name == "revision_exhausted" {
				f.b.requestRevision = math.MaxUint64
				bindingRefusalKeeps(t, f, workerBindingUnavailableErrorKind)
				bindingHeartbeat(t, f)
				if f.b.requestRevision != math.MaxUint64 {
					t.Fatal("revision wrapped")
				}
				return
			}
			if name == "already_active_request" {
				_, done := f.b.beginWorkerRequest(t.Context())
				assertWorkerBindingError(t, bindingChangedRegistration(t, f), "CONFLICT", workerBindingBusyErrorKind)
				done()
				return
			}
			if name == "failed_preparation_crosses_inventory" {
				bindingSeedBadSession(t, f)
			}
			var renewed daemonproto.WorkerLeaseResult
			if name == "renew_crosses_inventory" {
				renewed = f.acquire(t)
				f.ack(t, renewed)
				bindingExpire(t, f, renewed.TaskID)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			f.b.store = &bindingInventoryStore{SQLiteStore: f.store, read: func(ctx context.Context, filter storage.QueueReadFilter) ([]storage.QueueReadRow, error) {
				if filter.Limit != math.MaxInt || filter.Offset != 0 || filter.ProjectIDs != nil || !reflect.DeepEqual(filter.Statuses, []string{"leased"}) {
					t.Error("inventory was not one complete leased statement")
				}
				rows, err := f.store.ListQueueRows(ctx, filter)
				close(entered)
				<-release
				return rows, err
			}}
			before := f.b.snapshotBinding()
			result := make(chan error, 1)
			go func() { result <- bindingChangedRegistration(t, f) }()
			bindingWait(t, entered, "inventory snapshot")
			switch name {
			case "failed_preparation_crosses_inventory":
				_, err := f.call(t, daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion})
				bindingCharacterizationError(t, err, daemonproto.CodeLeasePreparationFailed)
				if len(f.b.executions) != 0 {
					t.Fatal("failed binding published execution")
				}
			case "heartbeat_crosses_preflight":
				bindingHeartbeat(t, f)
			case "renew_crosses_inventory":
				// A crossing renewal refusal still changes the request revision.
				_, err := f.call(t, daemonproto.MethodWorkerRenew, characterizationBinding(renewed))
				bindingCharacterizationError(t, err, daemonproto.CodeLeaseLost)
			}
			release <- struct{}{}
			assertWorkerBindingError(t, bindingResult(t, result), "CONFLICT", workerBindingBusyErrorKind)
			if f.b.snapshotBinding() != before {
				t.Fatal("stale no-held inventory published over crossing request")
			}
			f.b.store = f.store
			if name == "failed_preparation_crosses_inventory" {
				f.register(t, "worker-b", f.rootB)
			}
		})
	}
}

func TestWorkerBinding_ConcurrentRegisterAndReport(t *testing.T) {
	for _, name := range []string{"progress_holds_binding", "terminal_then_rebind", "legacy_report_capture", "same_identity"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			f.register(t, "worker-a", f.rootA)
			if name == "legacy_report_capture" {
				id := f.seed(t)
				if _, err := f.b.ownerTaskSvc().Claim(t.Context(), id, "worker-a"); err != nil {
					t.Fatal(err)
				}
				// Legacy gate reports have no acquisition receipt. Hold their ordinary
				// admission at the real task-service read, before the audit transaction.
				entered, release := make(chan struct{}), make(chan struct{})
				defer close(release)
				wrapper := &bindingTransactionStore{SQLiteStore: f.store, entered: entered, release: release}
				old := *f.b.snapshotBinding()
				old.taskSvc = newRootTaskService(wrapper, f.rootA, f.b.taskSvcOpts...)
				f.b.binding = &old
				raw, err := json.Marshal(hostproto.WorkerGateEvaluationParams{Record: executor.GateEvaluationRecord{TaskID: id, GateName: "inspection", Outcome: executor.GateEvaluationOutcomePassed}})
				if err != nil {
					t.Fatal(err)
				}
				result := make(chan error, 1)
				go func() { _, err := f.b.handleGateEvaluation(t.Context(), raw); result <- err }()
				bindingWait(t, entered, "legacy gate report read")
				assertWorkerBindingError(t, bindingChangedRegistration(t, f), "CONFLICT", workerBindingBusyErrorKind)
				release <- struct{}{}
				if err := bindingResult(t, result); err != nil {
					t.Fatal(err)
				}
				if f.b.snapshotBinding() != &old {
					t.Fatal("legacy report mixed registration")
				}
				var notes string
				if err := f.store.DB().QueryRow(`SELECT notes FROM task_progress WHERE task_id=?`, id).Scan(&notes); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(notes, "inspection") {
					t.Fatalf("legacy gate audit=%s", notes)
				}
				return
			}
			lease := f.acquire(t)
			f.ack(t, lease)
			// The execution gate pauses this real report after ordinary admission,
			// before it acquires a database writer lock.
			capture := f.b.executions[lease.ExecutionID]
			releaseMutation, err := acquireExecutionMutation(t.Context(), f.b, capture.binding)
			if err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			params := hostproto.WorkerProgressParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken, Percentage: 40, Message: "coherent concurrent report"}
			go func() { _, err := f.call(t, hostproto.MethodWorkerProgress, params); result <- err }()
			deadline := time.Now().Add(10 * time.Second)
			for {
				f.b.mu.Lock()
				active := f.b.requestsInFlight > 0
				f.b.mu.Unlock()
				if active {
					break
				}
				if time.Now().After(deadline) {
					releaseMutation()
					t.Fatal("report did not enter read admission")
				}
				time.Sleep(time.Millisecond)
			}
			old := f.b.snapshotBinding()
			if name == "same_identity" {
				f.register(t, "worker-a", f.rootA)
			} else {
				assertWorkerBindingError(t, bindingChangedRegistration(t, f), "CONFLICT", workerBindingBusyErrorKind)
			}
			if f.b.snapshotBinding() != old {
				releaseMutation()
				t.Fatal("report changed registration")
			}
			releaseMutation()
			if err := bindingResult(t, result); err != nil {
				t.Fatal(err)
			}
			var agent string
			if err := f.store.DB().QueryRow(`SELECT agent_name FROM work_logs WHERE task_id=? AND event_type='progress'`, lease.TaskID).Scan(&agent); err != nil {
				t.Fatal(err)
			}
			if agent != "worker-a" {
				t.Fatalf("mixed report identity=%q", agent)
			}
			if name == "terminal_then_rebind" {
				f.fail(t, lease)
				f.register(t, "worker-b", f.rootB)
			} else {
				bindingRefusalKeeps(t, f, workerBindingHeldErrorKind)
			}
		})
	}
}

// Read all columns so compensation cannot silently mutate a budget, payload or
// history column outside an abbreviated assertion list.
func bindingSQLSnapshot(t *testing.T, db *sql.DB, query string, args ...any) []map[string]any {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var result []map[string]any
	for rows.Next() {
		values := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		row := map[string]any{}
		for i, col := range cols {
			if b, ok := values[i].([]byte); ok {
				row[col] = string(b)
			} else {
				row[col] = values[i]
			}
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}
func bindingAuditSnapshot(t *testing.T, f *bindingCharacterizationFixture) map[string][]map[string]any {
	t.Helper()
	result := map[string][]map[string]any{}
	for _, table := range []string{"tasks", "task_status_log", "task_progress", "work_logs", "work_sessions", "gate_checkpoints", "task_completion_locks"} {
		result[table] = bindingSQLSnapshot(t, f.store.DB(), "SELECT * FROM "+table+" ORDER BY 1")
	}
	return result
}

func TestWorkerBinding_RejectedRedispatchCompensation_NoAttemptOrFailureAudit(t *testing.T) {
	for _, name := range []string{"decline_only", "registered_ingress"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			id := f.seed(t)
			if _, err := f.b.ownerTaskSvc().TransitionTask(t.Context(), id, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "redispatch fixture", Force: true, ClaimedBy: hostproto.RedispatchClaimant}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.DB().Exec(`INSERT INTO gate_checkpoints(task_id,lease_token,workspace_path,retry_count,created_at,expires_at) VALUES(?,?,?,7,?,?)`, id, "checkpoint-token", f.rootA, timefmt.Format(time.Now().UTC()), timefmt.Format(time.Now().UTC().Add(time.Hour))); err != nil {
				t.Fatal(err)
			}
			beforeAudit := bindingAuditSnapshot(t, f)
			before := bindingSQLSnapshot(t, f.store.DB(), `SELECT * FROM task_queue WHERE task_id=?`, id)[0]
			if name == "decline_only" {
				fixtureLeaser, err := f.b.caps.NewTaskLeaser(f.b.ownerID(), "", []string{"codex"})
				if err != nil {
					t.Fatal(err)
				}
				fixtureLeaser.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
				fixtureLeaser.ConfigureBoundAdmissionContract(true)
				rec, err := fixtureLeaser.LeaseTask(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				before = bindingSQLSnapshot(t, f.store.DB(), `SELECT * FROM task_queue WHERE task_id=?`, id)[0]
				if before["external_effect_recovery_state"] != "evidence_required" {
					t.Fatalf("managed fixture did not require effect evidence: %+v", before)
				}
				if got := before["grant_acknowledgement_state"]; got != "unacknowledged" {
					t.Fatalf("pre-Ack fixture acknowledgement = %q, want unacknowledged", got)
				}
				if err := fixtureLeaser.DeclineLease(t.Context(), executor.LeaseRef{Token: rec.RowID, Generation: rec.LeaseGeneration}); err != nil {
					t.Fatal(err)
				}
				before["external_effect_recovery_state"] = "pre_entry_verified"
			} else {
				_, err := f.call(t, daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion})
				bindingCharacterizationError(t, err, hostproto.CodeNotRegistered)
			}
			if name == "registered_ingress" {
				f.unissuedRedispatchGrant(t, id)
			} else {
				f.releasedRedispatchGrant(t, id)
			}
			after := bindingSQLSnapshot(t, f.store.DB(), `SELECT * FROM task_queue WHERE task_id=?`, id)[0]
			if name == "registered_ingress" && !reflect.DeepEqual(before, after) {
				t.Fatal("pre-grant refusal changed queue")
			}

			delete(before, "lease_expires_at")
			delete(after, "lease_expires_at")
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("unexpected compensation change: want=%+v got=%+v", before, after)
			}
			if got := bindingAuditSnapshot(t, f); !reflect.DeepEqual(beforeAudit, got) {
				t.Fatalf("compensation consumed attempt/budget or changed audit: before=%+v after=%+v", beforeAudit, got)
			}
			if len(f.b.executions) != 0 || f.b.isRegistered() {
				t.Fatal("compensation published capture or registration")
			}
			f.register(t, "worker-b", f.rootB)
		})
	}
}

func TestWorkerBinding_RejectedRedispatchCompensation_BothFailures(t *testing.T) {
	for _, variant := range []struct{ name, raise, diagnostic string }{
		{"sql_error", "ABORT,'injected compensating decline failure'", "injected compensating decline failure"},
		{"zero_affected_rows", "IGNORE", "renewal_refused"},
	} {
		t.Run(variant.name, func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			id := f.seed(t)
			if _, err := f.b.ownerTaskSvc().TransitionTask(t.Context(), id, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "redispatch fixture", Force: true, ClaimedBy: hostproto.RedispatchClaimant}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.DB().Exec(`CREATE TRIGGER reject_compensation BEFORE UPDATE OF lease_expires_at ON task_queue WHEN OLD.status='leased' AND NEW.lease_expires_at<OLD.lease_expires_at BEGIN SELECT RAISE(` + variant.raise + `); END`); err != nil {
				t.Fatal(err)
			}
			_, err := f.call(t, daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion})
			bindingCharacterizationError(t, err, hostproto.CodeNotRegistered)
			f.unissuedRedispatchGrant(t, id)
			if len(f.b.executions) != 0 || f.b.isRegistered() {
				t.Fatal("pre-grant refusal published capture")
			}
			f.register(t, "worker-b", f.rootB)

		})
	}
}

func TestWorkerBinding_PreflightPointerChanged(t *testing.T) {
	f := newWorkerBindingFixture(t)
	f.register(t, "worker-a", f.rootA)
	f.b.admissionDeadline = cancelOnlyAdmissionDeadline
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	// Only the first preparation is paused. The second register can publish.
	var first atomic.Bool
	f.b.registrationPrepared = func() {
		if first.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}
	result := make(chan error, 1)
	go func() { result <- bindingChangedRegistration(t, f) }()
	bindingWait(t, entered, "read-to-write admission gap")
	f.register(t, "worker-c", f.rootA)
	replacement := f.b.snapshotBinding()
	release <- struct{}{}
	assertWorkerBindingError(t, bindingResult(t, result), "CONFLICT", workerBindingBusyErrorKind)
	if f.b.snapshotBinding() != replacement {
		t.Fatal("stale candidate replaced intervening registration")
	}
}

func TestWorkerBinding_GrantRegisterOrder(t *testing.T) {
	f := newWorkerBindingFixture(t)
	f.register(t, "worker-a", f.rootA)
	id := bindingSeedBadSession(t, f)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	// Pause the transaction-scoped read after provisional allocation, before
	// capture publication. A root-store read hook would escape this transaction.
	f.b.leasePreparationProbe = func(phase string) error {
		if phase == "task_read" {
			close(entered)
			<-release
		}
		return nil
	}
	result := make(chan error, 1)
	go func() {
		_, err := f.call(t, daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion})
		result <- err
	}()
	bindingWait(t, entered, "provisional grant before capture")
	assertWorkerBindingError(t, bindingChangedRegistration(t, f), "CONFLICT", workerBindingBusyErrorKind)
	release <- struct{}{}
	bindingCharacterizationError(t, bindingResult(t, result), daemonproto.CodeLeasePreparationFailed)
	f.unissuedRedispatchGrant(t, id)
	f.register(t, "worker-b", f.rootB)
}

func TestWorkerBinding_ColdResumeBeforeCapture(t *testing.T) {
	f := newWorkerBindingFixture(t)
	f.register(t, "worker-a", f.rootA)
	lease := f.acquire(t)
	f.ack(t, lease)
	cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, LeaseGeneration: lease.LeaseGeneration, ExecutionID: lease.ExecutionID, WorkspacePath: t.TempDir(), RequiredEngine: "codex"})
	if err := sqlite.NewSQLiteCheckpointStore(f.store.DB()).SaveCheckpoint(t.Context(), cp); err != nil {
		t.Fatal(err)
	}
	// Preserve the durable grant, remove only the in-memory capture to model restart.
	f.b.executions = map[string]workerExecution{}
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	f.b.renewalRebound = func() { close(entered); <-release }
	result := make(chan error, 1)
	go func() {
		_, err := f.call(t, daemonproto.MethodWorkerRenew, characterizationBinding(lease))
		result <- err
	}()
	bindingWait(t, entered, "cold renewal transaction")
	assertWorkerBindingError(t, bindingChangedRegistration(t, f), "CONFLICT", workerBindingBusyErrorKind)
	release <- struct{}{}
	if err := bindingResult(t, result); err != nil {
		t.Fatal(err)
	}
	bindingRefusalKeeps(t, f, workerBindingHeldErrorKind)
}

func TestWorkerBinding_RetirementCleanupFailure(t *testing.T) {
	f := newWorkerBindingFixture(t)
	f.register(t, "worker-a", f.rootA)
	old := f.b.snapshotBinding()
	old.escalation.mu.Lock()
	store, err := old.escalation.ensureStoreLocked(t.Context())
	old.escalation.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	old.escalation.closeHandle = func(s *daemonesc.Store) error {
		if err := s.Close(); err != nil {
			return err
		}
		return errors.New("injected retirement Close failure")
	}
	f.register(t, "worker-b", f.rootB)
	if f.b.snapshotBinding() == old || f.b.snapshotBinding().escalation.root != f.rootB || old.escalation.root != f.rootA {
		t.Fatal("cleanup failure rolled back or mixed binding")
	}
	_ = store
}

func TestWorkerBinding_DeclineExactGeneration(t *testing.T) {
	f := newWorkerBindingFixture(t)
	f.register(t, "worker-a", f.rootA, true)
	lease := f.acquire(t)
	capture := f.b.executions[lease.ExecutionID]
	var ackState string
	if err := f.store.DB().QueryRow("SELECT grant_acknowledgement_state FROM task_queue WHERE id=?", capture.storageRef.Token).Scan(&ackState); err != nil || ackState != "unacknowledged" {
		t.Fatalf("pre-Ack fixture acknowledgement = %q, err = %v", ackState, err)
	}
	if err := f.b.ownerLeaser().DeclineLease(t.Context(), capture.storageRef); err != nil {
		t.Fatal(err)
	}
	if err := f.b.ownerLeaser().UpdateStatus(t.Context(), capture.storageRef.Token, "failed"); !errors.Is(err, sqlite.ErrQueueLeaseNotFound) {
		t.Fatalf("decline did not remove tracked generation: %v", err)
	}
	successor, err := f.b.ownerLeaser().LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	before := bindingSQLSnapshot(t, f.store.DB(), `SELECT * FROM task_queue WHERE id=?`, successor.RowID)
	if err := f.b.ownerLeaser().DeclineLease(t.Context(), capture.storageRef); err == nil {
		t.Fatal("stale generation declined successor")
	}
	after := bindingSQLSnapshot(t, f.store.DB(), `SELECT * FROM task_queue WHERE id=?`, successor.RowID)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("stale decline shortened successor")
	}
	if err := f.b.ownerLeaser().UpdateStatus(t.Context(), successor.RowID, "failed"); err != nil {
		t.Fatalf("stale decline removed successor cache: %v", err)
	}
}

func TestWorkerBinding_ReportOverlay(t *testing.T) {
	f := newWorkerBindingFixture(t)
	f.register(t, "worker-a", f.rootA)
	lease := f.acquire(t)
	f.ack(t, lease)
	f.must(t, hostproto.MethodWorkerProgress, hostproto.WorkerProgressParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken, Percentage: 60, Message: "overlay attribution"})
	deliveries := 0
	f.b.store = &bindingInventoryStore{SQLiteStore: f.store, deliver: func(ctx context.Context, id string, deliver func(storage.PendingEscalation) error) error {
		deliveries++
		task, err := f.store.GetTask(ctx, lease.TaskID)
		if err != nil {
			return err
		}
		if task.Status != model.TaskStatusEscalated || task.ClaimedBy != "" {
			return fmt.Errorf("delivery preceded pause commit: %+v", task)
		}
		assertEscalateCrashQueueStatus(t, f.store, lease.TaskID, "failed")
		f.b.mu.Lock()
		active := f.b.requestsInFlight
		f.b.mu.Unlock()
		if active == 0 {
			return errors.New("delivery escaped request admission")
		}
		assertWorkerBindingError(t, bindingChangedRegistration(t, f), "CONFLICT", workerBindingBusyErrorKind)
		return f.store.DeliverPendingEscalation(ctx, id, func(p storage.PendingEscalation) error {
			if p.ProjectRoot != f.rootA || p.TaskID != lease.TaskID {
				return errors.New("overlay combined different roots/tasks")
			}
			return deliver(p)
		})
	}}
	f.must(t, daemonproto.MethodWorkerEscalate, daemonproto.WorkerEscalateParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken, Event: outboxEvent()})
	if deliveries != 1 || outboxCount(t, f.store, true) != 1 {
		t.Fatal("overlay did not use original delivery store exactly once")
	}
	var agent string
	if err := f.store.DB().QueryRow(`SELECT agent_name FROM work_logs WHERE task_id=? AND event_type='progress'`, lease.TaskID).Scan(&agent); err != nil {
		t.Fatal(err)
	}
	if agent != "worker-a" {
		t.Fatalf("overlay audit owner=%q", agent)
	}
	f.register(t, "worker-b", f.rootB)
	if rows := readOutboxEscalations(t, f.rootA); len(rows) != 1 {
		t.Fatalf("overlay root A delivery=%+v", rows)
	}
	if _, err := os.Stat(filepath.Join(f.rootB, ".weft", "daemon.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("overlay wrote new root: %v", err)
	}
}

type bindingTransactionStore struct {
	*sqlite.SQLiteStore
	entered, release chan struct{}
	once             sync.Once
}

func (s *bindingTransactionStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	s.once.Do(func() { close(s.entered); <-s.release })
	return s.SQLiteStore.WithTx(ctx, fn)
}

// The hold inventory is the first store read of a preparation. When the budget
// is already spent there, the refusal is the retryable busy answer every later
// step gives, never an unreadable-store failure.
func TestWorkerBinding_HoldInventoryBudgetExpiryIsBusy(t *testing.T) {
	f := newWorkerBindingFixture(t)
	f.register(t, "worker-a", f.rootA)
	f.b.processDrainDeclared = true
	spent, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	_, err := f.b.prepareRegistration(spent, f.b.snapshotBinding())
	assertWorkerBindingError(t, err, "CONFLICT", workerBindingBusyErrorKind)
	if _, err := f.b.prepareRegistration(t.Context(), f.b.snapshotBinding()); err != nil {
		t.Fatalf("preparation with budget left was refused: %v", err)
	}
}

func TestStageOverrideRegistration(t *testing.T) {
	f := newWorkerBindingFixture(t)
	p := bindingRegisterParams("worker-a", f.rootA)
	for _, supported := range []bool{false, true, false} {
		if supported {
			p.Identity.Labels[daemonproto.StageOverrideLabel] = "v1"
		} else {
			delete(p.Identity.Labels, daemonproto.StageOverrideLabel)
		}
		f.must(t, hostproto.MethodWorkerRegister, p)
		if f.b.snapshotBinding().stageOverrides != supported {
			t.Fatalf("registration lost stage override support=%t", supported)
		}
	}
}
