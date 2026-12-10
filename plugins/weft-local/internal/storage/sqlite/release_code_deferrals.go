package sqlite

import (
	"context"
	"fmt"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.ReleaseCodeDeferralAuditWriter = (*txStore)(nil)

func (t *txStore) AppendReleaseCodeDeferralAudits(ctx context.Context, drafts []releasecode.DeferralAuditDraft, at time.Time) error {
	recordedAt := timefmt.Format(at)
	for _, draft := range drafts {
		_, err := t.tx.ExecContext(ctx, `INSERT INTO release_code_review_deferrals
			(release_id, review_result_id, review_attempt_id, finding_id, task_id, named_test, operator, reason, deploy_commit, recorded_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			draft.ReleaseID, draft.ReviewResultID, draft.ReviewAttemptID, draft.Finding,
			draft.TaskID, draft.NamedTest, draft.Operator, draft.Reason, draft.DeployCommit, recordedAt)
		if err != nil {
			return fmt.Errorf("insert audit for finding %q: %w", draft.Finding, err)
		}
	}
	return nil
}
