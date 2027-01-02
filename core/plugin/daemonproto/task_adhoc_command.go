package daemonproto

import (
	"encoding/json"
	"time"

	"wefthq.dev/weft/core/executor"
)

// TaskAdhocCommand carries opaque policy input, never lease permission. Event is
// additive: older message-only escalation commands retain their original shape.
type TaskAdhocCommand struct {
	RecoveryDigest            string                         `json:"recovery_digest,omitempty"`
	Crash                     *StageCrash                    `json:"stage_crash,omitempty"`
	RecoverFailure            string                         `json:"recover_failure,omitempty"`
	Reconcile                 *ReconcileCondition            `json:"reconcile,omitempty"`
	Fix                       *FixPrecondition               `json:"fix_precondition,omitempty"`
	ArtifactEscalationVersion int                            `json:"artifact_escalation_version,omitempty"`
	ClaimPolicy               *AdhocClaimPolicy              `json:"claim_policy,omitempty"`
	ArtifactFeedbackVersion   int                            `json:"artifact_feedback_version,omitempty"`
	RangePrecondition         *TaskRangePrecondition         `json:"range_precondition,omitempty"`
	Artifact                  *executor.ArtifactRequest      `json:"artifact,omitempty"`
	Result                    *executor.RunResult            `json:"result,omitempty"`
	ExpectedUpdatedAt         *time.Time                     `json:"expected_updated_at,omitempty"`
	Percentage                int                            `json:"percentage,omitempty"`
	Message                   string                         `json:"message,omitempty"`
	From                      string                         `json:"from,omitempty"`
	State                     string                         `json:"state,omitempty"`
	Gate                      *executor.GateEvaluationRecord `json:"gate,omitempty"`
	Event                     *executor.EscalationEvent      `json:"event,omitempty"`
}

func DecodeTaskAdhocCommand(raw json.RawMessage) (TaskAdhocCommand, error) {
	command, err := DecodeLifecycle[TaskAdhocCommand](raw, func(value any) (bool, bool) { _, ok := value.(TaskAdhocCommand); return ok, ok })
	if c := command.Reconcile; err == nil && c != nil {
		if !c.Integration.valid() || !c.Origin.valid() || c.Edge.From == "" || c.Edge.To == "" || c.Edge.From == c.Edge.To ||
			c.Actor == "" || !validReconcileRef(c.Identity.Entity) || !ValidLifecycleDigest(c.Identity.Revision) ||
			!ValidLifecycleDigest(c.Identity.DefinitionSHA256) || !ValidLifecycleDigest(c.Scope) ||
			!ValidLifecycleDigest(c.Evidence) || !ValidLifecycleDigest(c.Workflow) ||
			command.Artifact != nil || command.Event != nil || command.Result != nil || command.Gate != nil ||
			command.Message != "" || command.State != "" || command.From != "" || command.Percentage != 0 ||
			command.Fix != nil || command.RangePrecondition != nil || command.ClaimPolicy != nil && command.ClaimPolicy.Handoff != nil {
			return command, LifecycleInvalid("invalid_reconcile")
		}
	}
	if f := command.Fix; err == nil && f != nil {
		if !f.Position.valid() || !adhocID(f.Operation) || !ValidLifecycleDigest(f.Feedback) ||
			command.ExpectedUpdatedAt == nil || !command.ExpectedUpdatedAt.Equal(f.Position.Updated) || command.ClaimPolicy == nil ||
			command.RangePrecondition != nil || command.Artifact != nil || command.Event != nil || command.Result != nil || command.Gate != nil ||
			command.Message != "" || command.From != "" || command.State != "" || command.Percentage != 0 {
			return command, LifecycleInvalid("invalid_fix")
		}
	}
	if err == nil && command.ArtifactEscalationVersion != 0 &&
		(command.ArtifactEscalationVersion != ArtifactEscalationVersion || command.Artifact == nil || command.Artifact.Phase != "publish" || command.Event != nil) {
		return command, executor.ArtifactFailure("ARTIFACT_HOOK_VERSION_UNSUPPORTED", nil)
	}
	if err == nil && (command.ArtifactFeedbackVersion < 0 || command.ArtifactFeedbackVersion > ArtifactFeedbackIdentityVersion || (command.ArtifactFeedbackVersion != 0 && command.Artifact == nil)) {
		return command, executor.ArtifactFailure("ARTIFACT_HOOK_VERSION_UNSUPPORTED", nil)
	}
	if err == nil && command.RangePrecondition != nil {
		if command.RangePrecondition.Entry == "" || command.ExpectedUpdatedAt == nil {
			return command, Error(CodeInvalidParams, "range reserve requires entry and expected_updated_at")
		}
		err = command.RangePrecondition.Position.Validate()
		if err == nil && !command.ExpectedUpdatedAt.Equal(command.RangePrecondition.Position.UpdatedAt) {
			err = Error(CodeInvalidParams, "range reserve version differs from position")
		}
	}
	if err == nil && command.Artifact != nil {
		raw, marshalErr := json.Marshal(command.Artifact)
		if marshalErr != nil {
			return command, marshalErr
		}
		_, err = DecodeArtifactRequest(raw)
	}
	return command, err
}

// The archive predates negotiation. Even an explicit zero was an unknown field.
func decodeArchivedAdhocCommand(raw json.RawMessage) (TaskAdhocCommand, error) {
	c, err := DecodeTaskAdhocCommand(raw)
	if err != nil {
		return c, err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		return c, err
	}
	if _, ok := fields["fix_precondition"]; ok {
		return c, LifecycleInvalid("unknown_field")
	}
	if _, ok := fields["artifact_escalation_version"]; ok {
		return c, LifecycleInvalid("unknown_field")
	}
	return c, nil
}

func validateTaskAdhocReceiptEvent(r TaskAdhocReceipt, p TaskAdhocParams) error {
	if p.Operation.Kind != "escalate" || r.Phase == "refused" {
		if r.Event != nil {
			return Error(CodeInvalidParams, "unexpected escalation receipt event")
		}
		return nil
	}
	command, err := decodeArchivedAdhocCommand(p.Intent.Command)
	if err != nil {
		return err
	}
	if !sameEscalationEvents(r.Event, command.Event) {
		return Error(CodeInvalidParams, "escalation receipt differs from admitted event")
	}
	return nil
}
func sameEscalationEvents(a, b *executor.EscalationEvent) bool {
	left, err := json.Marshal(a)
	if err != nil {
		return false
	}
	right, err := json.Marshal(b)
	if err != nil {
		return false
	}
	equal, err := sameJSONValues(left, right)
	return err == nil && equal
}
