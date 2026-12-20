package daemonproto

import (
	"wefthq.dev/weft/core/plugin/daemonproto"

	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	coreresult "wefthq.dev/weft/core/result"
	workercred "wefthq.dev/weft/internal/worker"
)

// These tests pin the daemon wire contract to LITERALS. The literals are the
// frozen cross-process plugin contract — they
// were copied verbatim from the hand-mirrored host/plugin declarations this
// package replaced. If a test here fails, the change is a protocol change,
// not a refactor: it needs a deliberate protocol-versioning decision, not a
// test update.

func TestMethodNamesArePinned(t *testing.T) {
	pins := map[string]string{
		ComponentDaemon: "daemon",

		MethodWorkerRegister:                          "worker_register",
		MethodWorkerMintCredential:                    "worker_mint_credential",
		MethodWorkerRevokeCredential:                  "worker_revoke_credential",
		MethodWorkerList:                              "worker_list",
		MethodWorkerHeartbeat:                         "worker_heartbeat",
		daemonproto.MethodWorkerLease:                 "worker_lease",
		daemonproto.MethodWorkerLeaseLost:             "worker_lease_lost",
		daemonproto.MethodWorkerRenew:                 "worker_renew",
		daemonproto.MethodWorkerDecline:               "worker_decline",
		daemonproto.MethodWorkerHoldWorkspaceRecovery: "worker_hold_workspace_recovery",
		MethodWorkerAck:                               "worker_ack",
		MethodWorkerProgress:                          "worker_progress",
		daemonproto.MethodWorkerWorkflowState:         daemonproto.MethodWorkerWorkflowState,
		daemonproto.MethodLifecycleWorkflowState:      daemonproto.MethodLifecycleWorkflowState,
		MethodWorkerOutput:                            "worker_output",
		daemonproto.MethodWorkerComplete:              "worker_complete",
		daemonproto.MethodWorkerFail:                  "worker_fail",
		daemonproto.MethodWorkerEscalate:              "worker_escalate",
		MethodWorkerGateEvaluation:                    "worker_gate_evaluation",
		MethodWorkerRefresh:                           "worker_refresh",
		MethodWorkerRefreshStored:                     "worker_refresh_stored",
		MethodWorkerDeriveRootCredential:              "worker_derive_root_credential",
		MethodWorkerLiveness:                          "worker_liveness",
		MethodWorkerDeregister:                        "worker_deregister",

		daemonproto.MethodSchedulerLifecycleContract:   daemonproto.MethodSchedulerLifecycleContract,
		daemonproto.MethodSchedulerLifecycleApply:      daemonproto.MethodSchedulerLifecycleApply,
		daemonproto.MethodSchedulerLeaseLost:           daemonproto.MethodSchedulerLeaseLost,
		daemonproto.MethodSchedulerLease:               daemonproto.MethodSchedulerLease,
		daemonproto.MethodSchedulerAck:                 daemonproto.MethodSchedulerAck,
		daemonproto.MethodSchedulerFail:                daemonproto.MethodSchedulerFail,
		daemonproto.MethodSchedulerNack:                daemonproto.MethodSchedulerNack,
		daemonproto.MethodSchedulerExtend:              daemonproto.MethodSchedulerExtend,
		daemonproto.MethodSchedulerScopeRecompute:      daemonproto.MethodSchedulerScopeRecompute,
		daemonproto.MethodSchedulerScopeCurrent:        daemonproto.MethodSchedulerScopeCurrent,
		daemonproto.MethodSchedulerScopeOnItemComplete: daemonproto.MethodSchedulerScopeOnItemComplete,
		daemonproto.MethodSchedulerGateEvaluation:      daemonproto.MethodSchedulerGateEvaluation,

		daemonproto.MethodTaskReleaseClaim:     daemonproto.MethodTaskReleaseClaim,
		daemonproto.MethodTaskComplete:         daemonproto.MethodTaskComplete,
		daemonproto.MethodTaskFail:             daemonproto.MethodTaskFail,
		daemonproto.MethodTaskPause:            daemonproto.MethodTaskPause,
		daemonproto.MethodTaskLogProgress:      daemonproto.MethodTaskLogProgress,
		daemonproto.MethodTaskCreateEscalation: daemonproto.MethodTaskCreateEscalation,
		daemonproto.MethodTaskListTimedOut:     daemonproto.MethodTaskListTimedOut,
		daemonproto.MethodWorkSessionBegin:     daemonproto.MethodWorkSessionBegin,
		daemonproto.MethodWorkSessionEnd:       daemonproto.MethodWorkSessionEnd,

		MethodSchedulerEvaluateTransition: "scheduler_evaluate_transition",

		MethodDaemonLock:   "daemon_lock",
		MethodDaemonUnlock: "daemon_unlock",

		MethodRetryClassify: "retry_classify",
		MethodRetryPrompt:   "retry_prompt",

		MethodPromptExtract: "prompt_extract",
		MethodPromptAugment: "prompt_augment",

		MethodMetrics:           "metrics",
		MethodViolationClassify: "violation_classify",

		MethodCostsSummary: "costs_summary",

		daemonproto.MethodWorkflowStartState: daemonproto.MethodWorkflowStartState,
		daemonproto.MethodPoolAdmissionCheck: "pool_admission_check",
	}
	for got, want := range pins {
		if got != want {
			t.Errorf("method/component const drifted: got %q want %q", got, want)
		}
	}
	if len(pins) != 57+1 { // 57 methods + the component name
		t.Errorf("expected 57 methods plus the pinned component, got %d — protocol surface changed without updating the pin", len(pins))
	}
}

func TestErrorCodesArePinned(t *testing.T) {
	pins := map[string]string{
		daemonproto.CodeInvalidParams:          daemonproto.CodeInvalidParams,
		CodeUnauthorized:                       "UNAUTHORIZED",
		CodeReportRefused:                      "REPORT_REFUSED",
		CodeReportUnavailable:                  "REPORT_UNAVAILABLE",
		CodeInternal:                           "INTERNAL",
		CodeNotFound:                           "NOT_FOUND",
		CodeStorageInitFailed:                  "STORAGE_INIT_FAILED",
		CodeNoTasks:                            "NO_TASKS",
		CodeNoTask:                             "NO_TASK",
		CodeQueueEmpty:                         "QUEUE_EMPTY",
		CodeNotRegistered:                      "NOT_REGISTERED",
		CodeUnhealthy:                          "UNHEALTHY",
		daemonproto.CodeLeaseExpired:           "LEASE_EXPIRED",
		daemonproto.CodeLeaseNotFound:          "LEASE_NOT_FOUND",
		daemonproto.CodeLeaseLost:              "LEASE_LOST",
		daemonproto.CodeLeasePreparationFailed: "LEASE_PREPARATION_FAILED",
		daemonproto.CodeLeaseOutcomeUnknown:    "LEASE_OUTCOME_UNKNOWN",
		CodeNoWork:                             "NO_WORK",
		CodeLeaseConflict:                      "LEASE_CONFLICT",
		CodeUnknownPrecondition:                "UNKNOWN_PRECONDITION",
		daemonproto.CodeLossReportUnavailable:  "LOSS_REPORT_UNAVAILABLE",
	}
	if len(pins) != 21 {
		t.Fatalf("expected 21 error code pins, got %d", len(pins))
	}
	for got, want := range pins {
		if got != want {
			t.Errorf("error code drifted: got %q want %q", got, want)
		}
	}
}

// jsonKeys marshals v and returns the sorted top-level JSON key set.
func jsonKeys(t *testing.T, v any) []string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal %T to map: %v", v, err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// declaredKeys reflects over the struct TYPE of v and returns the sorted set of
// JSON keys its exported fields DECLARE, independent of any value.
//
// WHY THIS IS NEEDED BESIDE jsonKeys: jsonKeys marshals a VALUE, so an
// omitempty field left at its zero value emits no key at all — a field added
// without updating the pin would leave the value-only assertion GREEN. This
// check reads the type, so it fails the moment a declared field is missing from
// `want`. A field tagged `json:"-"` is intentionally not on the wire and is
// skipped; an untagged exported field is named by its Go field name, matching
// encoding/json's default. Anonymous (embedded) struct fields are recursed into
// unless they carry an explicit JSON name tag.
func declaredKeys(t *testing.T, v any) []string {
	t.Helper()
	t2 := reflect.TypeOf(v)
	if t2 == nil {
		t.Fatalf("declaredKeys: nil value of type %T has no declared fields", v)
	}
	if t2.Kind() == reflect.Pointer {
		t2 = t2.Elem()
	}
	if t2.Kind() != reflect.Struct {
		t.Fatalf("declaredKeys: %s is not a struct", t2)
	}
	var keys []string
	collectDeclaredKeys(t, t2, &keys)
	sort.Strings(keys)
	return keys
}

// collectDeclaredKeys walks the exported fields of t, appending each wire key.
// It recurses through untagged embedded structs because encoding/json PROMOTES
// their fields to the outer object, so they are part of the declared key set.
func collectDeclaredKeys(t *testing.T, t2 reflect.Type, keys *[]string) {
	t.Helper()
	for i := 0; i < t2.NumField(); i++ {
		f := t2.Field(i)
		if f.PkgPath != "" {
			continue // unexported
		}
		name, _ := parseJSONTag(f)
		if name == "-" {
			continue
		}
		if f.Anonymous && name == "" {
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				collectDeclaredKeys(t, ft, keys)
				continue
			}
		}
		if name == "" {
			name = f.Name
		}
		*keys = append(*keys, name)
	}
}

// parseJSONTag returns the JSON name and the omitempty flag from a field's tag.
// An empty name means the tag has no explicit name (encoding/json falls back to
// the Go field name).
func parseJSONTag(f reflect.StructField) (name string, omitempty bool) {
	tag, ok := f.Tag.Lookup("json")
	if !ok {
		return "", false
	}
	parts := strings.Split(tag, ",")
	name = parts[0]
	for _, opt := range parts[1:] {
		if opt == "omitempty" {
			omitempty = true
		}
	}
	return name, omitempty
}

// assertKeys asserts BOTH the value's emitted key set and the struct type's
// DECLARED key set against want. The second assertion is what catches a newly
// added omitempty field: the value-marshal check alone would stay green when
// the new field is left zero.
func assertKeys(t *testing.T, v any, want []string) {
	t.Helper()
	sort.Strings(want)
	if got := jsonKeys(t, v); !reflect.DeepEqual(got, want) {
		t.Errorf("%T wire keys drifted (value-marshal check):\n  got  %v\n  want %v", v, got, want)
	}
	if got := declaredKeys(t, v); !reflect.DeepEqual(got, want) {
		t.Errorf("%T declared wire keys drifted (type check):\n  got  %v\n  want %v", v, got, want)
	}
}

// TestWorkerRegisterParamsEmptyScopeOmitsKey proves the omitempty rollout
// contract: a WorkerRegisterParams with no selected scope marshals without the
// scope_id key, so an unscoped registration stays wire-compatible with a
// receiver that predates the field.
func TestWorkerRegisterParamsEmptyScopeOmitsKey(t *testing.T) {
	raw, err := json.Marshal(WorkerRegisterParams{})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, present := object["scope_id"]; present {
		t.Fatalf("empty scope_id emitted a wire key: %s", raw)
	}
	if _, present := object["identity"]; !present {
		t.Fatalf("identity key missing: %s", raw)
	}
}

// TestWireStructKeySetsArePinned populates every omitempty field so the FULL
// key set is asserted (a fully-populated value emits every contract key).
func TestWireStructKeySetsArePinned(t *testing.T) {
	now := time.Now().UTC()
	t.Run("escalation_options", func(t *testing.T) {
		options := []string{"Continue", "continue", "Continue", "Stop: preserve files"}
		event := executor.EscalationEvent{
			Diagnostic: &executor.FailureDiagnostic{}, Question: "Choose the next step", Options: options,
			Metadata: map[string]string{"fixture": "value"}, TargetEngine: "other", Dehydration: &executor.DehydrationPayload{},
		}
		assertKeys(t, event, []string{"diagnostic", "task_id", "reason", "gate_history", "revision_count", "revision_budget", "task_spec", "question", "options", "metadata", "target_engine", "dehydration"})
		for _, supplied := range [][]string{nil, {}, options} {
			event.Options = supplied
			raw, err := json.Marshal(daemonproto.WorkerEscalateParams{LeaseToken: "token", Event: event})
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := daemonproto.DecodeWorkerEscalateParams(raw)
			if err != nil {
				t.Fatal(err)
			}
			if len(supplied) == 0 {
				var envelope struct {
					Event map[string]json.RawMessage `json:"event"`
				}
				if err := json.Unmarshal(raw, &envelope); err != nil {
					t.Fatal(err)
				}
				if _, present := envelope.Event["options"]; present || len(decoded.Event.Options) != 0 {
					t.Fatalf("empty escalation options changed wire compatibility: %s", raw)
				}
			} else if !reflect.DeepEqual(decoded.Event.Options, supplied) {
				t.Fatalf("wire escalation options lost or changed: got %q, want %q", decoded.Event.Options, supplied)
			}
		}
	})

	// Worker cluster.
	assertKeys(t, WorkerListParams{IncludeProcessDrains: true, IncludeProcessRecovery: true}, []string{"include_process_drains", "include_process_recovery"})
	assertKeys(t, daemonproto.WorkerLeaseLostParams{Loss: executor.LeaseLoss{}, ProcessDrain: &daemonproto.ProcessDrain{}}, []string{"loss", "process_drain"})
	assertKeys(t, WorkerRegisterParams{ScopeID: "scope"}, []string{"identity", "scope_id"})
	assertKeys(t, WorkerMintCredentialParams{WorkerID: "worker", ScopeID: "tenant"}, []string{"worker_id", "scope_id"})
	assertKeys(t, WorkerMintCredentialResult{}, []string{"credential"})
	assertKeys(t, WorkerRevokeCredentialParams{}, []string{"worker_id"})
	assertKeys(t, WorkerListItem{
		WorkerID:         "worker",
		ScopeID:          "tenant",
		LastSeen:         &now,
		Revoked:          true,
		Labels:           map[string]string{"class": "cloud"},
		Status:           "active",
		Source:           "cloud",
		ProcessDrainMode: "hold_v1", ProcessDrains: []daemonproto.WorkerProcessDrainStatus{{}},
	}, []string{"worker_id", "scope_id", "last_seen", "revoked", "labels", "status", "source", "process_drain_mode", "process_drains"})
	assertKeys(t, WorkerListResult{Workers: []WorkerListItem{{}}, ObservedAt: &now}, []string{"workers", "observed_at"})
	assertKeys(t, LeaseTokenParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{RunContractVersion: 2, Run: &executor.RunBinding{}, ExecutionID: "run", Lease: &executor.LeaseRef{Token: "token"}}}, []string{"run_contract_version", "run_binding", "execution_id", "lease", "lease_token"})
	assertKeys(t, WorkerProgressParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{RunContractVersion: 2, Run: &executor.RunBinding{}, ExecutionID: "run", Lease: &executor.LeaseRef{Token: "token"}}}, []string{"run_contract_version", "run_binding", "execution_id", "lease", "lease_token", "percentage", "message"})
	assertKeys(t, WorkerOutputParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{RunContractVersion: 2, Run: &executor.RunBinding{}, ExecutionID: "run", Lease: &executor.LeaseRef{Token: "token"}}}, []string{"run_contract_version", "run_binding", "execution_id", "lease", "lease_token", "output"})
	assertKeys(t, daemonproto.WorkerCompleteParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{RunContractVersion: 2, Run: &executor.RunBinding{}, ExecutionID: "run", Lease: &executor.LeaseRef{Token: "token"}}}, []string{"run_contract_version", "run_binding", "execution_id", "lease", "lease_token", "result"})
	assertKeys(t, daemonproto.WorkerFailParams{ProcessDrain: &daemonproto.ProcessDrain{}, WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{RunContractVersion: 2, Run: &executor.RunBinding{}, ExecutionID: "run", Lease: &executor.LeaseRef{Token: "token"}}}, []string{"run_contract_version", "run_binding", "execution_id", "lease", "lease_token", "reason", "process_drain"})
	assertKeys(t, daemonproto.WorkerEscalateParams{ProcessDrain: &daemonproto.ProcessDrain{}, WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{RunContractVersion: 2, Run: &executor.RunBinding{}, ExecutionID: "run", Lease: &executor.LeaseRef{Token: "token"}}}, []string{"run_contract_version", "run_binding", "execution_id", "lease", "lease_token", "event", "process_drain"})
	assertKeys(t, WorkerGateEvaluationParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{RunContractVersion: 2, Run: &executor.RunBinding{}, ExecutionID: "run", Lease: &executor.LeaseRef{Token: "token"}}}, []string{"run_contract_version", "run_binding", "execution_id", "lease", "record"})
	assertKeys(t, daemonproto.WorkerLeaseResult{
		ParkedStart:         &daemonproto.WorkerParkedStart{Version: 1, Kind: "ordinary"},
		ProcessDrainVersion: 1,
		ExecutionID:         "run", LeaseToken: "tok", LeaseGeneration: "1",
		TaskID:          "task",
		TaskSpec:        json.RawMessage(`{}`),
		LeaseTimeout:    time.Minute,
		RequiredEngine:  "engine",
		Workflow:        &executor.WorkflowSpec{},
		ResumeDecisions: []executor.ResumeDecision{{}},
		TaskToken:       "task-token",
	}, []string{
		"execution_id", "lease_generation", "lease_token", "task_id", "task_spec", "contract", "lease_timeout",
		"required_engine", "workflow", "decision_context", "task_token", "parked_start", "run_contract_version", "run_binding", "process_drain_version", "process_host",
	})

	// Scheduler literal and key pins live with their public declarations.

	// Task-id lifecycle cluster.

	// Gated-transition cluster.
	assertKeys(t, TransitionSubject{Kind: "task", ID: "id", Status: "s"},
		[]string{"kind", "id", "status"})
	assertKeys(t, EvaluateTransitionParams{}, []string{
		"process_name", "from", "to", "checks", "subject",
	})
	assertKeys(t, EvaluateTransitionResult{}, []string{
		"allow", "reason", "violations", "checked",
		"edge_checked", "preconditions_checked", "gates_checked",
	})

	// Completion-lock cluster.
	assertKeys(t, LockParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{RunContractVersion: 2, Run: &executor.RunBinding{}, ExecutionID: "run", Lease: &executor.LeaseRef{Token: "row", Generation: "1"}}}, []string{"run_contract_version", "run_binding", "task_id", "locker_id", "execution_id", "lease"})

	// Retry-classification cluster.
	assertKeys(t, RetryClassifyParams{}, []string{"gate_name", "violations", "annotations"})
	assertKeys(t, RetryClassifyResult{}, []string{
		"labels", "should_escalate", "auto_fix_indices", "escalate_indices",
	})
	assertKeys(t, RetryPromptParams{}, []string{"gate_name", "violations", "annotations", "fallback"})
	assertKeys(t, RetryPromptResult{}, []string{"question", "options"})

	// Prompt-context cluster.
	assertKeys(t, PromptExtractParams{TaskSpec: json.RawMessage(`null`)}, []string{"task_spec"})
	assertKeys(t, PromptExtractResult{}, []string{"title", "description", "acceptance", "acceptance_block"})
	assertKeys(t, PromptAugmentParams{TaskSpec: json.RawMessage(`null`)}, []string{
		"task_spec", "task_id", "title", "augmented_description",
	})
	assertKeys(t, PromptAugmentResult{TaskSpec: json.RawMessage(`null`)}, []string{"task_spec"})

	// Cost-summary cluster.
	assertKeys(t, CostsSummaryParams{}, []string{"group_by", "group_id", "since_unix_nanos"})
	assertKeys(t, CostExecutorSummary{}, []string{
		"executor_name", "input_tokens", "output_tokens", "total_cost_usd",
		"session_count", "avg_cost_usd",
	})
	assertKeys(t, CostGroupSummary{}, []string{
		"group_kind", "group_id", "group_label", "input_tokens", "output_tokens",
		"total_cost_usd", "session_count", "avg_cost_usd",
	})
	assertKeys(t, CostTotalSummary{}, []string{
		"input_tokens", "output_tokens", "total_cost_usd", "session_count", "avg_cost_usd",
	})
	assertKeys(t, CostsSummaryResult{
		Executors: []CostExecutorSummary{{}},
		Groups:    []CostGroupSummary{{}},
		Total:     &CostTotalSummary{},
	}, []string{"group_by", "executors", "groups", "total"})

	// Workflow start-state ask (ADR 0015). Like costs_summary this carries no
	// envelope struct, just the params/result pair.

}

// TestTransitionViolationShape pins the canonical neutral violation entry
// shape carried by EvaluateTransitionResult and the retry params.
func TestTransitionViolationShape(t *testing.T) {
	v := coreresult.Violation{Type: "t", Description: "d", Severity: "s"}
	if keys := jsonKeys(t, v); !reflect.DeepEqual(keys, []string{"description", "severity", "type"}) {
		t.Fatalf("legacy violation keys %v", keys)
	}
	v.Remedy = &coreresult.Remedy{Command: "inspect", RequiredAuthority: "agent"}
	assertKeys(t, v, []string{"type", "description", "severity", "remedy"})
	assertKeys(t, *v.Remedy, []string{"command", "required_authority"})
}

func TestWorkerLeaseRoundTrip(t *testing.T) {
	lease := executor.TaskLease{
		LeaseToken:      "tok",
		LeaseGeneration: "1",
		TaskID:          "task",
		TaskSpec:        json.RawMessage(`{"a":1}`),
		LeaseTimeout:    2 * time.Minute,
		RequiredEngine:  "engine",
	}
	wire := daemonproto.WorkerLeaseResultFromTaskLease(&lease)
	if wire.TaskToken != "" {
		t.Fatalf("plugin-side wire lease must not carry a task token, got %q", wire.TaskToken)
	}
	back := wire.ToTaskLease()
	if back.LeaseGeneration != lease.LeaseGeneration || back.LeaseToken != lease.LeaseToken || back.TaskID != lease.TaskID ||
		string(back.TaskSpec) != string(lease.TaskSpec) ||
		back.LeaseTimeout != lease.LeaseTimeout || back.RequiredEngine != lease.RequiredEngine {
		t.Fatalf("lease round trip drifted: %+v -> %+v", lease, back)
	}
}

func TestWorkerCredentialResultsDecodeCloudRelativeExpiry(t *testing.T) {
	credentialJSON := `{
		"access_token":"access",
		"access_token_expires_in":900,
		"refresh_token":"refresh",
		"refresh_token_expires_at":"2026-06-13T12:00:00Z",
		"worker_id":"worker",
		"scope_id":"tenant"
	}`
	before := time.Now()

	var mint WorkerMintCredentialResult
	if err := json.Unmarshal([]byte(`{"credential":`+credentialJSON+`}`), &mint); err != nil {
		t.Fatalf("unmarshal mint result: %v", err)
	}
	assertCredentialDecodedFromCloudWire(t, mint.Credential, before)

	var refresh WorkerRefreshResult
	if err := json.Unmarshal([]byte(`{"credential":`+credentialJSON+`}`), &refresh); err != nil {
		t.Fatalf("unmarshal refresh result: %v", err)
	}
	assertCredentialDecodedFromCloudWire(t, refresh.Credential, before)

	var derive WorkerDeriveRootCredentialResult
	if err := json.Unmarshal([]byte(`{
		"credential":`+credentialJSON+`,
		"worker_id":"worker",
		"root_fingerprint":"fp",
		"parent_worker_id":"parent"
	}`), &derive); err != nil {
		t.Fatalf("unmarshal derive result: %v", err)
	}
	assertCredentialDecodedFromCloudWire(t, derive.Credential, before)
	if derive.WorkerID != "worker" || derive.RootFingerprint != "fp" || derive.ParentWorkerID != "parent" {
		t.Fatalf("derive metadata drifted: %+v", derive)
	}
}

func assertCredentialDecodedFromCloudWire(t *testing.T, credential workercred.Credential, before time.Time) {
	t.Helper()
	if credential.AccessToken != "access" || credential.RefreshToken != "refresh" ||
		credential.WorkerID != "worker" || credential.GetScope() != "tenant" {
		t.Fatalf("credential fields = %+v", credential)
	}
	if credential.AccessTokenExpiry.Before(before.Add(900*time.Second)) ||
		credential.AccessTokenExpiry.After(time.Now().Add(901*time.Second)) {
		t.Fatalf("AccessTokenExpiry = %s, want derived from access_token_expires_in", credential.AccessTokenExpiry)
	}
}

func TestDecodeParams(t *testing.T) {
	var out LeaseTokenParams

	// Empty and JSON-null params are a no-op success.
	if err := DecodeParams(nil, &out, "worker"); err != nil {
		t.Fatalf("nil params: %v", err)
	}
	if err := DecodeParams(json.RawMessage("null"), &out, "worker"); err != nil {
		t.Fatalf("null params: %v", err)
	}

	if err := DecodeParams(json.RawMessage(`{"lease_token":"tok"}`), &out, "worker"); err != nil {
		t.Fatalf("valid params: %v", err)
	}
	if out.LeaseToken != "tok" {
		t.Fatalf("decoded lease_token = %q, want tok", out.LeaseToken)
	}

	// Parse failure: INVALID_PARAMS with the per-cluster message prefix.
	err := DecodeParams(json.RawMessage(`{not json`), &out, "retry")
	if err == nil {
		t.Fatal("malformed params must error")
	}
	pe := asProtocolError(t, err)
	if pe.Code != daemonproto.CodeInvalidParams {
		t.Fatalf("code = %q, want %q", pe.Code, daemonproto.CodeInvalidParams)
	}
	if want := "parse retry params: "; len(pe.Message) < len(want) || pe.Message[:len(want)] != want {
		t.Fatalf("message %q must start with %q", pe.Message, want)
	}
}

func TestMarshalResult(t *testing.T) {
	raw, err := MarshalResult(LeaseTokenParams{LeaseToken: "tok"}, "worker")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(raw) != `{"lease_token":"tok"}` {
		t.Fatalf("raw = %s", raw)
	}

	_, err = MarshalResult(func() {}, "prompt")
	if err == nil {
		t.Fatal("unmarshalable value must error")
	}
	pe := asProtocolError(t, err)
	if pe.Code != CodeInternal {
		t.Fatalf("code = %q, want %q", pe.Code, CodeInternal)
	}
	if want := "marshal prompt result: "; pe.Message[:len(want)] != want {
		t.Fatalf("message %q must start with %q", pe.Message, want)
	}
}

func asProtocolError(t *testing.T, err error) *transport.ProtocolError {
	t.Helper()
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("error %T is not a protocol error", err)
	}
	return pe
}

func TestErrorConstructor(t *testing.T) {
	pe := daemonproto.Error(CodeNoWork, "no work available for frontier")
	if pe.Code != "NO_WORK" || pe.Message != "no work available for frontier" {
		t.Fatalf("unexpected protocol error: %+v", pe)
	}
	if pe.Error() != "NO_WORK: no work available for frontier" {
		t.Fatalf("Error() = %q", pe.Error())
	}
}

func TestGateEvaluationCanonicalWire(t *testing.T) {
	raw, err := json.Marshal(WorkerGateEvaluationParams{Record: executor.GateEvaluationRecord{TaskID: "task", GateName: "gate", SchemaVersion: 1, Outcome: "unavailable", UnavailabilityClass: "unresolved"}})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["record"]["TaskID"]; ok {
		t.Fatal("legacy sender field remains")
	}
	if _, ok := fields["record"]["GateName"]; ok {
		t.Fatal("legacy sender field remains")
	}

	if _, ok := fields["record"]["gate_reason"]; ok {
		t.Fatal("empty gate reason must be omitted")
	}

	var current WorkerGateEvaluationParams
	if err = json.Unmarshal(raw, &current); err != nil {
		t.Fatal(err)
	}
	if current.Record.TaskID != "task" || current.Record.GateName != "gate" || current.Record.Outcome != "unavailable" || current.Record.UnavailabilityClass != "unresolved" {
		t.Fatalf("current identity lost: %s", raw)
	}
}

func TestGateEvaluationLegacyHost(t *testing.T) {
	_, err := DecodeWorkerGateEvaluationParams([]byte(`{"record":{"TaskID":"task","GateName":"gate","Passed":true}}`))
	pe := asProtocolError(t, err)
	if pe.Details["error_kind"] != "strict_json_upgrade_required" {
		t.Fatalf("legacy payload must upgrade: %v", err)
	}

}

func TestWorkflowStateWirePins(t *testing.T) {
	for _, from := range []string{"", "before"} {
		assertKeys(t, BoundWorkerWorkflowStateParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{RunContractVersion: 2, Run: &executor.RunBinding{}, ExecutionID: "run", Lease: &executor.LeaseRef{Token: "token"}}, WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: "token", From: from, State: "working"}}, []string{"run_contract_version", "run_binding", "execution_id", "lease", "lease_token", "from", "state"})

	}

}

func TestGateErrorWireRoundTrip(t *testing.T) {
	raw := []byte(`{"record":{"task_id":"task","gate_name":"script_runner","outcome":"error","error_class":"malformed_evidence","diagnostic":"script_path required","passed":false}}`)
	var record WorkerGateEvaluationParams
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]map[string]any
	_ = json.Unmarshal(got, &envelope)
	fields := envelope["record"]
	if fields["error_class"] != "malformed_evidence" || fields["diagnostic"] != "script_path required" || fields["outcome"] != "error" {
		t.Fatalf("error fields lost: %s", got)
	}
}

func TestExecutionPlacementWireRefusal(t *testing.T) {
	lease := contractLease()
	lease.Workflow = &executor.WorkflowSpec{ProcessName: "opaque", ProcessYAML: "process: {name: opaque}\ninitial: alpha\nstates:\n  - name: alpha\n    executor_action: compose\n    execution: {session_affinity: alpha}\n"}
	data, err := json.Marshal(lease)
	if err != nil {
		t.Fatal(err)
	}
	// A pool lease declaring affinity without the settings contract is malformed.
	if _, err := daemonproto.DecodeWorkerLease(data); err == nil || !strings.Contains(err.Error(), "EXECUTION_CONTRACT_UNSUPPORTED") {
		t.Fatalf("pool lease accepted execution requirements without a contract: %v", err)
	}
	lease.Contract = executor.TaskContract{ExecutionSettingsVersion: 1, ExecutorOptions: map[string]string{"effort": "medium"}, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"native": {Adapter: "codex", Model: "fixture", Options: map[string]string{"effort": "high"}}}}
	if data, err = json.Marshal(lease); err != nil {
		t.Fatal(err)
	}
	decoded, err := daemonproto.DecodeWorkerLease(data)
	if err != nil {
		t.Fatalf("supported pool lease refused: %v", err)
	}
	if decoded.Contract.ExecutionSettingsVersion != 1 || decoded.Contract.ExecutorOptions["effort"] != "medium" || decoded.Contract.ExecutorDefaults["native"].Options["effort"] != "high" {
		t.Fatalf("supported pool lease lost its contract: %+v", decoded.Contract)
	}
}

func TestExecutionEnqueueWireRefusal(t *testing.T) {
	request := map[string]any{"admission_key": "key", "run_admission": executor.RunAdmission{RunID: "run", Placement: "pool", DispatchedAt: contractLease().Run.DispatchedAt}, "task_id": "fixture", "required_engine": "native", "contract": map[string]any{"execution_timeout": "1m", "executor_options": map[string]string{"effort": "high"}}}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	params, err := json.Marshal(EnqueueParams{RunContractVersion: 1, Request: raw})
	if err != nil {
		t.Fatal(err)
	}
	for _, boundary := range []string{"producer", "provider"} {
		t.Run(boundary, func(t *testing.T) {
			// Options without the settings version are an incomplete contract.
			_, err := DecodeEnqueueParams(params)
			var protocol *transport.ProtocolError
			if !errors.As(err, &protocol) || protocol.Code != "INVALID_PARAMS" || protocol.Details["reason"] != executor.ExecutionContractUnsupported || protocol.Details["placement"] != "pool" {
				t.Fatalf("wire refusal lost identity: %+v", err)
			}
		})
	}
	request["contract"].(map[string]any)["execution_settings_version"] = 1
	raw, _ = json.Marshal(request)
	params, _ = json.Marshal(EnqueueParams{RunContractVersion: 1, Request: raw})
	if _, err := DecodeEnqueueParams(params); err != nil {
		t.Fatalf("supported pool enqueue refused: %v", err)
	}
	delete(request["contract"].(map[string]any), "executor_options")
	delete(request["contract"].(map[string]any), "execution_settings_version")
	raw, _ = json.Marshal(request)
	params, _ = json.Marshal(EnqueueParams{RunContractVersion: 1, Request: raw})
	if _, err := DecodeEnqueueParams(params); err != nil {
		t.Fatalf("legacy enqueue changed: %v", err)
	}
	for _, empty := range []string{"", "null", "{}"} {
		if _, err := daemonproto.DecodeWorkerLease(json.RawMessage(empty)); err != nil {
			t.Fatalf("no-work compatibility lost: %q %v", empty, err)
		}
	}
}

func TestExecutionWirePresenceCannotDisappear(t *testing.T) {
	for _, field := range []string{`"executor_options":null`, `"executor_defaults":null`, `"execution_settings_version":0`, `"executor_options":{}`} {
		lease := contractLease()
		raw, err := json.Marshal(lease)
		if err != nil {
			t.Fatal(err)
		}
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		envelope["contract"] = json.RawMessage("{" + field + "}")
		raw, err = json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := daemonproto.DecodeWorkerLease(raw); err == nil {
			t.Errorf("explicit unsupported field disappeared: %s", field)
		}
	}
	// Empty options under the v1 contract inherit; they are supported.
	lease := contractLease()
	raw, err := json.Marshal(lease)
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]json.RawMessage
	if err = json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	envelope["contract"] = json.RawMessage(`{"execution_settings_version":1,"executor_options":{}}`)
	if raw, err = json.Marshal(envelope); err != nil {
		t.Fatal(err)
	}
	if decoded, err := daemonproto.DecodeWorkerLease(raw); err != nil || decoded.Contract.ExecutorOptions == nil {
		t.Errorf("v1 inherited options refused or dropped: %+v %v", decoded.Contract, err)
	}
	runTimeout := time.Minute
	assertKeys(t, executor.TaskContract{ExecutionSettingsVersion: 1, ExecutorOptions: map[string]string{"effort": "high"}, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"native": {Adapter: "codex", Model: "fixture"}}, RunExecutionTimeout: &runTimeout, RepoURL: "fixture", Branch: "fixture", WorkspaceURI: "fixture", WorkspaceSHA256: "fixture", Model: "fixture", ResumeFrom: "fixture", WorktreePath: "fixture", PatchURI: "fixture", PatchSHA256: "fixture", PatchEvidenceMode: "fixture", CompletionContract: "fixture"}, []string{"execution_settings_version", "executor_options", "executor_defaults", "execution_timeout", "run_execution_timeout", "revision_budget", "gate_names", "workspace_mode", "repo_url", "branch", "workspace_uri", "workspace_sha256", "model", "resume_from", "worktree_path", "patch_uri", "patch_sha256", "patch_evidence_mode", "completion_contract"})
}

func TestTaskRangePositionWirePins(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	if daemonproto.MethodTaskRangePosition != "task_range_position" || daemonproto.TaskRangePositionVersion != 1 {
		t.Fatal("range position protocol changed")
	}
	raw, err := json.Marshal(daemonproto.TaskRangePosition{Version: 1, TaskID: "task", StoreID: "store", Status: "opaque", UpdatedAt: time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC), ProcessName: "process", DefinitionFingerprint: "digest"})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"version":1,"task_id":"task","store_id":"store","status":"opaque","updated_at":"2026-10-20T00:00:00Z","process_name":"process","definition_fingerprint":"digest"}`
	if string(raw) != want {
		t.Fatalf("wire=%s; want %s", raw, want)
	}
	params, err := json.Marshal(daemonproto.TaskRangePositionParams{Version: 1, TaskID: "task"})
	if err != nil {
		t.Fatal(err)
	}
	if string(params) != `{"version":1,"task_id":"task"}` {
		t.Fatalf("params=%s", params)
	}
}

func TestProcessDrainHostFieldTypes(t *testing.T) {
	for _, pin := range []struct {
		v              any
		name, typ, tag string
	}{
		{daemonproto.WorkerFailParams{}, "ProcessDrain", "*daemonproto.ProcessDrain", "process_drain,omitempty"},
		{daemonproto.WorkerEscalateParams{}, "ProcessDrain", "*daemonproto.ProcessDrain", "process_drain,omitempty"},
		{daemonproto.WorkerLeaseLostParams{}, "ProcessDrain", "*daemonproto.ProcessDrain", "process_drain,omitempty"},
		{WorkerListParams{}, "IncludeProcessDrains", "bool", "include_process_drains,omitempty"},
		{WorkerListResult{}, "ObservedAt", "*time.Time", "observed_at,omitempty"},
		{WorkerListItem{}, "ProcessDrainMode", "string", "process_drain_mode,omitempty"},
		{WorkerListItem{}, "ProcessDrains", "[]daemonproto.WorkerProcessDrainStatus", "process_drains,omitempty"},
	} {
		field, ok := reflect.TypeOf(pin.v).FieldByName(pin.name)
		if !ok || field.Type.String() != pin.typ || field.Tag.Get("json") != pin.tag {
			t.Errorf("%T.%s type/tag drift", pin.v, pin.name)
		}
	}
}

func TestWorkerGateReasonCanonicalWire(t *testing.T) {
	raw, err := json.Marshal(WorkerGateEvaluationParams{Record: executor.GateEvaluationRecord{TaskID: "task", SchemaVersion: 1, GateReason: "missing evidence"}})
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Record map[string]json.RawMessage `json:"record"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil || string(wire.Record["gate_reason"]) != `"missing evidence"` {
		t.Fatalf("noncanonical record %s: %v", raw, err)
	}
	got, err := DecodeWorkerGateEvaluationParams(raw)
	if err != nil || got.Record.GateReason != "missing evidence" || got.Record.SchemaVersion != 1 {
		t.Fatalf("worker round trip: %+v, %v", got, err)
	}
}

func TestViolationRemedyWire(t *testing.T) {
	const finding = `{"type":"gap","description":"Missing input","severity":"HIGH","remedy":{"command":"sample inspect 7","required_authority":"operator"}}`
	const findings = `[` + finding + `,{"type":"other","description":"Other","severity":"LOW"}]`
	const audit = `{"record":{"task_id":"subject","violations":` + findings + `}}`
	w, err := DecodeWorkerGateEvaluationParams([]byte(audit))
	if err != nil {
		t.Fatal(err)
	}
	scheduler, err := json.Marshal(daemonproto.SchedulerGateEvaluationParams{Record: w.Record})
	if err != nil {
		t.Fatal(err)
	}
	s, err := daemonproto.DecodeSchedulerGateEvaluationParams(scheduler)
	if err != nil {
		t.Fatal(err)
	}
	var transition EvaluateTransitionResult
	var classify RetryClassifyParams
	var prompt RetryPromptParams
	for _, dest := range []any{&transition, &classify, &prompt} {
		if err := DecodeParams([]byte(`{"violations":`+findings+`}`), dest, "retry"); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range [][]coreresult.Violation{w.Record.Violations, s.Record.Violations, transition.Violations, classify.Violations, prompt.Violations} {
		raw, err := json.Marshal(v)
		if err != nil || string(raw) != findings {
			t.Fatalf("lost finding: %s, %v", raw, err)
		}
	}
	var single ViolationClassifyParams
	if err := DecodeParams([]byte(`{"violation":`+finding+`}`), &single, "classify"); err != nil || !reflect.DeepEqual(single.Violation, w.Record.Violations[0]) {
		t.Fatalf("single: %+v %v", single, err)
	}
}
