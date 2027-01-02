package daemonproto

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
)

const MethodTaskAdhocAuditedRelease = "task_adhoc_audited_release"
const AdhocAuditedRelease = "audited_release"

type AdhocReleaseOwner struct {
	BindingID     string `json:"binding_id"`
	ReservationID string `json:"reservation_id"`
	ActorID       string `json:"actor_id"`
}

// AdhocAuditReceipt projects the host's immutable reconcile intent. The host
// confirms it only after acknowledging the provider's closed effect receipt.
type AdhocAuditReceipt struct {
	Version     int    `json:"version"`
	OperationID string `json:"operation_id"`
	RunID       string `json:"run_id"`
	Attempt     uint64 `json:"attempt"`
	Generation  string `json:"generation"`
	Kind        string `json:"kind"`
	Digest      string `json:"digest"`
}

type AdhocAuditedReleaseCommand struct {
	Owner AdhocReleaseOwner `json:"owner"`
	// GuardVersion is the request digest of the original signed reserve.
	GuardVersion string            `json:"guard_version"`
	Reason       string            `json:"reason"`
	Operator     string            `json:"operator"`
	Receipt      AdhocAuditReceipt `json:"receipt"`
}

// DecodeAdhocAuditedReleaseCommand validates the closed command shape.
// AuthenticateAdhocEffectReference also binds it to the signed acquisition.
func DecodeAdhocAuditedReleaseCommand(raw json.RawMessage) (AdhocAuditedReleaseCommand, error) {
	var c AdhocAuditedReleaseCommand
	if err := DecodeClosed(raw, &c); err != nil {
		return c, err
	}
	uid, err := strconv.ParseUint(strings.TrimPrefix(c.Operator, "uid:"), 10, 32)
	r := c.Receipt
	if err != nil || c.Operator != "uid:"+strconv.FormatUint(uid, 10) ||
		!adhocID(c.Owner.BindingID) || !adhocID(c.Owner.ReservationID) || !adhocID(c.Owner.ActorID) ||
		!ValidLifecycleDigest(c.GuardVersion) || strings.TrimSpace(c.Reason) == "" || len(c.Reason) > executor.FailureMessageLimit || !utf8.ValidString(c.Reason) || strings.ContainsRune(c.Reason, 0) ||
		r.Version != 1 || r.Kind != "reconcile" || !adhocID(r.OperationID) || !adhocID(r.RunID) || r.Attempt == 0 || !ValidLifecycleGeneration(r.Generation) || !ValidLifecycleDigest(r.Digest) {
		return c, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return c, nil
}

// DecodeAdhocOperationCommand checks the command against its enclosing signed
// acquisition. Audited release never carries ordinary command fields.
func DecodeAdhocOperationCommand(op AdhocEffectOperation) (TaskAdhocCommand, error) {
	if op.Kind != AdhocAuditedRelease {
		cmd, err := DecodeTaskAdhocCommand(op.Command)
		if err != nil {
			return cmd, err
		}
		if !cmd.validStageRecovery(op) {
			return TaskAdhocCommand{}, AdhocReferenceFailure("adhoc_reference_invalid")
		}
		if cmd.ArtifactEscalationVersion != 0 {
			b := cmd.Artifact.Binding
			if op.Kind != "artifact" || op.Run.Placement != "adhoc" || op.OperationID != cmd.Artifact.OperationKey ||
				b.TaskRef != op.Scope.TaskRef || b.RunID != op.Run.RunID || b.Attempt != op.Run.Attempt || b.Generation != op.LeaseGeneration {
				return TaskAdhocCommand{}, AdhocReferenceFailure("adhoc_reference_invalid")
			}
		}
		if cmd.Fix != nil && (op.Kind != "reserve" || op.Scope != cmd.Fix.Position.Scope || op.Run.PredecessorRunID != cmd.Fix.Position.RunID || op.Run.Placement != "adhoc") {
			return TaskAdhocCommand{}, AdhocReferenceFailure("adhoc_reference_invalid")
		}
		if policy := cmd.ClaimPolicy; policy != nil && (op.Kind != "reserve" || policy.Version != 1 || (policy.Handoff != nil && !policy.Handoff.Valid())) {
			return TaskAdhocCommand{}, AdhocReferenceFailure("adhoc_reference_invalid")
		}
		return cmd, err
	}
	c, err := DecodeAdhocAuditedReleaseCommand(op.Command)
	if err != nil || c.Owner != (AdhocReleaseOwner{op.BindingID, op.ReservationID, op.ActorID}) || c.Receipt.RunID != op.Run.RunID || c.Receipt.Attempt != op.Run.Attempt || c.Receipt.Generation != op.LeaseGeneration {
		return TaskAdhocCommand{}, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return TaskAdhocCommand{}, nil
}
