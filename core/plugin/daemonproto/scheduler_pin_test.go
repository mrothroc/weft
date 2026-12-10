package daemonproto

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSchedulerWireKeys(t *testing.T) {
	now := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	t.Run("lease_v1", func(t *testing.T) {
		raw, err := json.Marshal(SchedulerLeaseParams{Version: 1, Window: FrontierWindow{IDs: []string{"scope"}}})
		if err != nil {
			t.Fatal(err)
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(raw, &keys); err != nil {
			t.Fatal(err)
		}
		if len(keys) != 2 || string(keys["version"]) != "1" || keys["window"] == nil {
			t.Fatalf("v1 lease keys changed: %s", raw)
		}
	})
	t.Run("lease_v2", func(t *testing.T) {
		assertKeys(t, SchedulerLeaseParams{Version: 2, Window: FrontierWindow{IDs: []string{"scope"}}, Action: "acquire", ReservationID: "reservation", ProviderNamespace: "provider", RepoRoot: "/repo", ProducerID: "producer", RequestDigest: "digest"}, []string{"version", "window", "action", "reservation_id", "provider_namespace", "repo_root", "producer_id", "request_digest"})
	})
	assertKeys(t, SchedulerWorkLease{
		LeaseToken: "tok",
		Item:       WorkItem{},
		ExpiresAt:  now,
		Attempt:    1,
	}, []string{"version", "acquisition", "lease_token", "item", "expires_at", "attempt"})
	assertKeys(t, SchedulerLeaseTokenParams{}, []string{"version", "acquisition"})
	assertKeys(t, SchedulerFailParams{}, []string{"version", "acquisition", "reason", "effect_id", "command_digest"})
	assertKeys(t, SchedulerNackParams{}, []string{"version", "acquisition", "reason"})
	assertKeys(t, SchedulerExtendParams{}, []string{"version", "acquisition", "by"})
	assertKeys(t, SchedulerExtendResult{}, []string{"version", "acquisition", "expires_at"})
	assertKeys(t, SchedulerScopeResult{}, []string{"frontier_ids"})
	assertKeys(t, SchedulerOnItemCompleteParams{}, []string{"item_key", "scope_id"})
	assertKeys(t, SchedulerOnItemCompleteResult{}, []string{"scope_changed", "frontier_ids"})

	assertKeys(t, WorkItem{Engine: "fixture", Metadata: map[string]string{"opaque": "value"}}, []string{"key", "kind", "engine", "priority", "payload", "metadata"})
	assertKeys(t, FrontierWindow{IDs: []string{"opaque"}}, []string{"ids"})
}

func TestSchedulerDispatchWireKeys(t *testing.T) {
	t.Run("SchedulerLeaseResult", func(t *testing.T) {
		assertKeys(t, SchedulerLeaseResult{Reason: "pin", Grant: &SchedulerWorkLease{}, OccurrenceID: "pin", AdmissionKey: "pin", GrantState: "pin"}, []string{"version", "reservation_id", "provider_namespace", "repo_root", "producer_id", "request_digest", "state", "receipt_id", "acknowledged_at", "reason", "grant", "occurrence_id", "admission_key", "grant_state"})
	})
	t.Run("SchedulerDispatchOrigin", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchOrigin{}, []string{"provider_namespace", "repo_root", "work_key", "occurrence_id", "admission_key"})
	})
	t.Run("SchedulerDispatchContractResult", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchContractResult{}, []string{"version", "contract", "provider_namespace", "lease_version", "methods", "negative_seal", "transfer", "feedback", "cancellation", "retention"})
	})
	t.Run("SchedulerDispatchPreparation", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchPreparation{}, []string{"version", "preparation_id", "expected_provider_namespace", "begin", "selection"})
	})
	t.Run("SchedulerDispatchTransferParams", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchTransferParams{Preparation: &SchedulerDispatchPreparation{}}, []string{"preparation", "version", "target", "source", "origin", "effect_id", "command_digest"})
	})
	t.Run("SchedulerDispatchTransferReceipt", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchTransferReceipt{}, []string{"version", "origin", "source", "binding", "effect_id", "command_digest", "acknowledged_at"})
	})
	t.Run("SchedulerDispatchTransferResult", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchTransferResult{Preparation: &WorkSessionReserveResult{}}, []string{"preparation", "version", "target", "receipt"})
	})
	t.Run("SchedulerDispatchWorkerGrant", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchWorkerGrant{}, []string{"attempt", "lease_generation", "state"})
	})
	t.Run("SchedulerDispatchExecutionIdentity", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchExecutionIdentity{WorkerGrant: &SchedulerDispatchWorkerGrant{}}, []string{"version", "provider_namespace", "repo_root", "work_key", "admission_key", "provider_admission_key", "run", "origin", "occurrence_id", "selection_acquisition_id", "selection_generation", "state", "accepted", "worker_grant"})
	})
	t.Run("SchedulerDispatchFeedbackReceipt", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchFeedbackReceipt{}, []string{"version", "binding", "worker_grant", "outcome", "acknowledged_at"})
	})
	t.Run("SchedulerDispatchPolicyRequest", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchPolicyRequest{}, []string{"selection", "kind", "parameters"})
	})
	t.Run("SchedulerDispatchPolicyResult", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchPolicyResult{}, []string{"selection", "kind", "input_digest", "result"})
	})
	t.Run("SchedulerDispatchReconcileParams", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchReconcileParams{Policy: &SchedulerDispatchPolicyRequest{}, Cursor: "pin", RunID: "pin"}, []string{"policy", "version", "provider_namespace", "repo_root", "cursor", "limit", "run_id"})
	})
	t.Run("SchedulerDispatchObservation", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchObservation{Outcome: "pin", RecoveryHold: "pin"}, []string{"identity", "transfer", "lifecycle", "outcome", "recovery_hold"})
	})
	t.Run("SchedulerDispatchReconcileResult", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchReconcileResult{Policy: &SchedulerDispatchPolicyResult{}, Cursor: "pin", NextDue: &time.Time{}}, []string{"policy", "version", "provider_namespace", "repo_root", "observations", "cursor", "complete", "next_due"})
	})
	t.Run("SchedulerDispatchCancelParams", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchCancelParams{Source: &SchedulerAcquisition{}, Target: &DispatchLifecycleReadParams{}}, []string{"version", "origin", "source", "target", "effect_id", "command_digest"})
	})
	t.Run("SchedulerDispatchCancelResult", func(t *testing.T) {
		assertKeys(t, SchedulerDispatchCancelResult{}, []string{"version", "origin", "effect_id", "command_digest", "result", "acknowledged_at"})
	})
	t.Run("SchedulerDispatchSelection", func(t *testing.T) { assertKeys(t, SchedulerDispatchSelection{}, []string{"origin", "source"}) })
}
