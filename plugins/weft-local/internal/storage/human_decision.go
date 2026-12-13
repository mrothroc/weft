package storage

import (
	"context"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

type HumanDecisionFilter struct {
	ProjectIDs    []string
	State         string
	Limit, Offset int
}

// HumanDecisionTx is available only inside the provider transaction. A
// settlement compares the original revision and pending state before writing.
type HumanDecisionTx interface {
	CreateHumanDecision(context.Context, *model.HumanDecisionRequest) error
	GetHumanDecision(context.Context, string) (*model.HumanDecisionRequest, error)
	ListHumanDecisions(context.Context, HumanDecisionFilter) ([]model.HumanDecisionRequest, error)
	SettleHumanDecision(context.Context, *model.HumanDecisionRequest) error
}
