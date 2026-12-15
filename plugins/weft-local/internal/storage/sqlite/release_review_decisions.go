package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// The decision write is transaction-only. The release-status path already
// holds the transaction, so txStore is the only implementor; a standalone
// SQLiteStore writer would have to open its own transaction and could not be
// atomic with the status change.
var _ storage.ReleaseReviewDecisionWriter = (*txStore)(nil)

// appendReleaseReviewDecision writes one deploy-time decision on the caller's
// querier. It is only reached inside the release-status transaction, so an
// aborted status write rolls the decision back with it. selected_result_ids and
// reasons are stored as JSON text so the row round-trips; decided_at uses the
// fixed-width core/timefmt encoding every compared SQLite timestamp uses.
func appendReleaseReviewDecision(ctx context.Context, q querier, decision releasecode.ReleaseReviewDecision, at time.Time) error {
	if decision.ReleaseID == "" || decision.Outcome == "" {
		return fmt.Errorf("release review decision requires a release and an outcome")
	}
	selected := decision.SelectedResultIDs
	if selected == nil {
		selected = []string{}
	}
	reasons := decision.Reasons
	if reasons == nil {
		reasons = []string{}
	}
	selectedJSON, err := json.Marshal(selected)
	if err != nil {
		return fmt.Errorf("encoding release review decision selected results: %w", err)
	}
	reasonsJSON, err := json.Marshal(reasons)
	if err != nil {
		return fmt.Errorf("encoding release review decision reasons: %w", err)
	}
	_, err = q.ExecContext(ctx, `INSERT INTO release_review_decisions
		(release_id, target, head_commit, policy_sha256, selected_result_ids, outcome, reasons, operator, bypass_reason, decided_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		decision.ReleaseID, decision.Target, decision.HeadCommit, decision.PolicySHA256,
		string(selectedJSON), decision.Outcome, string(reasonsJSON),
		decision.Operator, decision.BypassReason, timefmt.Format(at))
	if err != nil {
		return fmt.Errorf("recording release review decision for %s: %w", decision.ReleaseID, err)
	}
	return nil
}

// AppendReleaseReviewDecision writes the decision on the transaction store. The
// caller must already be inside the release-status transaction.
func (t *txStore) AppendReleaseReviewDecision(ctx context.Context, decision releasecode.ReleaseReviewDecision, at time.Time) error {
	return appendReleaseReviewDecision(ctx, t.tx, decision, at)
}
