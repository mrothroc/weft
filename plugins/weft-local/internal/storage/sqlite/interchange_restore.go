package sqlite

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.InterchangeRestoreStore = (*txStore)(nil)

// RestoreDecisionSupersededBy reconstructs an exported forward pointer without
// creating history or applying supersession authoring rules. Import calls it
// only after every decision has been created and its source ID remapped.
func (t *txStore) RestoreDecisionSupersededBy(ctx context.Context, decisionID, replacementID string) error {
	result, err := t.tx.ExecContext(ctx,
		`UPDATE decisions SET superseded_by = ? WHERE id = ?`,
		replacementID, decisionID,
	)
	if err != nil {
		return fmt.Errorf("restoring decision %s superseded_by: %w", decisionID, err)
	}
	if err := requireRowsAffected(result,
		fmt.Sprintf("checking restored decision %s", decisionID),
		fmt.Errorf("decision %s: %w", decisionID, model.ErrNotFound),
	); err != nil {
		return err
	}
	decision, err := getDecision(ctx, t.tx, decisionID)
	if err != nil {
		return fmt.Errorf("reading restored decision %s: %w", decisionID, err)
	}
	t.maybeExport("decisions", decision.ID, decision)
	return nil
}

// RestoreSupersedesRelationship reconstructs the exported edge exactly. It
// intentionally calls the raw insert helper so the edge does not synthesize
// decision state that was absent from the envelope.
func (t *txStore) RestoreSupersedesRelationship(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	if p.RelationType != model.RelationTypeSupersedes {
		return nil, fmt.Errorf("interchange restore requires a supersedes relationship: %w", model.ErrInvalid)
	}
	return createExported(t, "knowledge_relationships", func(v *model.KnowledgeRelationship) string { return v.ID }, func() (*model.KnowledgeRelationship, error) {
		return createRelationship(ctx, t.tx, p)
	})
}
