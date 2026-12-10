package executor

import (
	"context"

	"wefthq.dev/weft/core/knowledge"
)

// KnowledgeProvider queries relevant decisions for a neutral subject.
type KnowledgeProvider interface {
	QueryRelevant(ctx context.Context, subject string, topic string) ([]knowledge.ContextItem, error)
}
