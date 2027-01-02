package daemonproto

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode"

	"wefthq.dev/weft/core/executor"
)

func NewAdhocEffectReceipt(p AdhocEffectParams, phase, refusal string) (AdhocEffectReceipt, error) {
	c := p.Reference.Claims
	digest, err := AdhocReferenceClaimsDigest(c)
	if err != nil {
		return AdhocEffectReceipt{}, err
	}
	return AdhocEffectReceipt{Version: 2, IssuerID: c.IssuerID, IssuerEpoch: c.IssuerEpoch, ReferenceID: c.ReferenceID, ReferenceClaimsDigest: digest, RequestDigest: c.RequestDigest, Scope: p.Operation.Scope, AdhocReceiptBinding: p.Operation.AdhocReceiptBinding, Phase: phase, Refusal: refusal}, nil
}

func validAdhocReceipt(r AdhocEffectReceipt, p AdhocEffectParams) bool {
	expected, err := NewAdhocEffectReceipt(p, r.Phase, r.Refusal)
	if err != nil {
		return false
	}
	left, e1 := adhocDigest(r.AdhocReceiptBinding)
	right, e2 := adhocDigest(expected.AdhocReceiptBinding)
	if r.Version != 2 || r.IssuerID != expected.IssuerID || r.IssuerEpoch != expected.IssuerEpoch || r.ReferenceID != expected.ReferenceID || r.ReferenceClaimsDigest != expected.ReferenceClaimsDigest || r.RequestDigest != expected.RequestDigest || r.Scope != expected.Scope || e1 != nil || e2 != nil || left != right {
		return false
	}
	phase := "active"
	switch p.Operation.Kind {
	case "reserve":
		phase = "reserved"
	case "complete", "fail", "escalate", "close":
		phase = "closing"
	case "release", AdhocAuditedRelease:
		phase = "closed"
	}
	if r.Phase != "refused" && r.Phase != phase {
		return false
	}
	if r.Phase == "refused" {
		if r.Refusal == "" {
			return false
		}
	} else if r.Refusal != "" || r.RefusalKind != "" {
		return false
	}
	command, err := DecodeAdhocOperationCommand(p.Operation)
	if r.Phase == "refused" {
		if r.Crash != nil || r.RecoverFailure != "" || r.Implementation != nil || r.ReleasedVersion != nil {
			return false
		}
	} else if r.RecoverFailure != command.RecoverFailure ||
		(r.Crash == nil) != (command.Crash == nil) || r.Crash != nil && *r.Crash != *command.Crash ||
		r.ReleasedVersion != nil && (r.Kind != "release" || r.ReleasedVersion.IsZero()) ||
		r.Implementation != nil && (r.Kind != "state" || r.Run.PredecessorRunID == "" || strings.TrimSpace(r.Implementation.Outcome) == "" || strings.TrimSpace(r.Implementation.Reason) == "") {
		return false
	}
	if command.Fix != nil && r.Phase != "refused" {
		if r.Phase != "reserved" || r.Fix == nil || r.Fix.Version != 1 || !adhocID(r.Fix.History) || r.ClaimResult == nil || !r.ClaimResult.Performed {
			return false
		}
	} else if r.Fix != nil {
		return false
	}
	if err != nil || !validClaimReceipt(command.ClaimPolicy, r) {
		return false
	}
	if p.Operation.Kind == "artifact" {
		if r.Phase == "refused" {
			if r.Artifact != nil || !slices.Contains(executor.ArtifactFailureReasons(), r.ArtifactReason) {
				return false
			}
			return r.Event == nil || validArtifactEscalation(command, r)
		}
		if command.Artifact == nil || r.Artifact == nil || r.ArtifactReason != "" || executor.ValidateArtifactAck(*command.Artifact, *r.Artifact) != nil {
			return false
		}
		if ValidateArtifactFeedback(command.ArtifactFeedbackVersion, *r.Artifact) != nil {
			return false
		}
	} else if r.Artifact != nil || r.ArtifactReason != "" {
		return false
	}
	if p.Operation.Kind == "escalate" && r.Phase != "refused" {
		return sameEscalationEvents(r.Event, command.Event)
	}
	return r.Event == nil
}

// A refusal may request review, but only the eventual terminal command
// carries execution evidence or authority to pause the task.
func validArtifactEscalation(c TaskAdhocCommand, r AdhocEffectReceipt) bool {
	e := r.Event
	if c.ArtifactEscalationVersion != ArtifactEscalationVersion || r.ArtifactReason != "ARTIFACT_HOOK_FAILED" ||
		strings.TrimSpace(r.Refusal) == "" || r.RefusalKind != "" ||
		e.TaskID != r.Scope.TaskRef || e.Reason != executor.EscalationReasonHumanReviewRequest ||
		e.Diagnostic != nil || e.Dehydration != nil || e.TargetEngine != "" || len(e.GateHistory) != 0 ||
		e.RevisionCount != 0 || e.RevisionBudget != 0 || string(e.TaskSpec) != "null" {
		return false
	}
	return validReviewText(e.Question) && len(e.Metadata) == 1 && validReviewText(e.Metadata["review_session_id"]) &&
		len(e.Options) > 0 && len(e.Options) <= 16 && !slices.ContainsFunc(e.Options, func(v string) bool { return !validReviewText(v) })
}

func validReviewText(s string) bool {
	return s != "" && len(s) <= 512 && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

func DecodeAdhocEffectResult(raw json.RawMessage, p AdhocEffectParams) (AdhocEffectResult, error) {
	r, err := DecodeLifecycle[AdhocEffectResult](raw, func(v any) (bool, bool) {
		x, ok := v.(AdhocEffectResult)
		return ok && x.Version == 2 && validAdhocReceipt(x.Receipt, p), ok
	})
	if err != nil {
		return r, AdhocReferenceFailure("adhoc_reference_reused")
	}
	return r, nil
}

func NewAdhocCancellationTombstone(p AdhocCancelParams, now time.Time) (AdhocCancellationTombstone, error) {
	if !validAdhocCancellation(p) || !validAdhocInstant(now) {
		return AdhocCancellationTombstone{}, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	c, r := p.Claims, p.Reference.Claims
	return AdhocCancellationTombstone{Version: 1, IssuerID: r.IssuerID, IssuerEpoch: r.IssuerEpoch, ReferenceID: r.ReferenceID, ReferenceClaimsDigest: c.ReferenceClaimsDigest, RequestDigest: r.RequestDigest, Scope: r.AdhocEffectScope, AdhocCorrelation: r.AdhocCorrelation, CancellationID: c.CancellationID, CancelledAt: now}, nil
}

func DecodeAdhocCancelResult(raw json.RawMessage, p AdhocCancelParams) (AdhocCancelResult, error) {
	r, err := DecodeLifecycle[AdhocCancelResult](raw, func(v any) (bool, bool) {
		x, ok := v.(AdhocCancelResult)
		return ok && validAdhocCancelResult(x, p), ok
	})
	if err != nil {
		return r, AdhocReferenceFailure("adhoc_reference_reused")
	}
	return r, nil
}
func validAdhocCancelResult(result AdhocCancelResult, p AdhocCancelParams) bool {
	r, c := result.Receipt, p.Claims
	if !validAdhocCancellation(p) || result.Version != 2 || r.Version != 1 || r.IssuerID != c.IssuerID || r.ReferenceID != c.ReferenceID || r.ReferenceClaimsDigest != c.ReferenceClaimsDigest || r.OperationID != c.OperationID || r.RequestDigest != c.RequestDigest || r.CancellationID != c.CancellationID {
		return false
	}
	switch r.Outcome {
	case "cancelled":
		t, err := DecodeLifecycle[AdhocCancellationTombstone](r.Receipt, func(v any) (bool, bool) { _, ok := v.(AdhocCancellationTombstone); return true, ok })
		if err != nil {
			return false
		}
		expected, err := NewAdhocCancellationTombstone(p, t.CancelledAt)
		if err != nil {
			return false
		}
		left, e1 := adhocDigest(t)
		right, e2 := adhocDigest(expected)
		return e1 == nil && e2 == nil && left == right
	case "already_committed":
		receipt, err := DecodeLifecycle[AdhocEffectReceipt](r.Receipt, func(v any) (bool, bool) { _, ok := v.(AdhocEffectReceipt); return true, ok })
		if err != nil {
			return false
		}
		ref := p.Reference.Claims
		digest, e1 := adhocDigest(receipt.AdhocReceiptBinding)
		expected, e2 := adhocDigest(ref.AdhocReceiptBinding)
		return receipt.Version == 2 && receipt.IssuerID == c.IssuerID && receipt.IssuerEpoch == c.IssuerEpoch && receipt.ReferenceID == c.ReferenceID && receipt.ReferenceClaimsDigest == c.ReferenceClaimsDigest && receipt.RequestDigest == c.RequestDigest && receipt.Scope == ref.AdhocEffectScope && e1 == nil && e2 == nil && digest == expected && slices.Contains([]string{"reserved", "active", "closing", "closed", "refused"}, receipt.Phase)
	default:
		return false
	}
}
