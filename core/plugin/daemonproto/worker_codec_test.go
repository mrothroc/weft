package daemonproto

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

func promotedLeaseFixture() WorkerLeaseResult {
	ref := executor.LeaseRef{Token: "token-fixture", Generation: "grant-fixture"}
	return WorkerLeaseResult{
		RunContractVersion: 1,
		Run: executor.RunBinding{
			RunID: "run-fixture", Attempt: 1, Placement: "pool", Lease: ref,
			DispatchedAt: time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC),
		},
		LeaseToken: ref.Token, LeaseGeneration: ref.Generation, TaskID: "item-fixture",
		LeaseTimeout: time.Second, TaskSpec: json.RawMessage(`{"prompt":"fixture"}`),
	}
}

func checkPromotedWorkerCodec[T any](t *testing.T, name string, value T, decode func(json.RawMessage) (T, error)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		got, err := decode(raw)
		if err != nil || !reflect.DeepEqual(got, value) {
			t.Fatalf("round-trip mismatch: got %+v, want %+v, err %v", got, value, err)
		}
		checkPromotedWorkerStrictJSON(t, raw, func(raw json.RawMessage) error {
			_, err := decode(raw)
			return err
		})
	})
}

func checkPromotedWorkerStrictJSON(t *testing.T, raw json.RawMessage, decode func(json.RawMessage) error) {
	t.Helper()
	frame := string(raw)
	firstMember, _, ok := strings.Cut(frame[1:], ":")
	if !ok {
		t.Fatalf("expected JSON object with at least one member: %s", frame)
	}
	for _, tc := range []struct{ name, frame string }{
		{"unknown_field", `{"unexpected_worker_field":true,` + frame[1:]},
		{"duplicate_key", `{` + firstMember + `:null,` + frame[1:]},
		{"trailing_data", frame + ` {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := decode(json.RawMessage(tc.frame)); err == nil {
				t.Errorf("accepted %s", tc.name)
			}
		})
	}
}

func TestPromotedWorkerCodecRoundTrips(t *testing.T) {
	lease := promotedLeaseFixture()
	checkPromotedWorkerCodec(t, "lease_request", WorkerLeaseParams{RunContractVersion: 1}, DecodeWorkerLeaseParams)
	checkPromotedWorkerCodec(t, "lease_result", lease, DecodeWorkerLease)
	selection := WorkerLeaseParams{RunContractVersion: 1, ProcessDrainVersion: 1, ProcessHost: ProcessHostIdentity{
		ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64),
	}}
	CaptureWorkerLeaseSelection(&lease, selection.ProcessDrainVersion, selection.ProcessHost)
	checkPromotedWorkerCodec(t, "recovery_lease_request", selection, DecodeWorkerLeaseParamsForRecovery)
	checkPromotedWorkerCodec(t, "recovery_lease_result", lease, DecodeWorkerLeaseForRecovery)
	checkPromotedWorkerCodec(t, "selected_lease_result", lease, func(raw json.RawMessage) (WorkerLeaseResult, error) {
		return DecodeWorkerLeaseForRequest(raw, selection)
	})

	run := lease.Run
	run.ProviderAdmissionKey = "key-fixture"
	binding := BindingFromContext(executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{
		Run: run, ExecutionID: "execution", TaskID: lease.TaskID, Lease: run.Lease,
	}))
	checkPromotedWorkerCodec(t, "renew", binding, DecodeWorkerRenewParams)
	checkPromotedWorkerCodec(t, "decline", binding, DecodeWorkerDeclineParams)
	checkPromotedWorkerCodec(t, "hold_workspace_recovery", WorkerHoldWorkspaceRecoveryParams{
		WorkerExecutionBinding: binding, Reason: "tmpdir_uncovered_changes", RuntimeLocator: "/tmp/allocation",
	}, DecodeWorkerHoldWorkspaceRecoveryParams)
	checkPromotedWorkerCodec(t, "lease_loss", WorkerLeaseLostParams{Loss: executor.LeaseLoss{
		ExecutionID: binding.ExecutionID, TaskID: lease.TaskID, Lease: run.Lease,
		Reason: executor.LeaseLossExpired, ObservedAt: run.DispatchedAt,
	}}, DecodeWorkerLeaseLostParams)
	params := WorkerRunStateParams{WorkerExecutionBinding: binding, Version: 1, Operation: "load", RunID: run.RunID}
	checkPromotedWorkerCodec(t, "run_state_request", params, DecodeWorkerRunStateParams)
	checkPromotedWorkerCodec(t, "run_state_result", WorkerRunStateResult{
		WorkerExecutionBinding: binding, Version: 1, Operation: "load",
		State: &executor.RunState{RunID: run.RunID, Revision: 1},
	}, func(raw json.RawMessage) (WorkerRunStateResult, error) {
		return DecodeWorkerRunStateResult(raw, params)
	})
	checkPromotedWorkerCodec(t, "complete", WorkerCompleteParams{
		WorkerExecutionBinding: binding, LeaseToken: run.Lease.Token, Result: executor.RunResult{Success: true},
	}, DecodeWorkerCompleteParams)
	checkPromotedWorkerCodec(t, "fail", WorkerFailParams{
		WorkerExecutionBinding: binding, LeaseToken: run.Lease.Token, Reason: "failed",
	}, DecodeWorkerFailParams)
	checkPromotedWorkerCodec(t, "escalate", WorkerEscalateParams{
		WorkerExecutionBinding: binding, LeaseToken: run.Lease.Token,
		Event: executor.EscalationEvent{TaskID: lease.TaskID, Reason: "review", TaskSpec: lease.TaskSpec},
	}, DecodeWorkerEscalateParams)
}

func TestWorkerLeaseRunExecutionTimeoutRoundTrip(t *testing.T) {
	runTimeout := 7 * time.Minute
	lease := promotedLeaseFixture()
	lease.Contract.RunExecutionTimeout = &runTimeout
	checkPromotedWorkerCodec(t, "lease_result_run_execution_timeout", lease, DecodeWorkerLease)
}

// TestWorkerLeaseRunExecutionTimeoutStrictDecode proves the new contract field
// is part of the closed worker-lease schema: a lease carrying it decodes, and a
// lease carrying an unknown contract member is refused.
func TestWorkerLeaseRunExecutionTimeoutStrictDecode(t *testing.T) {
	lease := promotedLeaseFixture()
	raw, err := json.Marshal(lease)
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	envelope["contract"] = json.RawMessage(`{"run_execution_timeout":420000000000}`)
	withField, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeWorkerLease(withField)
	if err != nil || decoded.Contract.RunExecutionTimeout == nil || *decoded.Contract.RunExecutionTimeout != 7*time.Minute {
		t.Fatalf("declared contract field not decoded: %+v, %v", decoded.Contract, err)
	}
	envelope["contract"] = json.RawMessage(`{"run_execution_timeout":420000000000,"unknown_contract_field":true}`)
	withUnknown, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeWorkerLease(withUnknown); err == nil {
		t.Fatal("accepted an unknown contract member")
	}
}

func TestPromotedWorkerLeaseLegacyPins(t *testing.T) {
	// These are the legacy negotiation and v1 grant from the host wire pins.
	if got, err := DecodeWorkerLeaseParams([]byte(`{"run_contract_version":2}`)); err != nil || got.RunContractVersion != 2 {
		t.Fatalf("pinned negotiation: %+v, %v", got, err)
	}
	const raw = `{"run_contract_version":1,"run_binding":{"run_id":"run-fixture","attempt":1,"dispatched_at":"2026-10-29T00:00:00Z","placement":"pool","lease":{"lease_token":"token-fixture","lease_generation":"grant-fixture"}},"lease_token":"token-fixture","lease_generation":"grant-fixture","task_id":"item-fixture","lease_timeout":1000000000}`
	got, err := DecodeWorkerLease([]byte(raw))
	want := promotedLeaseFixture()
	want.TaskSpec = nil
	if err != nil || !sameCanonicalJSON(t, got, want) {
		t.Fatalf("pinned lease: %+v, %v", got, err)
	}
}

func TestPromotedWorkerErrorRoundTrips(t *testing.T) {
	lease := promotedLeaseFixture().ToTaskLease()
	binding := executor.LeaseBinding{Run: lease.Run, ExecutionID: "execution", TaskID: lease.TaskID, Lease: lease.Run.Lease}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	loss := executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: binding.Lease, Reason: executor.LeaseLossExpired, ObservedAt: binding.Run.DispatchedAt}
	for _, tc := range []struct {
		name   string
		wire   *transport.ProtocolError
		decode func(error) error
		check  func(error) bool
	}{
		{"acquisition", LeaseAcquisitionFailure("bind", "store_busy", false), DecodeLeaseAcquisitionError, func(err error) bool {
			var got *LeaseAcquisitionError
			return errors.As(err, &got) && got.Phase == "bind" && got.Category == "store_busy" && got.Outcome == "not_granted"
		}},
		{"renewal", RenewalTransientError(&executor.RenewalTransientError{Binding: binding, Category: "store_busy", Phase: "authority_read"}), func(err error) error { return DecodeRenewalError(ctx, err) }, func(err error) bool {
			var got *executor.RenewalTransientError
			return errors.As(err, &got) && got.Binding.Equal(binding) && got.Category == "store_busy" && got.Phase == "authority_read"
		}},
		{"lease_loss", LeaseLossError(loss), func(err error) error { return DecodeLeaseLossError(ctx, err) }, func(err error) bool {
			var got *executor.LeaseLostError
			return errors.As(err, &got) && sameCanonicalJSON(t, got.Loss, loss)
		}},
		{"loss_report", LeaseLossReportFailure("lease_loss", "store_busy"), DecodeLeaseLossReportError, func(err error) bool {
			var got *LeaseLossReportError
			return errors.As(err, &got) && got.Phase == "lease_loss" && got.Category == "store_busy" && got.Outcome == "not_recorded"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.wire)
			if err != nil {
				t.Fatal(err)
			}
			var received transport.ProtocolError
			if err := json.Unmarshal(raw, &received); err != nil {
				t.Fatal(err)
			}
			if err := tc.decode(&received); !tc.check(err) || !errors.Is(err, &received) {
				t.Fatalf("typed facts or original error lost: %v", err)
			}
			// The legacy lease-loss mapper deliberately accepts extra details.
			// The raw worker_lease_lost request is strict in the test above.
			if tc.name != "lease_loss" {
				received.Details["unexpected_worker_field"] = true
				if tc.check(tc.decode(&received)) {
					t.Fatal("accepted unknown error detail")
				}
			}
		})
	}
}

// sameCanonicalJSON compares wire values by their canonical encoding. Run and
// lease bindings carry identity, so the binding guard forbids comparing them
// with == or reflect.DeepEqual.
func sameCanonicalJSON(t *testing.T, got, want any) bool {
	t.Helper()
	g, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	w, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	return string(g) == string(w)
}
