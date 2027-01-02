package daemonproto

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
)

func TestPublicWireLiterals(t *testing.T) {
	for _, p := range [][2]string{
		{RefusalKindArtifactOutputRewrite, "artifact_output_rewrite"},
		{RefusalKindClaimedByOther, "claimed_by_other"},
		{RefusalKindStatusNotClaimable, "status_not_claimable"},
		{MethodRunContinuationV1, "run_continuation_v1"},
		{RunContinuationLabel, "weft.run_continuation"},
		{CapabilityRunContinuation, "daemon:run-continuation-v1"},
		{ImportParked, "import_parked"},
		{CapabilityProcessDrainHold, "execution:process-drain-hold-v1"},
		{CapabilityProcessDrainRecovery, "execution:process-drain-recovery-v1"},
		{MethodWorkerProcessRecord, "worker_process_record"},
		{MethodWorkerProcessRecoveryApply, "worker_process_recovery_apply"},
		{ErrorKindProcessDrainRequired, "process_drain_required"},
		{ErrorKindProcessRecoveryOriginMismatch, "process_recovery_origin_mismatch"},
		{ErrorKindProcessRecoveryOriginCaptureFailed, "process_recovery_origin_capture_failed"},
		{ErrorKindProcessRecoveryOriginUnverifiable, "process_recovery_origin_unverifiable"},
		{ErrorKindProcessRecordFailed, "process_record_failed"},
		{ErrorKindProcessRecoveryApplyFailed, "process_recovery_apply_failed"},
		{ErrorKindProcessRecoveryReceiptNotFound, "process_recovery_receipt_not_found"},
		{MethodWorkerReleaseHold, "worker_release_hold"},
		{ErrorKindProcessHoldConflict, "process_hold_conflict"},
		{ErrorKindProcessHoldOperatorRequired, "process_hold_operator_required"},
		{MethodWorkspaceRecoveryDiscardHeld, "workspace_recovery_discard_held"},
		{ErrorKindTmpdirRecoveryConflict, "tmpdir_recovery_conflict"},
		{ErrorKindTmpdirRecoveryProcessHeld, "tmpdir_recovery_process_held"},
		{ErrorKindTmpdirRecoveryOperatorRequired, "tmpdir_recovery_operator_required"},
		{TmpdirRecoveryHoldReason, "tmpdir_uncovered_changes"},
		{ErrorKindProcessWorkspaceReuseUnproven, "process_workspace_reuse_unproven"},
		{ProcessDrainWorkspaceLabel, "process_drain_workspace"},
		{ProcessDrainWorkspacePersistentRoot, "persistent_root"},
		{ProcessDrainWorkspaceLeaseIsolated, "lease_isolated"},
		{ExternalEffectWorkspaceKindLabel, "external_effect_workspace_kind"},
		{ExternalEffectWorkspaceManaged, "managed_worktree"},
		{ExternalEffectWorkspaceTmpdir, "tmpdir"},
		{ExternalEffectWorkspaceProject, "project_root"},
		{PlacementLabelProjectRoot, "project_root"},
		{PlacementLabelDispatchMode, "dispatch_mode"},
		{MethodSchedulerLifecycleContract, "scheduler_lifecycle_contract"},
		{MethodSchedulerLifecycleApply, "scheduler_lifecycle_apply"},
		{MethodSchedulerLeaseLost, "scheduler_lease_lost"},
		{MethodSchedulerLease, "scheduler_lease"},
		{MethodSchedulerAck, "scheduler_ack"},
		{MethodSchedulerFail, "scheduler_fail"},
		{MethodSchedulerNack, "scheduler_nack"},
		{MethodSchedulerExtend, "scheduler_extend"},
		{MethodSchedulerScopeRecompute, "scheduler_scope_recompute"},
		{MethodSchedulerScopeCurrent, "scheduler_scope_current"},
		{MethodSchedulerScopeOnItemComplete, "scheduler_scope_on_item_complete"},
		{MethodSchedulerGateEvaluation, "scheduler_gate_evaluation"},
		{SchedulerLifecycleContract, "scheduler-acquisition-effects-v1"},
		{MethodArtifactHookContract, "artifact_hook_contract"},
		{ArtifactFindingsExtension, "artifact-findings-v1"},
		{ArtifactStageActorsExtension, "stage-actors-v1"},
		{ArtifactInputsExtension, "artifact-inputs-v1"},
		{ArtifactRevisionRoutingExtension, "revision-routing-v1"},
		{StageRecoveryCapability, "daemon:adhoc-stage-recovery-v1"},
		{ArtifactHookCapability, "execution:artifact-hooks-v1"},
		{DispatchLifecycleContract, "dispatch-lifecycle-receipts-v1"},
		{MethodDispatchLifecycleContract, "dispatch_lifecycle_contract"},
		{MethodDispatchLifecycleOpen, "dispatch_lifecycle_open"},
		{MethodDispatchLifecycleRead, "dispatch_lifecycle_read"},
		{MethodDispatchLifecycleApply, "dispatch_lifecycle_apply"},
		{MethodWorkSessionReserve, "work_session_reserve"},
		{MethodWorkSessionRelease, "work_session_release"},
		{ErrorKindLifecycleRequired, "provider_lifecycle_receipts_required"},
		{ErrorKindLifecycleFenced, "dispatch_lifecycle_fenced"},
		{ErrorKindLifecycleConflict, "dispatch_lifecycle_conflict"},
		{ErrorKindLifecycleNamespace, "dispatch_lifecycle_namespace_changed"},
		{ErrorKindSessionOwnership, "session_ownership_mismatch"},
		{ErrorKindSessionReserved, "session_reserved"},
		{ErrorKindAdmissionPolicyRefused, "dispatch_admission_policy_refused"},
		{CodeCompletionEvidenceUnsupported, "COMPLETION_EVIDENCE_UNSUPPORTED"},
		{ErrorKindCompletionEvidenceUnsupported, "completion_evidence_unsupported"},
		{ErrorKindDispatchModeUnsupported, "dispatch_mode_unsupported"},
		{DispatchModeRule, "dispatch_mode"},
		{DispatchModePoll, "poll"},
		{DispatchModePush, "push"},
		{AdmissionReasonTaskMissing, "task_missing"},
		{AdmissionReasonTaskStateUnavailable, "task_state_unavailable"},
		{AdmissionReasonTaskHoldConflict, "task_hold_conflict"},
		{MethodResolvePoolOptions, "resolve_pool_options"},
		{CapabilityResolvePoolOptions, "daemon:resolve-pool-options-v1"},
		{ErrorKindProviderOptionsInvalid, "provider_options_invalid"},
		{PoolOptionsMissing, "missing"},
		{PoolOptionsInvalid, "invalid"},
		{PoolOptionsIncompatible, "incompatible"},
		{PoolOptionsConfigUnavailable, "config_unavailable"},
		{PoolOptionsShape, "shape"},
		{PoolOptionsSize, "size"},
		{MethodPoolAdmissionCheck, "pool_admission_check"},
		{CapabilityPoolAdmissionCheck, "daemon:pool-admission-check"},
		{MethodTaskReleaseClaim, "task_release_claim"},
		{MethodTaskComplete, "task_complete"},
		{MethodTaskFail, "task_fail"},
		{MethodTaskPause, "task_pause"},
		{MethodTaskLogProgress, "task_log_progress"},
		{MethodTaskCreateEscalation, "task_create_escalation"},
		{MethodTaskListTimedOut, "task_list_timed_out"},
		{MethodWorkSessionBegin, "work_session_begin"},
		{MethodWorkSessionEnd, "work_session_end"},
		{MethodTaskAdhocContract, "task_adhoc_contract"},
		{MethodTaskAdhocReserve, "task_adhoc_reserve"},
		{MethodTaskAdhocApply, "task_adhoc_apply"},
		{MethodTaskAdhocInspect, "task_adhoc_inspect"},
		{MethodTaskAdhocRelease, "task_adhoc_release"},
		{MethodTaskAdhocScope, "task_adhoc_scope"},
		{MethodTaskAdhocCancel, "task_adhoc_cancel"},
		{MethodTaskAdhocFixPosition, "task_adhoc_fix_position"},
		{CapabilityAdhocFix, "daemon:adhoc-fix-v1"},
		{MethodTaskRangePosition, "task_range_position"},
		{MethodWorkflowStartState, "workflow_start_state"},
		{AdhocEntryCapability, "daemon:adhoc-entry-v1"},
		{CapabilityAdhocClaim, "daemon:adhoc-claim-v1"},
		{WorkflowStartSourceProviderResume, "provider_resume"},
		{DeclineReasonEntryNotAdmitted, "entry_not_admitted"},
		{WorkflowStartSourceRecordedState, "recorded_state"},
		{WorkflowStartSourceStatusMatch, "status_match"},
		{WorkflowStartSourceInitial, "initial"},
		{CodeWorkflowStartDeclined, "WORKFLOW_START_DECLINED"},
		{CodeWorkflowStartNotImplemented, "WORKFLOW_START_NOT_IMPLEMENTED"},
		{ErrorKindWorkflowStartDeclined, "workflow_start_declined"},
		{CodeWorkflowStartUnavailable, "WORKFLOW_START_UNAVAILABLE"},
		{CodeWorkflowStartTaskNotFound, "NOT_FOUND"},
		{ErrorKindWorkflowStartUnavailable, "workflow_start_unavailable"},
		{ErrorKindWorkflowStartTaskNotFound, "workflow_start_task_not_found"},
		{ErrorKindWorkflowStartNotImplemented, "workflow_start_not_implemented"},
		{ErrorKindMethodNotFound, "method_not_found"},
		{ErrorKindDetailKey, "error_kind"},
		{DeclineReasonStatusUnowned, "status_unowned"},
		{DeclineReasonNoReachableEntry, "no_reachable_entry"},
		{DeclineReasonWorkflowUnresolved, "workflow_unresolved"},
		{DeclineReasonDetailKey, "reason"},
		{MethodWorkerWorkflowState, "worker_workflow_state"},
		{MethodLifecycleWorkflowState, "lifecycle_workflow_state"},
		{CodeInvalidParams, "INVALID_PARAMS"},
	} {
		if p[0] != p[1] {
			t.Fatalf("wire literal: got %q want %q", p[0], p[1])
		}
	}
	if DispatchLifecycleVersion != 1 || TaskAdhocContractVersion != 2 || TaskAdhocOperationVersion != 2 || TaskRangePositionVersion != 1 {
		t.Fatal("wire version changed")
	}
}
func TestPublicWireKeys(t *testing.T) {
	if ResolvePoolOptionsVersion != 1 {
		t.Fatal("pool options version changed")
	}
	assertKeys(t, ResolvePoolOptionsParams{}, []string{"version", "mode", "provider_options"})
	assertKeys(t, ResolvePoolOptionsResult{}, []string{"version", "provider_options"})
	assertKeys(t, ResolvePoolOptionsRefusal{}, []string{"error_kind", "reason"})
	now := time.Now().UTC()
	count := uint64(0)
	identity := ProcessHostIdentity{ScopeID: "scope", BootID: "boot", DerivationVersion: ProcessHostDerivationDarwinBootSessionUUID}
	launch := ProcessLaunchRecord{Nonce: "launch", Phase: "finished", Evidence: &execproc.ProcessEvidence{}, Uncertainty: "none", OutageCount: &count}
	record := ProcessRecoveryRecord{Version: 1, Host: identity, Launches: []ProcessLaunchRecord{launch}, Digest: "digest"}
	assertKeys(t, identity, []string{"scope_id", "boot_id", "derivation_version"})
	assertKeys(t, launch, []string{"nonce", "phase", "evidence", "uncertainty", "outage_count"})
	assertKeys(t, WorkerProcessRecordParams{}, []string{"version", "binding", "host", "record"})
	assertKeys(t, WorkerProcessRecordResult{}, []string{"nonce", "phase", "payload_digest", "replayed"})
	assertKeys(t, record, []string{"version", "host", "launches", "digest"})
	assertKeys(t, WorkerProcessRecoveryApplyParams{RecoveryDigest: "digest", CensusID: "census", Observation: &record, Drain: &ProcessDrain{}}, []string{"version", "action", "hold_id", "expected_hold_revision", "operation_id", "recovery_digest", "host", "census_id", "observation", "drain"})
	assertKeys(t, WorkerProcessRecoveryApplyResult{ProofDigest: "digest", Observation: &record, Drain: &ProcessDrain{}}, []string{"action", "operation_id", "census_id", "hold_id", "expected_hold_revision", "resulting_hold_revision", "recovery_digest", "state", "proof_digest", "observation", "drain", "recorded_at", "queue_effect", "replayed"})
	assertKeys(t, ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}, Reason: "unavailable"}, []string{"state", "evidence", "reason"})
	index := uint64(0)
	assertKeys(t, WorkerProcessDrainStatus{Recovery: &ProcessRecoveryRecord{}, PendingCensusID: "census", Provider: "provider", TaskID: "task", RunID: "run", ExecutionID: "execution", ExecutionCorrelation: "available", LeaseID: "fingerprint", State: "held_unknown", ObservedAt: now, HeldAt: &now, Drain: &ProcessDrain{}, HoldID: "hold", HoldRevision: 1, EntryError: "invalid_process_drain_entry", EntryIndex: &index}, []string{"provider", "task_id", "run_id", "execution_id", "execution_correlation", "lease_id", "state", "observed_at", "held_at", "drain", "hold_id", "hold_revision", "entry_error", "entry_index", "recovery", "pending_census_id"})
	release := releaseFixture(t)
	release.Audit.RunID = "run"
	release.Audit.ExecutionID = "execution"
	assertKeys(t, WorkerReleaseHoldParams{}, []string{"hold_id", "expected_hold_revision", "operation_id", "reason"})
	assertKeys(t, release, []string{"audit", "replayed"})
	assertKeys(t, release.Audit, []string{"audit_id", "operation_id", "provider", "worker_id", "hold_id", "expected_hold_revision", "resulting_hold_revision", "actor", "actor_source", "reason", "recorded_at", "task_id", "run_id", "execution_id", "lease_id", "disposition", "queue_effect", "snapshot", "snapshot_digest"})
	assertKeys(t, release.Audit.Snapshot, []string{"captured_at", "retained_observed_at", "process_drain", "fresh_census_state", "unavailable_reason"})
	status, recorded := "status", "recorded"
	for _, from := range []string{"", "before"} {
		assertKeys(t, TaskIDParams{}, []string{"task_id"})
		assertKeys(t, TaskCompleteParams{}, []string{"task_id", "summary"})
		assertKeys(t, TaskFailParams{}, []string{"task_id", "reason"})
		assertKeys(t, TaskLogProgressParams{}, []string{"task_id", "percentage", "notes"})
		assertKeys(t, TaskCreateEscalationParams{}, []string{
			"task_id", "question", "options", "executor_name", "metadata",
			"context_summary", "worktree_path",
		})
		assertKeys(t, TaskListTimedOutParams{}, []string{"claimed_before"})
		assertKeys(t, TaskListTimedOutResult{}, []string{"task_ids"})
		assertKeys(t, WorkSessionBeginParams{
			TaskID:          "task",
			ExecutorName:    "exec",
			RepoRoot:        "/repo",
			AgentID:         "agent",
			ExecutionSource: "source",
			ReleaseID:       "scope",
			Metadata:        map[string]string{"k": "v"},
		}, []string{
			"task_id", "executor_name", "repo_root", "agent_id",
			"execution_source", "release_id", "metadata",
		})
		assertKeys(t, WorkSessionBeginResult{Resumed: new(false)}, []string{"session_id", "resumed"})
		assertKeys(t, WorkSessionEndParams{}, []string{"session_id", "status"})
		assertKeys(t, WorkflowStartStateParams{StageRecoveryVersion: 1,
			TaskID:            "task",
			Status:            &status,
			RecordedState:     &recorded,
			AdhocEntryVersion: 1,
		}, []string{"task_id", "status", "recorded_state", "adhoc_entry_version", "stage_recovery_version"})
		assertKeys(t, WorkflowStartStateResult{StageRecoveryVersion: 1, Recovery: &StageRecovery{},
			StartState:        "working",
			Source:            WorkflowStartSourceStatusMatch,
			ProcessName:       "widget-delivery",
			AdhocEntryVersion: 1,
		}, []string{"start_state", "source", "process_name", "adhoc_entry_version", "stage_recovery_version", "stage_recovery"})
		assertKeys(t, LifecycleWorkflowStateParams{ID: "item", From: from, State: "working"}, []string{"id", "from", "state"})
		assertKeys(t, WorkflowStateResult{State: "working"}, []string{"state"})
		assertKeys(t, WorkerWorkflowStateParams{From: from, LeaseToken: "token", State: "working"}, []string{"from", "lease_token", "state"})
	}
	assertKeys(t, WorkSessionReserveParams{}, []string{"version", "preparation_id", "expected_provider_namespace", "begin"})
	assertKeys(t, DispatchLifecycleReadResult{}, []string{"version", "binding", "handle", "provider_namespace", "phase", "receipts"})
	assertKeys(t, ArtifactHookContract{Extensions: []string{ArtifactFindingsExtension}, Version: 1, Supported: true, Handlers: []string{"opaque"}}, []string{"extensions", "version", "supported", "handlers"})
}

func TestDecodeWorkSessionBeginResult(t *testing.T) {
	for _, tt := range []struct {
		name, raw string
		resumed   *bool
		refused   bool
	}{
		{name: "fresh", raw: `{"session_id":"session","resumed":false}`, resumed: new(false)},
		{name: "resumed", raw: `{"session_id":"session","resumed":true}`, resumed: new(true)},
		{name: "omitted", raw: `{"session_id":"session"}`},
		{name: "null", raw: `{"session_id":"session","resumed":null}`, refused: true},
		{name: "non_boolean", raw: `{"session_id":"session","resumed":"false"}`, refused: true},
		{name: "duplicate", raw: `{"session_id":"session","resumed":true,"resumed":false}`, refused: true},
		{name: "case_folded", raw: `{"session_id":"session","Resumed":false}`, refused: true},
		{name: "missing_id", raw: `{"resumed":false}`, refused: true},
		{name: "empty_id", raw: `{"session_id":"","resumed":false}`, refused: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result, err := DecodeWorkSessionBeginResult(json.RawMessage(tt.raw))
			if tt.refused {
				if err == nil {
					t.Fatalf("decoder accepted %s", tt.raw)
				}
				return
			}
			if err != nil {
				t.Fatalf("decode %s: %v", tt.raw, err)
			}
			if result.SessionID != "session" || !reflect.DeepEqual(result.Resumed, tt.resumed) {
				t.Fatalf("decoder failed to preserve begin provenance in %s", tt.raw)
			}
			wire, err := json.Marshal(result)
			if err != nil || string(wire) != tt.raw {
				t.Fatalf("re-encoded response = %s, want %s, error = %v", wire, tt.raw, err)
			}
		})
	}
}

func TestPoolAdmissionCheckWire(t *testing.T) {
	const request = `{"version":1,"placement":"pool","task_id":"task","admission_key":"key","expected_provider_namespace":"namespace"}`
	params, err := DecodePoolAdmissionCheckParams(json.RawMessage(request))
	if err != nil {
		t.Fatal(err)
	}
	assertKeys(t, params, []string{"version", "placement", "task_id", "admission_key", "expected_provider_namespace"})
	for _, raw := range []string{
		`{"task_id":"task","force":true}`,
		strings.TrimSuffix(request, "}") + `,"force":true}`,
	} {
		if _, err := DecodePoolAdmissionCheckParams(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted an invalid pool admission request: %s", raw)
		}
	}
	for _, tc := range []struct {
		name, suffix string
		valid        bool
	}{
		{"admitted", `,"may_begin":true`, true},
		{"refused", `,"may_begin":false,"reason":"task_hold_conflict"`, true},
		{"missing decision", `,"reason":"task_hold_conflict"`, false},
		{"unknown reason", `,"may_begin":false,"reason":"unknown"`, false},
		{"contradictory", `,"may_begin":true,"reason":"task_hold_conflict"`, false},
		{"duplicate", `,"may_begin":false,"may_begin":true`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := json.RawMessage(strings.TrimSuffix(request, "}") + tc.suffix + "}")
			if _, err := DecodePoolAdmissionCheckResult(reply, params); (err == nil) != tc.valid {
				t.Fatalf("decode reply: %v (want valid=%v)", err, tc.valid)
			}
		})
	}
}

// assertKeys checks emitted values and declarations, including omitted fields.
func assertKeys(t *testing.T, value any, expected []string) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]json.RawMessage
	if err = json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	emitted := make([]string, 0, len(object))
	for key := range object {
		emitted = append(emitted, key)
	}
	sort.Strings(expected)
	for label, keys := range map[string][]string{"emitted": emitted, "declared": declaredWireKeys(reflect.TypeOf(value))} {
		sort.Strings(keys)
		if !reflect.DeepEqual(keys, expected) {
			t.Errorf("%T %s keys: got %v want %v", value, label, keys, expected)
		}
	}
}
func declaredWireKeys(typ reflect.Type) []string {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	var keys []string
	for _, field := range reflect.VisibleFields(typ) {
		if !field.IsExported() {
			continue
		}
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "-" || field.Anonymous && name == "" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		keys = append(keys, name)
	}
	return keys
}

// The v2 break is deliberate: these keys carry admission, never a raw token or
// a provider-selected host database locator.
func TestAdhocReferenceWirePins(t *testing.T) {
	if !reflect.DeepEqual(AdhocEffectMethods(), []string{"task_adhoc_contract", "task_adhoc_attach", "task_adhoc_scope", "task_adhoc_reserve", "task_adhoc_apply", "task_adhoc_inspect", "task_adhoc_release", "task_adhoc_cancel"}) {
		t.Fatal("mandatory ad hoc v2 method roster changed")
	}
	assertKeys(t, AdhocEffectParams{}, []string{"operation", "reference"})
	assertKeys(t, AdhocEffectReference{}, []string{"claims", "signature"})
	assertKeys(t, AdhocEffectOperation{AdhocEffectBinding: AdhocEffectBinding{Stage: &AdhocStageWitness{}}}, []string{"version", "scope", "run", "execution_id", "lease_fingerprint", "lease_generation", "binding_id", "reservation_id", "actor_id", "operation_id", "kind", "binding_phase", "binding_revision", "mode", "drain_id", "stage", "command"})
	assertKeys(t, AdhocEffectClaims{AdhocEffectBinding: AdhocEffectBinding{Stage: &AdhocStageWitness{}}}, []string{"version", "issuer_id", "issuer_epoch", "key_id", "reference_id", "audience", "provider_namespace", "store_id", "provider_partition", "task_ref", "task_lifetime", "task_generation", "source_root", "run", "execution_id", "lease_fingerprint", "lease_generation", "binding_id", "reservation_id", "actor_id", "operation_id", "kind", "binding_phase", "binding_revision", "mode", "drain_id", "stage", "request_digest", "issued_at", "not_before", "admit_until"})
	assertKeys(t, AdhocRunBinding{}, []string{"run_id", "attempt", "dispatched_at", "placement", "predecessor_run_id"})
	assertKeys(t, AdhocEffectResult{}, []string{"version", "historical", "receipt"})
	assertKeys(t, AdhocCancelClaims{}, []string{"version", "action", "issuer_id", "issuer_epoch", "key_id", "audience", "provider_namespace", "store_id", "provider_partition", "reference_id", "reference_claims_digest", "operation_id", "request_digest", "cancellation_id", "issued_at", "not_before", "admit_until"})
	assertKeys(t, AdhocCancelParams{}, []string{"claims", "signature", "reference"})
	assertKeys(t, AdhocCancelResult{}, []string{"version", "historical", "receipt"})
	assertKeys(t, AdhocContractResult{}, []string{"version", "provider_incarnation", "supported", "reference_version", "operation_version", "audience", "provider_namespace", "store_id", "provider_partition", "source_root", "admission", "retention", "methods"})
	assertKeys(t, AdhocLaunchBootstrap{}, []string{"version", "host_incarnation", "audience", "key_id", "public_key"})
	assertKeys(t, AdhocIssuerAttachment{}, []string{"claims", "signature"})
	assertKeys(t, AdhocIssuerAttachmentClaims{}, []string{"version", "host_incarnation", "launch_key_id", "provider_incarnation", "sequence", "audience", "provider_namespace", "store_id", "provider_partition", "source_root", "issuer_context"})
	assertKeys(t, AdhocIssuerAttachmentResult{}, []string{"version", "host_incarnation", "provider_incarnation", "sequence", "attachment_digest"})
	if MethodTaskAdhocAttach != "task_adhoc_attach" || AdhocIssuerAttachmentDomain != "weft/adhoc-issuer-attachment/v1" {
		t.Fatal("issuer attachment domain changed")
	}
	if AdhocReferenceVersion != 1 || AdhocEffectVersion != 2 || AdhocReferenceDomain != "weft/adhoc-effect-reference/v1" {
		t.Fatal("admission reference wire domain changed")
	}
}

// The separately negotiated decision extension adds no keys or methods to the
// existing lifecycle/settlement versions. Activation requires the complete owner.
func TestOutsideDecisionPublicWireKeys(t *testing.T) {
	assertKeys(t, OutsideDecisionContractParams{}, []string{"version"})
	assertKeys(t, OutsideDecisionContractResult{}, []string{"version", "contract", "provider_namespace", "lifecycle_contract", "settlement_contract", "coherence", "reservation", "publication", "outcome_authorization", "methods"})
	assertKeys(t, OutsideDecisionContextParams{}, []string{"version", "expected_provider_namespace", "repo_root", "entity_ref", "decision_id"})
	assertKeys(t, OutsideDecisionContextResult{}, []string{"version", "provider_namespace", "repo_root", "entity_ref", "entity_found", "entity", "context_revision", "redispatch_eligible", "refusal_reason", "decisions"})
	assertKeys(t, OutsideDecisionEntity{}, []string{"id", "status", "revision", "attributes"})
	assertKeys(t, OutsideDecisionView{}, []string{"id", "entity_ref", "revision", "origin", "outcome_id", "question", "options", "metadata", "created_at", "resolved_at", "answer", "resolved_by", "executor_name", "context_summary", "worktree_path", "consumption_state"})
	assertKeys(t, OutsideDecisionInventoryParams{}, []string{"version", "expected_provider_namespace", "repo_root", "entity_ref", "filter", "cursor", "limit"})
	assertKeys(t, OutsideDecisionInventoryResult{}, []string{"version", "provider_namespace", "repo_root", "entity_ref", "items", "next_cursor", "pending_count", "snapshot_revision"})
	assertKeys(t, OutsideDecisionWorkerSource{}, []string{"kind", "admission", "entity_ref", "attempt", "execution_id", "lease_generation", "lease_reference_digest"})
	assertKeys(t, OutsideDecisionAdhocSource{}, []string{"kind", "provider_namespace", "entity_ref", "run_id", "attempt", "execution_id", "lease_generation", "lease_reference_digest"})
	assertKeys(t, OutsideDecisionWorkerAuthority{}, []string{"source", "run", "execution_id", "lease", "lease_token"})
	assertKeys(t, OutsideDecisionAdhocAuthority{}, []string{"source", "effect"})
	assertKeys(t, OutsideDecisionAuthority{Worker: &OutsideDecisionWorkerAuthority{}, Adhoc: &OutsideDecisionAdhocAuthority{}}, []string{"kind", "worker", "adhoc"})
	assertKeys(t, OutsideDecisionHistoryReader{}, []string{"source", "receipt_id"})
	assertKeys(t, OutsideDecisionPublishParams{}, []string{"version", "expected_provider_namespace", "authority", "outcome_id", "selected_event_id", "request_digest", "payload"})
	assertKeys(t, OutsideDecisionPublishResult{}, []string{"version", "provider_namespace", "receipt"})
	assertKeys(t, OutsideDecisionPublicationReadParams{}, []string{"version", "expected_provider_namespace", "reader", "outcome_id", "request_digest"})
	assertKeys(t, OutsideDecisionPublicationReadResult{}, []string{"version", "provider_namespace", "found", "receipts"})
	assertKeys(t, OutsideDecisionSelectionAuthorizeParams{}, []string{"version", "expected_provider_namespace", "authority", "outcome_id", "publication_digest", "event", "event_digest"})
	assertKeys(t, OutsideDecisionSelectionAuthorizeResult{}, []string{"version", "provider_namespace", "receipt"})
	assertKeys(t, OutsideDecisionSelectionReadParams{}, []string{"version", "expected_provider_namespace", "reader", "outcome_id", "event_id", "event_digest"})
	assertKeys(t, OutsideDecisionSelectionReadResult{}, []string{"version", "provider_namespace", "found", "receipts"})
}

func TestProcessDrainWireFieldTypes(t *testing.T) {
	for _, pin := range []struct {
		v      any
		fields map[string]string
	}{
		{ProcessDrain{}, map[string]string{"State": "string/state", "Evidence": "[]execproc.ProcessEvidence/evidence", "Reason": "string/reason,omitempty"}},
		{WorkerProcessDrainStatus{}, map[string]string{"Recovery": "*daemonproto.ProcessRecoveryRecord/recovery,omitempty", "PendingCensusID": "string/pending_census_id,omitempty", "Provider": "string/provider", "TaskID": "string/task_id", "RunID": "string/run_id,omitempty", "ExecutionID": "string/execution_id,omitempty", "ExecutionCorrelation": "string/execution_correlation,omitempty", "HoldID": "string/hold_id,omitempty", "HoldRevision": "uint64/hold_revision,omitempty", "EntryError": "string/entry_error,omitempty", "EntryIndex": "*uint64/entry_index,omitempty", "LeaseID": "string/lease_id", "State": "string/state", "ObservedAt": "time.Time/observed_at", "HeldAt": "*time.Time/held_at,omitempty", "Drain": "*daemonproto.ProcessDrain/drain,omitempty"}},
	} {
		typ := reflect.TypeOf(pin.v)
		if typ.NumField() != len(pin.fields) {
			t.Errorf("%s field set drift", typ)
		}
		for name, want := range pin.fields {
			field, ok := typ.FieldByName(name)
			if !ok || field.Type.String()+"/"+field.Tag.Get("json") != want {
				t.Errorf("%s.%s wire type/tag drift", typ, name)
			}
		}
	}
}

func TestWorkerHoldReleaseWireFieldTypes(t *testing.T) {
	for _, pin := range []struct {
		v      any
		fields map[string]string
	}{
		{WorkerReleaseHoldParams{}, map[string]string{"HoldID": "string/hold_id", "ExpectedHoldRevision": "uint64/expected_hold_revision", "OperationID": "string/operation_id", "Reason": "string/reason"}},
		{WorkerReleaseHoldResult{}, map[string]string{"Audit": "daemonproto.WorkerHoldReleaseAudit/audit", "Replayed": "bool/replayed"}},
		{WorkerHoldReleaseSnapshot{}, map[string]string{"CapturedAt": "time.Time/captured_at", "RetainedObservedAt": "*time.Time/retained_observed_at,omitempty", "ProcessDrain": "daemonproto.ProcessDrain/process_drain", "FreshCensusState": "string/fresh_census_state", "UnavailableReason": "string/unavailable_reason"}},
		{WorkerHoldReleaseAudit{}, map[string]string{
			"AuditID": "string/audit_id", "OperationID": "string/operation_id", "Provider": "string/provider", "WorkerID": "string/worker_id", "HoldID": "string/hold_id",
			"ExpectedHoldRevision": "uint64/expected_hold_revision", "ResultingHoldRevision": "uint64/resulting_hold_revision",
			"Actor": "string/actor", "ActorSource": "string/actor_source", "Reason": "string/reason", "RecordedAt": "time.Time/recorded_at",
			"TaskID": "string/task_id", "RunID": "string/run_id,omitempty", "ExecutionID": "string/execution_id,omitempty", "LeaseID": "string/lease_id",
			"Disposition": "string/disposition", "QueueEffect": "string/queue_effect", "Snapshot": "daemonproto.WorkerHoldReleaseSnapshot/snapshot", "SnapshotDigest": "string/snapshot_digest",
		}},
	} {
		typ := reflect.TypeOf(pin.v)
		if typ.NumField() != len(pin.fields) {
			t.Errorf("%s field set drift", typ)
		}
		for name, want := range pin.fields {
			field, ok := typ.FieldByName(name)
			if !ok || field.Type.String()+"/"+field.Tag.Get("json") != want {
				t.Errorf("%s.%s wire type/tag drift", typ, name)
			}
		}
	}
}

func TestWorkerWorkspaceRefusalRemedyIsPinned(t *testing.T) {
	const want = "select an existing isolated workspace policy and restart the worker; persistent reuse requires authorized complete census proof"
	if ProcessWorkspaceReuseRemedy != want {
		t.Fatal("workspace refusal lost its documented explicit policy/restart remedy")
	}
}

func TestProcessRecoveryWireTypes(t *testing.T) {
	if ProcessDrainRecoveryVersion != 1 {
		t.Fatal("process recovery version changed")
	}
	for _, tc := range []struct {
		value  any
		fields []string
	}{
		{ProcessHostIdentity{}, []string{"ScopeID:string:scope_id", "BootID:string:boot_id", "DerivationVersion:int:derivation_version,omitempty"}},
		{ProcessLaunchRecord{}, []string{"Nonce:string:nonce", "Phase:string:phase", "Evidence:*execproc.ProcessEvidence:evidence,omitempty", "Uncertainty:string:uncertainty,omitempty", "OutageCount:*uint64:outage_count,omitempty"}},
		{WorkerProcessRecordParams{}, []string{"Version:int:version", "Binding:executor.LeaseBinding:binding", "Host:daemonproto.ProcessHostIdentity:host", "Record:daemonproto.ProcessLaunchRecord:record"}},
		{WorkerProcessRecordResult{}, []string{"Nonce:string:nonce", "Phase:string:phase", "PayloadDigest:string:payload_digest", "Replayed:bool:replayed"}},
		{ProcessRecoveryRecord{}, []string{"Version:int:version", "Host:daemonproto.ProcessHostIdentity:host", "Launches:[]daemonproto.ProcessLaunchRecord:launches", "Digest:string:digest"}},
		{WorkerProcessRecoveryApplyParams{}, []string{"Version:int:version", "Action:string:action", "HoldID:string:hold_id", "ExpectedHoldRevision:uint64:expected_hold_revision", "OperationID:string:operation_id", "RecoveryDigest:string:recovery_digest,omitempty", "Host:daemonproto.ProcessHostIdentity:host", "CensusID:string:census_id,omitempty", "Observation:*daemonproto.ProcessRecoveryRecord:observation,omitempty", "Drain:*daemonproto.ProcessDrain:drain,omitempty"}},
		{WorkerProcessRecoveryApplyResult{}, []string{"Action:string:action", "OperationID:string:operation_id", "CensusID:string:census_id", "HoldID:string:hold_id", "ExpectedHoldRevision:uint64:expected_hold_revision", "ResultingHoldRevision:uint64:resulting_hold_revision", "RecoveryDigest:string:recovery_digest", "State:string:state", "ProofDigest:string:proof_digest,omitempty", "Observation:*daemonproto.ProcessRecoveryRecord:observation,omitempty", "Drain:*daemonproto.ProcessDrain:drain,omitempty", "RecordedAt:time.Time:recorded_at", "QueueEffect:string:queue_effect", "Replayed:bool:replayed"}},
	} {
		typ := reflect.TypeOf(tc.value)
		if typ.NumField() != len(tc.fields) {
			t.Errorf("%s field count changed", typ.Name())
			continue
		}
		for i, want := range tc.fields {
			field := typ.Field(i)
			got := field.Name + ":" + field.Type.String() + ":" + field.Tag.Get("json")
			if got != want {
				t.Errorf("%s field: got %s want %s", typ.Name(), got, want)
			}
		}
	}
}
