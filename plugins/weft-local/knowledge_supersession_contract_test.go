package weftlocal

import (
	"context"
	"encoding/json"
	"testing"

	coreknowledge "wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/core/knowledge/contracttest"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestKnowledgeSupersessionContract(t *testing.T) {
	contracttest.Run(t, newLocalKnowledgeContractDriver)
}

type localKnowledgeContractDriver struct {
	t       *testing.T
	plugin  *Plugin
	subject string
}

func newLocalKnowledgeContractDriver(t *testing.T) contracttest.Driver {
	t.Helper()
	driver := &localKnowledgeContractDriver{t: t, plugin: testPlugin(t)}
	raw, err := driver.plugin.HandleRequest(context.Background(), "projects", mustMarshal(t, map[string]any{
		"action": "create",
		"name":   "Knowledge supersession contract",
	}))
	if err != nil {
		t.Fatalf("create contract project: %v", err)
	}
	var project struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &project); err != nil {
		t.Fatalf("decode contract project: %v", err)
	}
	driver.subject = project.ID
	return driver
}

func (d *localKnowledgeContractDriver) Subject() string { return d.subject }

func (d *localKnowledgeContractDriver) Decide(ctx context.Context, op coreknowledge.CaptureOp) (*coreknowledge.Decision, error) {
	params := map[string]any{
		"action":      "decide",
		"project_id":  op.Subject,
		"title":       op.Title,
		"description": op.Description,
		"type":        op.Kind,
		"rationale":   op.Rationale,
		"decided_by":  op.Source,
	}
	if op.Alternatives != nil {
		params["alternatives"] = op.Alternatives
	}
	raw, err := d.plugin.HandleRequest(ctx, "knowledge", mustMarshal(d.t, params))
	if err != nil {
		return nil, err
	}
	var decision model.Decision
	if err := json.Unmarshal(raw, &decision); err != nil {
		return nil, err
	}
	return localDecisionToCore(decision), nil
}

func (d *localKnowledgeContractDriver) Relate(ctx context.Context, op coreknowledge.RelateOp) (*coreknowledge.Relationship, error) {
	raw, err := d.plugin.HandleRequest(ctx, "knowledge", mustMarshal(d.t, map[string]any{
		"action":        "relate",
		"source_id":     op.SourceID,
		"source_type":   op.SourceKind,
		"target_id":     op.TargetID,
		"target_type":   op.TargetKind,
		"relation_type": op.Relation,
		"description":   op.Context,
	}))
	if err != nil {
		return nil, err
	}
	var relationship model.KnowledgeRelationship
	if err := json.Unmarshal(raw, &relationship); err != nil {
		return nil, err
	}
	return localRelationshipToCore(relationship), nil
}

func (d *localKnowledgeContractDriver) Get(ctx context.Context, id string) (*coreknowledge.Decision, error) {
	raw, err := d.plugin.HandleRequest(ctx, "knowledge", mustMarshal(d.t, map[string]any{
		"action":      "get",
		"decision_id": id,
	}))
	if err != nil {
		return nil, err
	}
	var decision model.Decision
	if err := json.Unmarshal(raw, &decision); err != nil {
		return nil, err
	}
	return localDecisionToCore(decision), nil
}

func (d *localKnowledgeContractDriver) Search(ctx context.Context, op coreknowledge.SearchOp) (*coreknowledge.SearchResult, error) {
	raw, err := d.plugin.HandleRequest(ctx, "knowledge", mustMarshal(d.t, map[string]any{
		"action":     "search",
		"query":      op.Query,
		"project_id": op.Filters.Subject,
		"type":       op.Filters.Kind,
		"status":     op.Filters.Status,
		"limit":      op.Filters.Limit,
		"offset":     op.Filters.Offset,
	}))
	if err != nil {
		return nil, err
	}
	var result model.SearchResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	items := make([]coreknowledge.SearchItem, 0, len(result.Items))
	for _, item := range result.Items {
		items = append(items, coreknowledge.SearchItem{
			ID: item.ID, Kind: item.Type, Title: item.Title, Rationale: item.Rationale,
			Snippet: item.Snippet, Score: item.Score, MatchedOn: item.MatchedOn,
		})
	}
	return &coreknowledge.SearchResult{
		Items: items, TotalCount: result.TotalCount, CorpusSize: result.CorpusSize,
		Query: result.Query, Message: result.Message,
	}, nil
}

func (d *localKnowledgeContractDriver) Context(ctx context.Context, id, kind string) (*coreknowledge.ContextResult, error) {
	raw, err := d.plugin.HandleRequest(ctx, "knowledge", mustMarshal(d.t, map[string]any{
		"action": "context", "entity_id": id, "entity_type": kind,
	}))
	if err != nil {
		return nil, err
	}
	var result model.ContextResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	relationships := make([]coreknowledge.Relationship, 0, len(result.Relationships))
	for _, relationship := range result.Relationships {
		relationships = append(relationships, *localRelationshipToCore(relationship))
	}
	return &coreknowledge.ContextResult{Topic: result.Topic, Relationships: relationships}, nil
}

func (d *localKnowledgeContractDriver) HistoryCount(ctx context.Context, id string) (int, error) {
	raw, err := d.plugin.HandleRequest(ctx, "knowledge", mustMarshal(d.t, map[string]any{
		"action": "history", "decision_id": id,
	}))
	if err != nil {
		return 0, err
	}
	var result struct {
		Items []model.HistoryEntry `json:"items"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return 0, err
	}
	return len(result.Items), nil
}

func localDecisionToCore(decision model.Decision) *coreknowledge.Decision {
	return &coreknowledge.Decision{
		ID: decision.ID, Subject: decision.ProjectID, Title: decision.Title,
		Description: decision.Description, Kind: decision.DecisionType, Status: decision.Status,
		SupersededBy: decision.SupersededBy, Rationale: decision.Rationale,
		Alternatives: decision.Alternatives, Source: decision.DecidedBy,
		CreatedAt: decision.CreatedAt, UpdatedAt: decision.UpdatedAt,
	}
}

func localRelationshipToCore(relationship model.KnowledgeRelationship) *coreknowledge.Relationship {
	return &coreknowledge.Relationship{
		ID: relationship.ID, SourceID: relationship.SourceID, SourceKind: relationship.SourceType,
		TargetID: relationship.TargetID, TargetKind: relationship.TargetType,
		Relation: relationship.RelationType, Context: relationship.Description, CreatedAt: relationship.CreatedAt,
	}
}
