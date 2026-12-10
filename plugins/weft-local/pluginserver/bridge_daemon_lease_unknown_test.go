package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Model both a real committed write with a lost acknowledgment and an aborted
// transaction after successful preparation. Neither is inferred from a shim
// that always rolls back its injected COMMIT failure.
type uncertainAcquisitionStore struct {
	storage.Store
	committed       bool
	failures, calls int
}

func (s *uncertainAcquisitionStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	s.calls++
	fail := s.failures > 0
	err := s.Store.WithTx(ctx, func(tx storage.Store) error {
		if err := fn(tx); err != nil {
			return err
		}
		if fail && !s.committed {
			return preparationBusy{}
		}
		return nil
	})
	if fail {
		s.failures--
		if err == nil {
			return preparationBusy{}
		}
	}
	return err
}
func preparationCall(t *testing.T, handler MethodHandler, params any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	out, err := handler(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func preparationBinding(ctx context.Context, lease coreproto.WorkerLeaseResult) coreproto.WorkerExecutionBinding {
	return coreproto.BindingFromContext(executor.WithLeaseBinding(ctx, executor.LeaseBinding{Run: lease.Run, ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}))
}
func requireAcquisitionOutcome(t *testing.T, err error, outcome, phase string) {
	t.Helper()
	var facts *coreproto.LeaseAcquisitionError
	if !errors.As(err, &facts) || facts.Outcome != outcome || facts.Phase != phase {
		t.Errorf("want %s/%s acquisition, got %v", outcome, phase, err)
	}
}
func TestWorkerLeaseOutcomeUnknown(t *testing.T) {
	t.Parallel()
	for _, committed := range []bool{false, true} {
		t.Run(map[bool]string{false: "rolled_back", true: "committed"}[committed], func(t *testing.T) {
			f := newPreparationFixture(t)
			params, err := json.Marshal(coreproto.WorkerLeaseParams{RunContractVersion: 1, ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t)})
			if err != nil {
				t.Fatal(err)
			}
			f.enqueue(t, f.task, true)
			active, err := preparationLease(t.Context(), f.b)
			if err != nil {
				t.Fatal(err)
			}
			binding := preparationBinding(t.Context(), active)
			preparationCall(t, f.b.handleAck, daemonproto.LeaseTokenParams{WorkerExecutionBinding: binding, LeaseToken: active.LeaseToken})
			f.enqueue(t, "uncertain", false)
			f.enqueue(t, "later", false)
			fault := &uncertainAcquisitionStore{Store: f.store, committed: committed, failures: 1}
			f.b.store = fault
			_, err = preparationLease(t.Context(), f.b)
			requireAcquisitionOutcome(t, err, "unknown", "commit")
			preparationCall(t, f.b.handleHeartbeat, nil)
			preparationCall(t, f.b.handleRenew, binding)
			preparationCall(t, f.b.handleProgress, daemonproto.WorkerProgressParams{WorkerExecutionBinding: binding, LeaseToken: active.LeaseToken, Percentage: 10, Message: "still executing"})
			preparationCall(t, f.b.handleRegister, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: f.b.ownerID(), Labels: map[string]string{worker.ProjectRootLabel: f.root}}})
			calls := fault.calls
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err = f.b.handleLease(ctx, params)
			requireAcquisitionOutcome(t, err, "unknown", "resolve")
			if fault.calls != calls {
				t.Error("latched canceled poll acquired another transaction")
			}
			resolved, err := preparationLease(t.Context(), f.b)
			if n := f.leased(t); n != 2 {
				t.Errorf("unknown recovery left %d leased rows; want two", n)
			}
			if err != nil || resolved.TaskID != "uncertain" {
				t.Fatalf("resolved poll did not deliver original candidate: %v", err)
			}
			expectedCalls := calls
			if !committed {
				expectedCalls++
			}
			if fault.calls != expectedCalls {
				t.Errorf("resolution allocated a second committed grant: transactions=%d want=%d", fault.calls, expectedCalls)
			}
			if n := f.leased(t); n != 2 {
				t.Errorf("unknown grant recovery owns %d leased rows; want two", n)
			}
			if len(f.b.executions) != 2 {
				t.Errorf("resolved capture was not published exactly once: %d", len(f.b.executions))
			}
			// Successful resolution clears admission: subsequent work is available.
			next, err := preparationLease(t.Context(), f.b)
			if err != nil || next.TaskID != "later" {
				t.Fatalf("resolved latch did not reopen admission: %v", err)
			}
		})
	}
}

func TestWorkerLeaseUnknownExpiryResolved(t *testing.T) {
	t.Parallel()
	f := newPreparationFixture(t)
	clock := &renewalClock{now: time.Now().UTC()}
	if err := f.b.ownerLeaser().ConfigureLeaseClock(time.Second, clock.read); err != nil {
		t.Fatal(err)
	}
	f.enqueue(t, f.task, true)
	f.b.store = &uncertainAcquisitionStore{Store: f.store, committed: true, failures: 1}
	_, err := preparationLease(t.Context(), f.b)
	requireAcquisitionOutcome(t, err, "unknown", "commit")
	clock.advance(2 * time.Second)
	lease, err := preparationLease(t.Context(), f.b)
	if err != nil {
		t.Fatal("confirmed expiry must resolve latch and allow reacquisition:", err)
	}
	if lease.LeaseGeneration != "2" || lease.Run.Attempt != 2 {
		t.Fatal("expiry did not allocate one fresh generation/attempt")
	}
	if n := f.leased(t); n != 1 {
		t.Fatalf("expired recovery owns %d rows; want one", n)
	}
}

func TestWorkerLeaseCanceledPendingKeepsUnknown(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	b := &daemonWorkerBackend{uncertainLease: &preparedWorkerLease{}}
	raw := []byte(`{"run_contract_version":1,"process_drain_version":1,"process_host":{"scope_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","boot_id":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}`)
	_, err := b.handleLease(ctx, raw)
	requireAcquisitionOutcome(t, err, "unknown", "resolve")
	if b.uncertainLease == nil {
		t.Fatal("canceled probe forgot unresolved acquisition")
	}
}
