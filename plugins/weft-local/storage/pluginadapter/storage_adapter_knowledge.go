package pluginadapter

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

func unsupportedKnowledge(op string) error {
	return fmt.Errorf("plugin storage adapter %s unsupported: %w", op, model.ErrServiceUnavailable)
}

func (s *StorageAdapter) ListDecisions(context.Context, storage.DecisionFilter) ([]model.Decision, error) {
	return nil, unsupportedKnowledge("ListDecisions")
}

func (s *StorageAdapter) GetDecision(context.Context, string) (*model.Decision, error) {
	return nil, unsupportedKnowledge("GetDecision")
}

func (s *StorageAdapter) CreateDecision(context.Context, model.CreateDecision) (*model.Decision, error) {
	return nil, unsupportedKnowledge("CreateDecision")
}

func (s *StorageAdapter) SearchDecisions(context.Context, storage.DecisionSearchFilter) ([]model.Decision, error) {
	return nil, unsupportedKnowledge("SearchDecisions")
}

func (s *StorageAdapter) SupersedeDecision(context.Context, model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	return nil, unsupportedKnowledge("SupersedeDecision")
}

func (s *StorageAdapter) CreateRelationship(context.Context, model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	return nil, unsupportedKnowledge("CreateRelationship")
}

func (s *StorageAdapter) ListRelationships(context.Context, storage.KnowledgeRelFilter) ([]model.KnowledgeRelationship, error) {
	return nil, unsupportedKnowledge("ListRelationships")
}

func (s *StorageAdapter) SearchKnowledge(context.Context, string, storage.DecisionFilter) (*model.SearchResult, error) {
	return nil, unsupportedKnowledge("SearchKnowledge")
}

func (s *StorageAdapter) GetKnowledgeContext(context.Context, string, string) (*model.ContextResult, error) {
	return nil, unsupportedKnowledge("GetKnowledgeContext")
}

func (s *StorageAdapter) ListDecisionHistory(context.Context, storage.HistoryFilter) ([]model.HistoryEntry, error) {
	return nil, unsupportedKnowledge("ListDecisionHistory")
}
