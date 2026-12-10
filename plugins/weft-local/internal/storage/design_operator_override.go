package storage

import (
	"context"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

type DesignOperatorOverrideReader interface {
	GetDesignOperatorOverride(ctx context.Context, designID, appliedUpdatedAt string) (*model.DesignOperatorOverride, error)
}

// DesignOperatorOverrideWriter is available only in a real local transaction.
type DesignOperatorOverrideWriter interface {
	FenceDesignOperatorOverride(ctx context.Context) error
	CheckDesignOperatorOverrideDispatchHold(ctx context.Context, taskID string) error
	CreateDesignOperatorOverride(ctx context.Context, record model.DesignOperatorOverride) (*model.DesignOperatorOverride, error)
}

// DesignApprovalStatusWriter applies the status within the transaction that
// persists the corresponding approval authority.
type DesignApprovalStatusWriter interface {
	ApplyDesignApproval(ctx context.Context, id string, expected time.Time, reviewedAt *time.Time) (*model.Design, error)
}

// HistoricalDesignWriter restores imported status and timestamps without
// conveying approval authority to the new design.
type HistoricalDesignWriter interface {
	RestoreHistoricalDesign(ctx context.Context, id string, update model.UpdateDesign) (*model.Design, error)
}

// TaskDesignCompletionReader returns the approval observed at task completion.
type TaskDesignCompletionReader interface {
	GetTaskDesignCompletion(ctx context.Context, taskID string) (*taskaudit.DesignApproval, error)
}
