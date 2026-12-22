package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

// FinalizeExternalEffect preserves the acquisition's sole terminal owner.
// Recovery never submits a speculative report; a confirmed violation selects
// one inspection escalation with an operator-visible retained location.
func FinalizeExternalEffect(ctx context.Context, f *RunFinalizer, lease TaskLease, ws *Workspace, cause error) (bool, error) {
	var recovery *ExternalEffectRecoveryError
	if errors.As(cause, &recovery) {
		return true, cause
	}
	var violation *ExternalEffectViolationError
	var unavailable *ExternalEffectCheckError
	var evidence ExternalEffectEvidence
	code := ""
	if errors.As(cause, &violation) {
		evidence = violation.Evidence
		code = "EXTERNAL_EFFECT_VIOLATION"
	} else if errors.As(cause, &unavailable) {
		evidence = unavailable.Evidence
		code = "EXTERNAL_EFFECT_CHECK_UNAVAILABLE"
	} else {
		return false, cause
	}
	if b := budgetFrom(ctx); b != nil {
		if unavailable != nil && RunDeadlineExceeded(ctx) && (errors.Is(cause, context.DeadlineExceeded) || errors.Is(cause, errRunDeadline)) {
			return true, errRunDeadline
		}
		ctx = b.authority
	}
	if err := f.Check(ctx, nil); err != nil {
		return true, err
	}
	changes, _ := json.Marshal(evidence.Changes)
	metadata := EngineModelMetadata(lease.RequiredEngine, lease.Contract.Model)
	metadata["scope"] = evidence.Scope
	metadata["attribution_version"] = strconv.Itoa(evidence.AttributionVersion)
	metadata["ignored_changes"] = strconv.Itoa(evidence.IgnoredChanges)
	metadata["unknown_changes"] = strconv.Itoa(evidence.UnknownChanges)
	metadata["external_effect_reason"] = evidence.Reason
	addEffectFailureMetadata(metadata, evidence)
	metadata["worktree_path"] = evidence.Worktree
	metadata["result_branch"] = evidence.Branch
	metadata["run_id"] = evidence.RunID
	metadata["workflow_state"] = evidence.Stage
	metadata["invocation"] = strconv.FormatUint(evidence.Invocation, 10)
	metadata["destination_count"] = strconv.Itoa(evidence.DestinationCount)
	metadata["ref_changes"] = string(changes)
	metadata["observation_incomplete"] = strconv.FormatBool(evidence.Incomplete)
	addEffectRefMetadata(metadata, evidence)
	event := EscalationEvent{TaskID: lease.TaskID, TaskSpec: lease.TaskSpec, Reason: code, Question: effectTerminalQuestion(code, evidence, cause), Metadata: metadata, Options: []string{"Inspect retained local work and external reference evidence"}}
	return true, f.Finalize(ctx, Finalization{Payload: TerminalPayload{Kind: TerminalReportEscalate, Event: event}, AcceptedResult: errors.Join(&HandledRunError{Reason: code}, cause)})
}

func addEffectRefMetadata(metadata map[string]string, evidence ExternalEffectEvidence) {
	if ref := evidence.TriggeringRef(); ref != "" {
		metadata["ref"] = ref
	}
	if len(evidence.UnattributedChanges) > 0 {
		changes, _ := json.Marshal(evidence.UnattributedChanges)
		metadata["unattributed_changes"] = string(changes)
		metadata["ignored_changes"] = strconv.Itoa(evidence.IgnoredChanges)
	}
	if len(evidence.UnknownRefChanges) > 0 {
		changes, _ := json.Marshal(evidence.UnknownRefChanges)
		metadata["unknown_ref_changes"] = string(changes)
		metadata["unknown_changes"] = strconv.Itoa(evidence.UnknownChanges)
	}
}

// externalEffectRecoveryCauses are the bounded operator-facing causes of an
// unsettled observation. Any other reason is reported without detail.
var externalEffectRecoveryCauses = map[string]string{
	"evidence_write_failed":   "the external-effect evidence could not be written",
	"evidence_unavailable":    "the external-effect evidence could not be read",
	"attribution_unavailable": "the attribution manifest could not be read",
	"postcheck_unreadable":    "the configured remote references could not be read after the run",
	"unsettled_invocation":    "the previous invocation remains pending",
	"legacy_unobserved":       "the workspace predates external-effect observation",
}

const externalEffectRecoveryReason = "EXTERNAL_EFFECT_RECOVERY_REQUIRED"

// reportableEffectRecovery returns the recovery cause the finalizer settles with
// an escalation. A refused or unconfirmed report keeps its own outcome.
func reportableEffectRecovery(cause error) *ExternalEffectRecoveryError {
	var recovery *ExternalEffectRecoveryError
	var refusal *TerminalReportError
	if !errors.As(cause, &recovery) || errors.As(cause, &refusal) {
		return nil
	}
	return recovery
}

// effectRecoveryReportable reports whether this acquisition can still submit its
// one terminal report: an existing selection keeps precedence, and a lost lease
// submits nothing.
func (f *RunFinalizer) effectRecoveryReportable(ctx context.Context, cause error) bool {
	f.mu.Lock()
	prepared := f.preparation != nil
	f.mu.Unlock()
	if prepared || f.owner.LossError() != nil || leaseLossCause(ctx, cause) != nil {
		return false
	}
	return true
}

// finalizeEffectRecovery ends an acquisition whose external-effect observation
// cannot be settled with one inspection escalation. The retained workspace,
// branch, observation record and checkpoint stay for operator recovery.
func (f *RunFinalizer) finalizeEffectRecovery(ctx context.Context, cause error, recovery *ExternalEffectRecoveryError) error {
	evidence := recovery.Evidence
	lease := f.config.Lease
	f.mu.Lock()
	workspace := f.workspace
	f.mu.Unlock()
	recordWorktreeRecoveryCause(ctx, workspace, ProvisionOptsFromLease(lease).Lease, evidence.Reason)
	question := "External-effect recovery required"
	if evidence.Reason == "attribution_unavailable" && evidence.ErrorClass == ExternalEffectErrorCommitTargetAbsent {
		question += ": a remote reference target commit is absent from the local object store"
	} else if detail, ok := externalEffectRecoveryCauses[evidence.Reason]; ok {
		question += ": " + detail
	}
	question, _ = boundedEffectDiagnostic(question+"."+evidence.ObservationFailureDiagnostic()+effectQuestionRefs(evidence), 512)
	metadata := EngineModelMetadata(lease.RequiredEngine, lease.Contract.Model)
	metadata["scope"] = evidence.Scope
	metadata["external_effect_reason"] = evidence.Reason
	addEffectFailureMetadata(metadata, evidence)
	metadata["worktree_path"] = evidence.Worktree
	metadata["result_branch"] = evidence.Branch
	metadata["run_id"] = evidence.RunID
	metadata["workflow_state"] = evidence.Stage
	metadata["invocation"] = strconv.FormatUint(evidence.Invocation, 10)
	addEffectRefMetadata(metadata, evidence)
	event := EscalationEvent{TaskID: lease.TaskID, TaskSpec: lease.TaskSpec, Reason: externalEffectRecoveryReason, Question: question, Metadata: metadata, Options: []string{"Inspect retained work and external-effect evidence"}}
	result := f.Finalize(ctx, Finalization{
		Payload:            TerminalPayload{Kind: TerminalReportEscalate, Event: event},
		AcceptedResult:     errors.Join(&HandledRunError{Reason: externalEffectRecoveryReason}, cause),
		InspectionRequired: true,
		RetainCheckpoint:   true,
	})
	var kept *ExternalEffectRecoveryError
	if !errors.As(result, &kept) {
		result = errors.Join(cause, result)
	}
	return result
}

func addEffectFailureMetadata(metadata map[string]string, evidence ExternalEffectEvidence) {
	if evidence.ErrorClass != "" {
		metadata["external_effect_error_class"] = string(evidence.ErrorClass)
	}
	if evidence.ObservationRead != "" {
		metadata["external_effect_phase"] = evidence.ObservationPhase
		metadata["external_effect_read"] = evidence.ObservationRead
	}
	if !evidence.ObservationDeadline.IsZero() {
		// timefmt-format-allow: escalation metadata value, parsed back to time.Time by readers; never a lexically ordered SQLite column
		metadata["external_effect_deadline"] = evidence.ObservationDeadline.UTC().Format(time.RFC3339Nano)
	}
}
