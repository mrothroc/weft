package dispatch

import (
	"context"
	"errors"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/taskcoord"
)

// ClaimReport is independent of the eventual execution outcome.
type ClaimReport struct {
	Authorship       *daemonproto.ClaimAssessment `json:"authorship,omitempty"`
	AuthorshipStatus string                       `json:"authorship_status,omitempty"`
}

const handoffRequirements = "both --design-cleared-by and --design-cleared-reason with nonblank values for a stored task and --placement adhoc"
const handoffUsage = "Supply " + handoffRequirements + "."

// ValidateClaimHandoff validates an explicitly requested handoff, even if both flags were blank.
// Only ad hoc placement carries a handoff; pool placement is refused before any claim or admission.
func ValidateClaimHandoff(placement, taskID string, h daemonproto.ClaimHandoff) (daemonproto.ClaimHandoff, error) {
	if placement != "adhoc" || strings.TrimSpace(taskID) == "" || !h.Valid() {
		return daemonproto.ClaimHandoff{}, RefuseInput("CLAIM_HANDOFF_INVALID", errors.New("claim handoff requires "+handoffRequirements))
	}
	return daemonproto.ClaimHandoff{Actor: strings.TrimSpace(h.Actor), Reason: strings.TrimSpace(h.Reason)}, nil
}

// reserveTask binds the one-claim handoff to the same signed request as the
// range precondition. Return only acknowledged evidence, before activation.
func (p *PreparedDispatch) reserveTask(ctx context.Context, coordination *taskcoord.Adapter) (ClaimReport, error) {
	command := daemonproto.TaskAdhocCommand{Reconcile: p.input.Reconcile}
	if p.service.deps.Adhoc.ClaimReporting {
		command.ClaimPolicy = &daemonproto.AdhocClaimPolicy{Version: 1}
		if handoff := p.input.ClaimHandoff; handoff.Valid() {
			command.ClaimPolicy.Handoff = &handoff
		}
	}
	if r := p.recovery; r != nil {
		command.RecoverFailure = r.FailureID
		command.RecoveryDigest = executor.ArtifactDigest(r)
		command.ExpectedUpdatedAt = &r.Updated
	}
	if p.fix != nil {
		command.Fix = &p.fix.Condition
		command.ExpectedUpdatedAt = &p.fix.Condition.Position.Updated
	}
	if p.rangePosition != nil {
		command.ExpectedUpdatedAt = &p.rangePosition.UpdatedAt
		command.RangePrecondition = &daemonproto.TaskRangePrecondition{Entry: p.rangePlan.Range.Entry, Position: *p.rangePosition}
	}
	reserve, e := coordination.Request("reserve", command)
	if e != nil {
		return ClaimReport{}, e
	}
	receipt, e := coordination.Execute(ctx, reserve)
	if e != nil {
		var pe *transport.ProtocolError
		if p.fix != nil && errors.As(e, &pe) && pe.ErrorKind() == "fix_position_changed" {
			return ClaimReport{}, fixError("FIX_POSITION_CHANGED")
		}
		return ClaimReport{}, e
	}
	switch {
	case receipt.ClaimResult == nil:
		return ClaimReport{AuthorshipStatus: "unavailable"}, nil
	case !receipt.ClaimResult.Performed:
		return ClaimReport{AuthorshipStatus: "not_claimed"}, nil
	default:
		return ClaimReport{Authorship: receipt.ClaimResult.Assessment}, nil
	}
}
