package receiptprovider

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestRuntimeAcceptanceHistorySurvivesRestartAndReplay(t *testing.T) {
	p, request := receiptFixture(t, Hooks{})
	p.path = filepath.Join(t.TempDir(), "native.json")
	root := request.LifecycleBinding.RepoRoot
	if err := p.EnableRuntime(root); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SubmitGuarded(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	// EnableRuntime is usable alongside the native settlement store. For this
	// lifecycle-only fixture persist explicitly before reopening.
	if err := p.RotateSnapshot(); err != nil {
		t.Fatal(err)
	}
	p, err := OpenSettlement(p.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.SubmitGuarded(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	history, err := p.RuntimeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Queue) != 1 || history.Queue[0].State != "pending" || string(history.Queue[0].Request) != string(request.Request) {
		t.Fatal("native acceptance did not retain exactly one physical payload")
	}
	// Independent snapshots cannot rewrite the authoritative historical payload.
	history.Queue[0].Request[0] = ' '
	again, err := p.RuntimeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if string(again.Queue[0].Request) != string(request.Request) {
		t.Fatal("inspection borrowed live queue bytes")
	}
}

func TestRuntimeEmptyBarrierRequiresRegisteredLaterPoll(t *testing.T) {
	p, err := OpenSettlement(filepath.Join(t.TempDir(), "native.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = p.EnableRuntime(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err = p.RuntimeControl(true, "barrier"); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(runtimeSelectedLeaseRequest())
	if _, err = p.InvokeRuntime(t.Context(), "peer", daemonproto.MethodWorkerLease, raw); err == nil {
		t.Fatal("unregistered empty poll completed barrier")
	}
	before, err := p.RuntimeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if before.EmptyPoll != 0 {
		t.Fatal("barrier completed before live worker poll")
	}
	if _, err = p.InvokeRuntime(t.Context(), "peer", hostproto.MethodWorkerRegister, json.RawMessage(`{"identity":{"worker_id":"worker","engines":["fixture"],"max_parallel":1,"version":"1"}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = p.InvokeRuntime(t.Context(), "peer", daemonproto.MethodWorkerLease, raw); err != nil {
		t.Fatal(err)
	}
	after, err := p.RuntimeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if after.EmptyPoll <= after.BarrierPoll || after.EmptyWorker != "worker" {
		t.Fatal("registered poll did not complete barrier")
	}
}

func TestRuntimeBarrierDoesNotHidePendingOrLeasedWork(t *testing.T) {
	p, request := receiptFixture(t, Hooks{})
	if err := p.EnableRuntime(request.LifecycleBinding.RepoRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SubmitGuarded(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	invoke := func(method string, v any) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		result, err := p.InvokeRuntime(t.Context(), "peer", method, raw)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	invoke(hostproto.MethodWorkerRegister, hostproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{WorkerID: "worker", Engines: []string{"fixture"}, MaxParallel: 1, Version: "1"}})
	if err := p.RuntimeControl(true, "pending-barrier"); err != nil {
		t.Fatal(err)
	}
	raw := invoke(daemonproto.MethodWorkerLease, runtimeSelectedLeaseRequest())
	lease, err := daemonproto.DecodeWorkerLeaseForRecovery(raw)
	if err != nil {
		t.Fatal(err)
	}
	if lease.TaskID != "subject" || lease.LeaseToken == "" {
		t.Fatal("armed barrier suppressed eligible work")
	}
	invoke(daemonproto.MethodWorkerLease, runtimeSelectedLeaseRequest())
	snapshot, err := p.RuntimeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.EmptyPoll != 0 || len(snapshot.Queue) != 1 || snapshot.Queue[0].State != "leased" {
		t.Fatal("leased payload counted as an empty queue")
	}
	binding := daemonproto.WorkerExecutionBinding{Run: &lease.Run, Lease: &lease.Run.Lease, ExecutionID: lease.ExecutionID}
	invoke(daemonproto.MethodWorkerComplete, daemonproto.WorkerCompleteParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Result: executor.RunResult{Success: true}})
	invoke(daemonproto.MethodWorkerLease, runtimeSelectedLeaseRequest())
	snapshot, err = p.RuntimeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.EmptyPoll <= snapshot.BarrierPoll || snapshot.Queue[0].State != "completed" {
		t.Fatal("terminal inventory did not permit a later empty observation")
	}
}

func TestResolutionReceiptsStableOrder(t *testing.T) {
	p := New(Hooks{})
	p.settlement = &settlementLedger{Receipts: map[string]daemonproto.DispatchSettlementReceipt{}}
	want := []daemonproto.DispatchSettlementReceipt{}
	for effect := 0; effect < 3; effect++ {
		for escalation := 0; escalation < 4; escalation++ {
			receipt := daemonproto.DispatchSettlementReceipt{EffectID: fmt.Sprintf("effect-%d", effect), Resolution: daemonproto.DispatchSettlementResolution{EscalationID: fmt.Sprintf("decision-%d", escalation)}}
			p.settlement.Receipts[fmt.Sprintf("occurrence-%d-%d", effect, escalation)] = receipt
			want = append(want, receipt)
		}
	}
	// Compare repeated observations with an independently ordered expectation;
	// shared EffectIDs also exercise the escalation-ID tie breaker.
	for observation := 0; observation < 32; observation++ {
		got, err := p.ResolutionReceipts()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("receipt order is not EffectID then EscalationID at observation %d", observation)
		}
	}
	got, err := p.ResolutionReceipts()
	if err != nil {
		t.Fatal(err)
	}
	got[0].EffectID = "changed"
	again, err := p.ResolutionReceipts()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again, want) {
		t.Fatal("receipt observation changed native evidence")
	}
}

func TestResolutionReceiptsWithoutSettlement(t *testing.T) {
	p := New(Hooks{})
	defer func() {
		if caught := recover(); caught != nil {
			t.Errorf("ResolutionReceipts panicked without settlement: %v", caught)
		}
	}()
	receipts, err := p.ResolutionReceipts()
	if err == nil || err.Error() != "settlement not served" || receipts != nil {
		t.Fatalf("missing settlement: receipts=%v error=%v", receipts, err)
	}
}

func TestRuntimeHelpersBeforeEnable(t *testing.T) {
	cases := []struct {
		name string
		call func(*Provider) error
	}{
		{"create", func(p *Provider) error { return p.CreateRuntimeTask("nonce") }},
		{"control", func(p *Provider) error { return p.RuntimeControl(true, "barrier") }},
		{"snapshot", func(p *Provider) error { _, err := p.RuntimeSnapshot(); return err }},
		{"invoke", func(p *Provider) error {
			_, err := p.InvokeRuntime(t.Context(), "peer", hostproto.MethodPromptExtract, json.RawMessage(`{"task_spec":{}}`))
			return err
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			p := New(Hooks{})
			defer func() {
				if caught := recover(); caught != nil {
					t.Errorf("runtime helper panicked before EnableRuntime: %v", caught)
				}
			}()
			err := test.call(p)
			var protocol *transport.ProtocolError
			if !errors.As(err, &protocol) || protocol.Code != "METHOD_NOT_SUPPORTED" || protocol.Details[daemonproto.ErrorKindDetailKey] != "runtime_disabled" {
				t.Fatalf("expected typed runtime-disabled refusal, got %T: %v", err, err)
			}
			if p.runtime != nil {
				t.Fatal("refused helper enabled runtime")
			}
			// Refusal must leave the mutex usable and must not poison later enablement.
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".weft/config.json"), []byte(`{"process":"receipt-resume"}`), 0600); err != nil {
				t.Fatal(err)
			}
			p.settlement = &settlementLedger{Pending: map[string]daemonproto.DispatchPendingEscalation{}}
			if err := p.EnableRuntime(root); err != nil {
				t.Fatal(err)
			}
			if err := test.call(p); err != nil {
				t.Fatalf("helper after enable: %v", err)
			}
		})
	}
}

func runtimeSelectedLeaseRequest() daemonproto.WorkerLeaseParams {
	return daemonproto.WorkerLeaseParams{RunContractVersion: 1, ProcessDrainVersion: 1, ProcessHost: daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}}
}
