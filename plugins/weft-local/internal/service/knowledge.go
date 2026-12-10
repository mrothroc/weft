package service

import (
	"context"
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/gates/kbconstraint"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// KnowledgeService provides business logic for knowledge graph operations.
// It owns validation and delegates persistence to the store.
//
// The same backing store satisfies both KnowledgeStore (relationships, search,
// context, history) and DecisionStore (decision CRUD): knowledge.decide and
// decisions.create are two front doors onto one local decision store, so
// Decide persists through decisionStore exactly like DecisionService.Create.
type KnowledgeService struct {
	store             storage.KnowledgeStore
	decisionStore     storage.DecisionStore
	supersessionStore storage.DecisionSupersessionStore
}

// NewKnowledgeService creates a new KnowledgeService backed by the given store.
// The store normally satisfies both KnowledgeStore and DecisionStore (the full
// plugin storage.Store does) so the knowledge.decide action can persist
// decisions locally. When the supplied KnowledgeStore is not also a
// DecisionStore, decisionStore is left nil and Decide reports that the local
// decision store is unavailable rather than silently dropping the decision.
func NewKnowledgeService(store storage.KnowledgeStore) *KnowledgeService {
	svc := &KnowledgeService{store: store}
	if ds, ok := store.(storage.DecisionStore); ok {
		svc.decisionStore = ds
	}
	if ss, ok := store.(storage.DecisionSupersessionStore); ok {
		svc.supersessionStore = ss
	}
	return svc
}

// Decide creates a decision in the local decision store. It is the
// knowledge.decide action's implementation and shares validation + persistence
// with DecisionService.Create so knowledge.decide and decisions.create produce
// identical records. Missing or invalid recording fields return model.ErrInvalid.
func (s *KnowledgeService) Decide(ctx context.Context, p model.CreateDecision) (*model.Decision, error) {
	if s.decisionStore == nil {
		return nil, fmt.Errorf("local decision store unavailable: %w", model.ErrServiceUnavailable)
	}
	if err := validateDecisionRecording(p); err != nil {
		return nil, err
	}
	return s.decisionStore.CreateDecision(ctx, p)
}

// Search searches the knowledge base for decisions matching the query.
func (s *KnowledgeService) Search(ctx context.Context, query string, filter storage.DecisionFilter) (*model.SearchResult, error) {
	if query == "" {
		return nil, fmt.Errorf("query is required: %w", model.ErrInvalid)
	}
	return s.store.SearchKnowledge(ctx, query, filter)
}

// SearchDesignDecisions supplies the review gate with bounded, project-scoped
// human decisions. The store applies eligibility before ranking and limiting.
func (s *KnowledgeService) SearchDesignDecisions(ctx context.Context, query, projectID string, limit int) ([]kbconstraint.DecisionSummary, error) {
	if s == nil || s.store == nil {
		return nil, model.ErrServiceUnavailable
	}
	if strings.TrimSpace(projectID) == "" || limit <= 0 {
		return nil, fmt.Errorf("design decision search requires a project and positive limit: %w", model.ErrInvalid)
	}
	result, err := s.Search(ctx, query, storage.DecisionFilter{ProjectID: projectID, Limit: limit, DesignReview: true})
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("decision search returned no result: %w", model.ErrServiceUnavailable)
	}
	decisions := make([]kbconstraint.DecisionSummary, 0, len(result.Items))
	for _, item := range result.Items {
		decisions = append(decisions, kbconstraint.DecisionSummary{ID: item.ID, Title: item.Title, Rationale: item.Rationale})
	}
	return decisions, nil
}

// Relate creates a relationship between two knowledge entities.
// Validates that the relation_type is valid.
func (s *KnowledgeService) Relate(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	if p.SourceID == "" {
		return nil, fmt.Errorf("source_id is required: %w", model.ErrInvalid)
	}
	if p.SourceType == "" {
		return nil, fmt.Errorf("source_type is required: %w", model.ErrInvalid)
	}
	if p.TargetID == "" {
		return nil, fmt.Errorf("target_id is required: %w", model.ErrInvalid)
	}
	if p.TargetType == "" {
		return nil, fmt.Errorf("target_type is required: %w", model.ErrInvalid)
	}
	if !model.ValidRelationType(p.RelationType) {
		return nil, fmt.Errorf("invalid relation_type %q (must be one of: %v): %w",
			p.RelationType, model.AllRelationTypes(), model.ErrInvalid)
	}
	if p.RelationType == model.RelationTypeSupersedes {
		if p.SourceType != "decision" || p.TargetType != "decision" {
			return nil, fmt.Errorf("supersedes requires decision source_type and target_type: %w", model.ErrInvalid)
		}
		if s.supersessionStore == nil {
			return nil, fmt.Errorf("decision supersession store unavailable: %w", model.ErrServiceUnavailable)
		}
		return s.supersessionStore.SupersedeDecision(ctx, p)
	}
	return s.store.CreateRelationship(ctx, p)
}

// Context returns contextual knowledge for a given entity.
func (s *KnowledgeService) Context(ctx context.Context, entityID, entityType string) (*model.ContextResult, error) {
	if entityID == "" {
		return nil, fmt.Errorf("entity_id is required: %w", model.ErrInvalid)
	}
	if entityType == "" {
		return nil, fmt.Errorf("entity_type is required: %w", model.ErrInvalid)
	}
	return s.store.GetKnowledgeContext(ctx, entityID, entityType)
}

// History returns the change history for a decision.
func (s *KnowledgeService) History(ctx context.Context, filter storage.HistoryFilter) ([]model.HistoryEntry, error) {
	if filter.DecisionID == "" {
		return nil, fmt.Errorf("decision_id is required: %w", model.ErrInvalid)
	}
	return s.store.ListDecisionHistory(ctx, filter)
}
