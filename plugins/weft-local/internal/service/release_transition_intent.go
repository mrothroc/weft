package service

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
)

// ReleaseTransitionIntent carries explicit operator intent for a
// release status transition. It replaces the former context-key side channel
// (embeddedstorage.WithReleaseTransitionBypass): callers now pass the intent
// explicitly via WithTransitionIntent on ReleaseService.Update, and the
// storage protocol carries the same fields explicitly on the
// update-release request envelope (force / allow_skip_code_review /
// operator / bypass_reason / code_review_deferrals).
//
// The zero value means "no operator intent"; gates and the service enforce
// normally (fail-closed).
//
//   - Force is the general escape hatch. It is deliberately NOT sufficient
//     to bypass the release-scoped code-review evidence on the
//     in_progress→deployed transition (see BareForceDeployRejected).
//   - AllowSkipCodeReview explicitly bypasses the code-review evidence
//     subcheck of the release_shipped gate. The gate surfaces an advisory
//     `code_review_bypass` violation naming Operator + Reason.
//   - Operator and Reason form the {who, why} audit tuple for the bypass.
//   - Deferrals use Operator and carry their own reasons and backlog evidence.
type ReleaseTransitionIntent struct {
	Force               bool
	AllowSkipCodeReview bool
	Operator            string
	Reason              string
	Deferrals           []releasecode.Deferral
}

// ReleaseTransitionGate runs the release-lifecycle transition gate for a
// status change. It returns a non-nil error when the gate blocks the
// transition or rejects the explicit operator intent. The implementation lives
// in plugins/weft-local/embeddedstorage and is injected at boot so this package
// stays out of the storage-handler build graph.
type ReleaseTransitionGate func(ctx context.Context, releaseID, fromStatus, toStatus string, intent ReleaseTransitionIntent) error

// ReleaseDeferralUpdate applies the gated transition and its audit in one local transaction.
type ReleaseDeferralUpdate func(ctx context.Context, id string, update model.UpdateRelease, intent ReleaseTransitionIntent) (*model.Release, error)

func (i ReleaseTransitionIntent) ValidateDeferralUpdate(update model.UpdateRelease) error {
	switch {
	case len(i.Deferrals) == 0:
		return fmt.Errorf("supply a nonempty code_review_deferrals array")
	case strings.TrimSpace(i.Operator) == "":
		return fmt.Errorf("code_review_deferrals require a nonblank operator")
	case i.Force || i.AllowSkipCodeReview || i.Reason != "":
		return fmt.Errorf("code_review_deferrals cannot be combined with force, allow_skip_code_review or bypass_reason")
	case update.Status == nil || *update.Status != string(model.ReleaseStatusDeployed):
		return fmt.Errorf("code_review_deferrals require an in_progress to deployed transition")
	case update.ProjectID != nil || update.Labels != nil:
		return fmt.Errorf("change project_id or labels in a separate update before deploying with code_review_deferrals")
	}
	return nil
}

// IsZero reports whether the intent has no operator input.
func (i ReleaseTransitionIntent) IsZero() bool {
	return !i.Force && !i.AllowSkipCodeReview && i.Operator == "" && i.Reason == "" && i.Deferrals == nil
}

// BareForceDeployRejected is the shared fail-closed predicate: bare
// Force=true on the in_progress→deployed transition is rejected unless the
// operator explicitly sets AllowSkipCodeReview. Both enforcement boundaries
// (ReleaseService.Update and the storage-protocol release-update handler)
// consume this single predicate so the rule cannot drift between them.
func (i ReleaseTransitionIntent) BareForceDeployRejected(from, to string) bool {
	return from == string(model.ReleaseStatusInProgress) &&
		to == string(model.ReleaseStatusDeployed) &&
		i.Force && !i.AllowSkipCodeReview
}

// ReleaseUpdateOption configures optional behavior on ReleaseService.Update.
type ReleaseUpdateOption func(*releaseUpdateConfig)

type releaseUpdateConfig struct {
	intent ReleaseTransitionIntent
}

// WithTransitionIntent attaches explicit operator bypass intent to a release
// update. Callers that change release status with any bypass knob set MUST
// use this option; the former context-key stamping has been removed.
func WithTransitionIntent(intent ReleaseTransitionIntent) ReleaseUpdateOption {
	return func(c *releaseUpdateConfig) {
		c.intent = intent
	}
}

// auditReleaseTransitionIntent writes the operator-attributable audit entry
// for explicit bypass intent observed at the service boundary. Mirrors the
// audit shape the storage-protocol handler writes when it runs the gate, so
// the {release, operator, reason} tuple is recorded regardless of which
// boundary the intent entered through.
func auditReleaseTransitionIntent(ctx context.Context, releaseID, from, to string, intent ReleaseTransitionIntent) {
	if !intent.AllowSkipCodeReview {
		return
	}
	operator := intent.Operator
	if operator == "" {
		operator = "(operator unknown)"
	}
	reason := intent.Reason
	if reason == "" {
		reason = "(no reason supplied)"
	}
	slog.WarnContext(ctx, "release transition: explicit bypass intent received at service boundary",
		"release_id", releaseID,
		"from_status", from,
		"to_status", to,
		"allow_skip_code_review", intent.AllowSkipCodeReview,
		"operator", operator,
		"reason", reason,
		"audit", true,
	)
}
