package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// A scheduler preparation carries a typed acquisition, never an actor-name or
// task-ID exemption. The real reservation and transfer writers own admission.
func schedulerTransferFixture(t *testing.T) (*redispatchFixture, *Registry, daemonproto.SchedulerDispatchTransferParams) {
	t.Helper()
	f := newRedispatchFixture(t)
	id := f.createTask(t, "scheduler Service handoff")
	lease := schedulerProducerLeaseCall(t, f, schedulerProducerLeaseRequest(t, f, "transfer-reservation", "acquire"))
	origin := daemonproto.SchedulerDispatchOrigin{ProviderNamespace: lease.ProviderNamespace, RepoRoot: lease.RepoRoot, WorkKey: id, OccurrenceID: lease.OccurrenceID, AdmissionKey: lease.AdmissionKey}
	raw, err := json.Marshal(map[string]any{"version": 1, "preparation_id": "scheduler-preparation", "expected_provider_namespace": lease.ProviderNamespace, "begin": daemonproto.DispatchSessionBegin{TaskID: id, RepoRoot: lease.RepoRoot, AgentID: "daemon-enqueue", ExecutionSource: "enqueue", ReleaseID: f.releaseID, Metadata: map[string]string{}}, "selection": map[string]any{"origin": origin, "source": lease.Grant.Acquisition}})
	if err != nil {
		t.Fatal(err)
	}
	reserve, err := daemonproto.DecodeSchedulerDispatchPreparation(raw)
	if err != nil {
		t.Fatalf("typed scheduler preparation refused: %v", err)
	}
	reply, err := f.store.TransferSchedulerDispatch(t.Context(), daemonproto.SchedulerDispatchTransferParams{Version: 1, Preparation: &reserve}, time.Now, nil)
	if err != nil {
		t.Fatalf("exact selection could not reserve its preparation: %v", err)
	}
	held := reply.Preparation
	if held == nil {
		t.Fatal("scoped preparation reply missing")
	}
	b := daemonproto.DispatchLifecycleBinding{AuthorityID: "host-authority", Scope: "scheduler-scope", AdmissionKey: origin.AdmissionKey, ProviderAdmissionKey: "provider-key", RunID: "scheduler-run", InputDigest: strings.Repeat("a", 64), TaskID: id, SessionID: held.SessionID, PreparationID: held.PreparationID, RepoRoot: origin.RepoRoot}
	p := daemonproto.SchedulerDispatchTransferParams{Version: 1, Target: daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: b, Generation: "1", ClaimID: "host-claim", OwnershipToken: held.OwnershipToken, ExpectedProviderNamespace: origin.ProviderNamespace}, Origin: origin, Source: lease.Grant.Acquisition, EffectID: "transfer-effect"}
	p.CommandDigest, err = daemonproto.SchedulerDispatchTransferDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(origin.RepoRoot))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plugin.Close() })
	registry := NewRegistry()
	if _, err = RegisterDaemonSchedulerHandlers(registry, plugin); err != nil {
		t.Fatal(err)
	}
	return f, registry, p
}

func TestSchedulerProducer_TransferRecoveryReceipt(t *testing.T) {
	f, r, p := schedulerTransferFixture(t)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.HandleRequest(t.Context(), "transfer", "daemon", daemonproto.MethodSchedulerDispatchTransfer, raw); err != nil {
		t.Fatal(err)
	}
	// The lease reservation is not safe-release evidence once a submission
	// owns the occurrence, even if the transfer reply was lost at the host.
	resolve := schedulerProducerLeaseRequest(t, f, "transfer-reservation", "resolve")
	cold := producerSecondConnection(t, f)
	resolved := schedulerProducerLeaseCall(t, cold, resolve)
	if resolved.GrantState != "transferred" || resolved.Grant == nil || resolved.Grant.Acquisition != p.Source {
		t.Fatalf("lost transfer reply became safe release: %+v", resolved)
	}
	canary := f.createTask(t, "available after handoff")
	fresh := schedulerProducerLeaseCall(t, cold, schedulerProducerLeaseRequest(t, cold, "new-after-transfer", "acquire"))
	if fresh.Grant == nil || fresh.Grant.Item.Key != canary {
		t.Fatalf("transferred task was selected again: %+v", fresh)
	}
}

func TestSchedulerProducer_TransferRollback(t *testing.T) {
	f, _, p := schedulerTransferFixture(t)
	fault := errors.New("release transaction fault")
	_, err := f.store.TransferSchedulerDispatch(t.Context(), p, time.Now, func(tx storage.Store) error {
		if _, e := f.backend.taskSvc.InTransaction(tx).Release(context.Background(), p.Source.TaskID, schedulerAgentID, "transfer"); e != nil {
			return e
		}
		return fault
	})
	if !errors.Is(err, fault) {
		t.Fatalf("fault not reached: %v", err)
	}
	f.assertLifecycle(t, p.Source.TaskID, "claimed", schedulerAgentID)
	var n int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_handles WHERE authority_kind='submission'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("rollback left target: %d %v", n, err)
	}
	if err = f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_transfer'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("rollback left transfer: %d %v", n, err)
	}
}

func TestSchedulerProducer_TransferExpiryAtEffect(t *testing.T) {
	f, _, p := schedulerTransferFixture(t)
	var text string
	if err := f.store.DB().QueryRow("SELECT expires_at FROM dispatch_lifecycle_handles WHERE authority_kind='task_execution' AND task_id=?", p.Source.TaskID).Scan(&text); err != nil {
		t.Fatal(err)
	}
	expiry, err := timefmt.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	released := false
	_, err = f.store.TransferSchedulerDispatch(t.Context(), p, func() time.Time {
		calls++
		if calls == 1 {
			return time.Now().UTC()
		}
		return expiry.Add(time.Second)
	}, func(tx storage.Store) error {
		released = true
		_, e := f.backend.taskSvc.InTransaction(tx).Release(t.Context(), p.Source.TaskID, schedulerAgentID, "transfer")
		return e
	})
	if err == nil || released {
		t.Fatalf("expired source reached transfer release: released=%v err=%v", released, err)
	}
	f.assertLifecycle(t, p.Source.TaskID, "claimed", schedulerAgentID)
}
func TestSchedulerProducer_TransferWriterOrderings(t *testing.T) {
	t.Run("sealed_target", func(t *testing.T) {
		f, r, p := schedulerTransferFixture(t)
		opened, err := f.store.OpenDispatchLifecycle(t.Context(), p.Target)
		if err != nil {
			t.Fatal(err)
		}
		command := daemonproto.DispatchLifecycleCommand{Kind: "seal_rejected"}
		digest, err := daemonproto.DispatchLifecycleCommandDigest(p.Target.Binding, command)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.store.ApplyDispatchLifecycle(t.Context(), daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: p.Target.Binding, Handle: opened.Handle, ExpectedProviderNamespace: p.Origin.ProviderNamespace, EffectID: "seal-before-transfer", CommandDigest: digest, Command: command}, nil); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.HandleRequest(t.Context(), "sealed", "daemon", daemonproto.MethodSchedulerDispatchTransfer, raw); err == nil {
			t.Fatal("sealed candidate acquired selection ownership")
		}
		f.assertLifecycle(t, p.Source.TaskID, "claimed", schedulerAgentID)
	})
	t.Run("live_source", func(t *testing.T) {
		f, r, p := schedulerTransferFixture(t)
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		result, err := r.HandleRequest(t.Context(), "transfer", "daemon", daemonproto.MethodSchedulerDispatchTransfer, raw)
		if err != nil {
			t.Fatalf("Service transfer route failed: %v", err)
		}
		decoded, err := daemonproto.DecodeSchedulerLifecycleResponse(daemonproto.MethodSchedulerDispatchTransfer, p, result)
		if err != nil {
			t.Fatal(err)
		}
		receipt := decoded.(daemonproto.SchedulerDispatchTransferResult)
		if receipt.Receipt.Source != p.Source || receipt.Target.Binding != p.Target.Binding {
			t.Fatal("transfer lost original binding")
		}
		f.assertLifecycle(t, p.Source.TaskID, "todo", "")
		var owns int
		if err = f.store.DB().QueryRow("SELECT owns_task FROM dispatch_lifecycle_handles WHERE authority_kind='submission' AND run_id=?", p.Target.Binding.RunID).Scan(&owns); err != nil || owns != 1 {
			t.Fatalf("claim was not replaced by durable submission hold: %d %v", owns, err)
		}
		if _, err = r.HandleRequest(t.Context(), "old-source", "daemon", daemonproto.MethodSchedulerDispatchTransfer, raw); err == nil {
			t.Fatal("consumed initial source regained transfer authority through receipt replay")
		}
	})
	t.Run("stale_source", func(t *testing.T) {
		f, r, p := schedulerTransferFixture(t)
		p.Source.Lease.Generation = "99"
		var err error
		p.CommandDigest, err = daemonproto.SchedulerDispatchTransferDigest(p)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(p)
		if _, err = r.HandleRequest(t.Context(), "stale", "daemon", daemonproto.MethodSchedulerDispatchTransfer, raw); err == nil {
			t.Fatal("stale source transferred")
		}
		f.assertLifecycle(t, p.Source.TaskID, "claimed", schedulerAgentID)
		var count int
		if err = f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_handles WHERE authority_kind='submission'").Scan(&count); err != nil || count != 0 {
			t.Fatalf("stale transfer published target: %d %v", count, err)
		}
	})
}

// Preparation and final ownership transfer share the scoped method but guard
// distinct crash windows. Never move a final-transfer barrier to reservation.
func schedulerOwnershipTransfer(t testing.TB, method string, raw json.RawMessage) bool {
	t.Helper()
	if method != daemonproto.MethodSchedulerDispatchTransfer {
		return false
	}
	p, err := daemonproto.DecodeSchedulerDispatchTransferParams(raw)
	if err != nil {
		t.Fatal(err)
	}
	return p.Preparation == nil
}
