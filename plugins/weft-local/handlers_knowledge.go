package weftlocal

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// --- Decision handlers ---

func (p *Plugin) registerDecisionHandlers() {
	p.registerHumanDecisionHandlers()
	type decisionParams struct {
		Action       string     `json:"action"`
		ID           string     `json:"id,omitempty"`
		DecisionID   string     `json:"decision_id,omitempty"` // canonical id flag for get; legacy `id` accepted via coalesceID
		ProjectID    string     `json:"project_id,omitempty"`
		Title        string     `json:"title,omitempty"`
		Description  string     `json:"description,omitempty"`
		DecisionType string     `json:"type,omitempty"`
		Status       string     `json:"status,omitempty"`
		Rationale    string     `json:"rationale,omitempty"`
		Alternatives stringList `json:"alternatives,omitempty"`
		DecidedBy    string     `json:"decided_by,omitempty"`
		Query        string     `json:"query,omitempty"`
		Limit        int        `json:"limit,omitempty"`
		Offset       int        `json:"offset,omitempty"`
	}

	registerHandler(p, "decisions", "list", "decision", func(ctx context.Context, req decisionListParams) (HandlerResult, error) {
		if req.View.Value == "requests" {
			return p.listHumanDecisions(ctx, req)
		}
		if req.View.or("records") != "records" || req.TaskID.Present || req.Subject.Present || req.State.Present || req.Version.Present || req.Summary {
			return HandlerResult{}, invalidParams("request filters require view=requests")
		}
		resolved, scopeErr := p.resolveReadScope(ctx, req.ProjectID, req.AllProjects)
		if scopeErr != nil {
			return HandlerResult{}, scopeErr
		}
		pg := parsePagination(req.Limit, req.Offset)
		decisions, err := p.services.knowledge.Decisions.List(ctx, storage.DecisionFilter{
			ProjectIDs:   resolvedProjects(resolved),
			DecisionType: req.DecisionType,
			Status:       req.Status,
			Limit:        pg.Limit + 1, // fetch one extra to detect has_more
			Offset:       pg.Offset,
		})
		return scopedPage(p, decisions, err, pg, resolved, map[string]any{"type": req.DecisionType, "status": req.Status})
	})

	registerHandler(p, "decisions", "get", "decision", func(ctx context.Context, req decisionParams) (HandlerResult, error) {
		decision, err := p.services.knowledge.Decisions.Get(ctx, coalesceID(req.DecisionID, req.ID))
		if err != nil {
			return HandlerResult{}, err
		}
		return result(decision), nil
	})

	registerHandler(p, "decisions", "create", "decision", func(ctx context.Context, req decisionParams) (HandlerResult, error) {
		decision, err := p.services.knowledge.Decisions.Create(ctx, model.CreateDecision{
			ProjectID:    req.ProjectID,
			Title:        req.Title,
			Description:  req.Description,
			DecisionType: req.DecisionType,
			Rationale:    req.Rationale,
			Alternatives: req.Alternatives,
			DecidedBy:    req.DecidedBy,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		return result(decision), nil
	})

	registerHandler(p, "decisions", "search", "decision", func(ctx context.Context, req scopedReadParams) (HandlerResult, error) {
		resolved, scopeErr := p.resolveReadScope(ctx, req.ProjectID, req.AllProjects)
		if scopeErr != nil {
			return HandlerResult{}, scopeErr
		}
		pg := parsePagination(req.Limit, req.Offset)
		decisions, err := p.services.knowledge.Decisions.Search(ctx, storage.DecisionSearchFilter{
			Query:      req.Query,
			ProjectIDs: resolvedProjects(resolved),
			Limit:      pg.Limit + 1, // fetch one extra to detect has_more
			Offset:     pg.Offset,
		})
		return scopedPage(p, decisions, err, pg, resolved, map[string]any{"query": req.Query})
	})
}

// --- Knowledge handlers ---

func (p *Plugin) registerKnowledgeHandlers() {
	type knowledgeParams struct {
		Action       string     `json:"action"`
		ID           string     `json:"id,omitempty"`
		Query        string     `json:"query,omitempty"`
		ProjectID    string     `json:"project_id,omitempty"`
		Title        string     `json:"title,omitempty"`
		Description  string     `json:"description,omitempty"`
		DecisionType string     `json:"type,omitempty"`
		Status       string     `json:"status,omitempty"`
		Rationale    string     `json:"rationale,omitempty"`
		Alternatives stringList `json:"alternatives,omitempty"`
		DecidedBy    string     `json:"decided_by,omitempty"`
		SourceID     string     `json:"source_id,omitempty"`
		SourceType   string     `json:"source_type,omitempty"`
		TargetID     string     `json:"target_id,omitempty"`
		TargetType   string     `json:"target_type,omitempty"`
		RelationType string     `json:"relation_type,omitempty"`
		EntityID     string     `json:"entity_id,omitempty"`
		EntityType   string     `json:"entity_type,omitempty"`
		DecisionID   string     `json:"decision_id,omitempty"`
		Limit        int        `json:"limit,omitempty"`
		Offset       int        `json:"offset,omitempty"`
	}

	registerHandler(p, "knowledge", "decide", "knowledge", func(ctx context.Context, req knowledgeParams) (HandlerResult, error) {
		// knowledge.decide creates a decision in the local decision store — the
		// same persistence path as decisions.create. KnowledgeService.Decide owns
		// validation; the two actions produce identical records.
		decision, err := p.services.knowledge.Knowledge.Decide(ctx, model.CreateDecision{
			ProjectID:    req.ProjectID,
			Title:        req.Title,
			Description:  req.Description,
			DecisionType: req.DecisionType,
			Rationale:    req.Rationale,
			Alternatives: req.Alternatives,
			DecidedBy:    req.DecidedBy,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		return result(decision), nil
	})

	registerHandler(p, "knowledge", "search", "knowledge", func(ctx context.Context, req scopedReadParams) (HandlerResult, error) {
		resolved, scopeErr := p.resolveReadScope(ctx, req.ProjectID, req.AllProjects)
		if scopeErr != nil {
			return HandlerResult{}, scopeErr
		}
		pg := parsePagination(req.Limit, req.Offset)
		decorate := func(base HandlerResult) HandlerResult {
			return scopedReadResult(base, resolved, map[string]any{"type": req.DecisionType, "status": req.Status, "query": req.Query})
		}

		searchResult, err := p.services.knowledge.Knowledge.Search(ctx, req.Query, storage.DecisionFilter{
			ProjectIDs: resolvedProjects(resolved), DecisionType: req.DecisionType, Status: req.Status,
			Limit:  pg.Limit + 1, // fetch one extra to detect has_more
			Offset: pg.Offset,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		// knowledge search keeps the neutral core/knowledge.SearchResult fields
		// (internal/pluginruntime, core/knowledge/contracttest and the e2e CLI
		// test decode them) and adds the shared pagination object: total_count
		// stays the full match count while count is this page's size.
		return packListPage(p, searchResult.Items, pg, func(_ []model.SearchItem, page mcp.PaginatedResult[json.RawMessage]) HandlerResult {
			return decorate(result(knowledgeSearchResponse{
				Items:      page.Items,
				TotalCount: searchResult.TotalCount,
				CorpusSize: searchResult.CorpusSize,
				Query:      searchResult.Query,
				Message:    searchResult.Message,
				Pagination: page.Pagination,
			}))
		})
	})

	registerHandler(p, "knowledge", "get", "knowledge", func(ctx context.Context, req knowledgeParams) (HandlerResult, error) {
		decision, err := p.services.knowledge.Decisions.Get(ctx, coalesceID(req.DecisionID, req.ID))
		if err != nil {
			return HandlerResult{}, err
		}
		return result(decision), nil
	})

	registerHandler(p, "knowledge", "relate", "knowledge", func(ctx context.Context, req knowledgeParams) (HandlerResult, error) {
		rel, err := p.services.knowledge.Knowledge.Relate(ctx, model.CreateRelationship{
			SourceID:     req.SourceID,
			SourceType:   req.SourceType,
			TargetID:     req.TargetID,
			TargetType:   req.TargetType,
			RelationType: req.RelationType,
			Description:  req.Description,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		return result(rel), nil
	})
	registerHandler(p, "knowledge", "context", "knowledge", func(ctx context.Context, req knowledgeParams) (HandlerResult, error) {
		contextResult, err := p.services.knowledge.Knowledge.Context(ctx, req.EntityID, req.EntityType)
		if err != nil {
			return HandlerResult{}, err
		}
		return result(contextResult), nil
	})

	registerHandler(p, "knowledge", "history", "knowledge", func(ctx context.Context, req knowledgeParams) (HandlerResult, error) {
		pg := parsePagination(req.Limit, req.Offset)
		entries, err := p.services.knowledge.Knowledge.History(ctx, storage.HistoryFilter{
			DecisionID: req.DecisionID,
			Limit:      pg.Limit + 1, // fetch one extra to detect has_more
			Offset:     pg.Offset,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		return packListPage(p, entries, pg, nil)
	})
}

// knowledgeSearchResponse is the paginated knowledge.search envelope. It
// declares the neutral core/knowledge.SearchResult fields explicitly so their
// JSON names and order stay stable for the host decoder and the contract test.
type knowledgeSearchResponse struct {
	Items      []json.RawMessage  `json:"items"`
	TotalCount int                `json:"total_count"`
	CorpusSize int                `json:"corpus_size"`
	Query      string             `json:"query"`
	Message    string             `json:"message"`
	Pagination mcp.PaginationInfo `json:"pagination"`
}
