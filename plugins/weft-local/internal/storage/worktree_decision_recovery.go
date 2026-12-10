package storage

import (
	"context"
	"wefthq.dev/weft/core/executor"
)

// WorktreeDecisionRecovery is owner evidence from the caller's transaction.
// A publication receipt discharges selection uncertainty, not a core effect hold.
type WorktreeDecisionRecovery struct {
	InspectionReleased bool
	RecoveryHeld       bool
	Reason             string
}

// WorktreeDecisionRecoveryReader is transaction-only. Root services, RPCs and
// other database handles cannot supply evidence while pruning holds the writer.
type WorktreeDecisionRecoveryReader interface {
	InspectWorktreeDecisionRecovery(context.Context, executor.WorktreeRecord) (WorktreeDecisionRecovery, error)
}
