package service

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// DecisionService provides business logic for decision operations.
// It owns validation and delegates persistence to the store.
type DecisionService struct {
	store storage.DecisionStore
}

// NewDecisionService creates a new DecisionService backed by the given store.
func NewDecisionService(store storage.DecisionStore) *DecisionService {
	return &DecisionService{store: store}
}

// List returns decisions matching the given filter.
func (s *DecisionService) List(ctx context.Context, filter storage.DecisionFilter) ([]model.Decision, error) {
	return s.store.ListDecisions(ctx, filter)
}

// Get returns a single decision by ID.
func (s *DecisionService) Get(ctx context.Context, id string) (*model.Decision, error) {
	return s.store.GetDecision(ctx, id)
}

// Create admits a new decision under the generated recording policy.
func (s *DecisionService) Create(ctx context.Context, p model.CreateDecision) (*model.Decision, error) {
	if err := validateDecisionRecording(p); err != nil {
		return nil, err
	}
	return s.persist(ctx, p)
}

// RestoreFromInterchange replays an existing decision. Older envelopes can
// omit rationale or attribution, so replay retains the prior admission rules.
func (s *DecisionService) RestoreFromInterchange(ctx context.Context, p model.CreateDecision) (*model.Decision, error) {
	if p.Title == "" {
		return nil, fmt.Errorf("decision title is required: %w", model.ErrInvalid)
	}
	if p.ProjectID == "" {
		return nil, fmt.Errorf("project_id is required: %w", model.ErrInvalid)
	}
	if p.DecidedBy != "" && !model.ValidDecidedBy(p.DecidedBy) {
		return nil, fmt.Errorf("invalid decided_by %q: %w", p.DecidedBy, model.ErrInvalid)
	}
	if p.DecisionType != "" && !model.ValidDecisionType(p.DecisionType) {
		return nil, fmt.Errorf("invalid decision_type %q: %w", p.DecisionType, model.ErrInvalid)
	}
	return s.persist(ctx, p)
}

func (s *DecisionService) persist(ctx context.Context, p model.CreateDecision) (*model.Decision, error) {
	if p.Status != "" && !model.ValidDecisionStatus(p.Status) {
		return nil, fmt.Errorf("invalid decision status %q: %w", p.Status, model.ErrInvalid)
	}
	return s.store.CreateDecision(ctx, p)
}

func validateDecisionRecording(p model.CreateDecision) error {
	policy, err := paramcontract.RecordingPolicy()
	if err != nil {
		return fmt.Errorf("decision recording policy unavailable: %w: %w", model.ErrServiceUnavailable, err)
	}
	data, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("encode decision recording input: %w: %w", model.ErrInvalid, err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		return fmt.Errorf("decode decision recording input: %w", err)
	}
	fields["type"] = fields["decision_type"]
	delete(fields, "decision_type")
	for _, name := range policy.Required {
		value := fields[name]
		text, isString := value.(string)
		if value == nil || (isString && paramcontract.IsBlank(text)) {
			return fmt.Errorf("missing required field: %s: %w", name, model.ErrInvalid)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(policy.Enums)) {
		value := fields[name]
		text, ok := value.(string)
		if value == nil || (ok && text == "") {
			continue
		}
		if !ok || !slices.Contains(policy.Enums[name], text) {
			return fmt.Errorf("invalid %s %q: allowed values %v: %w", name, value, policy.Enums[name], model.ErrInvalid)
		}
	}
	return nil
}

// Search searches decisions by keyword.
func (s *DecisionService) Search(ctx context.Context, filter storage.DecisionSearchFilter) ([]model.Decision, error) {
	return s.store.SearchDecisions(ctx, filter)
}
