package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	coreknowledge "wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/core/sqlpaging"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Shared query functions that work with both *sql.DB and *sql.Tx via the querier interface.

// listDecisions returns decisions matching the given filter.
func listDecisions(ctx context.Context, q querier, filter storage.DecisionFilter) ([]model.Decision, error) {
	var args []any
	var conditions []string

	appendProjectScope(&conditions, &args, "project_id", filter.ProjectIDs)

	if filter.ProjectID != "" {
		conditions = append(conditions, "project_id = ?")
		args = append(args, filter.ProjectID)
	}

	if filter.DecisionType != "" {
		conditions = append(conditions, "decision_type = ?")
		args = append(args, filter.DecisionType)
	}

	if filter.Status != "" {
		conditions = append(conditions, "status = ?")
		args = append(args, filter.Status)
	}

	return finishList(ctx, q, "SELECT id, project_id, title, description, decision_type, status, superseded_by, rationale, alternatives, decided_by, impact_level, confidence, created_at, updated_at FROM decisions", conditions, args, filter.Limit, filter.Offset, "decision", scanDecision)
}

// getDecision retrieves a single decision by ID.
// Returns model.ErrNotFound if no decision exists with the given ID.
func getDecision(ctx context.Context, q querier, id string) (*model.Decision, error) {
	return getByID(ctx, q, "SELECT id, project_id, title, description, decision_type, status, superseded_by, rationale, alternatives, decided_by, impact_level, confidence, created_at, updated_at FROM decisions WHERE id = ?", id, "decision", scanDecision)
}

// createDecision inserts a new decision and returns the created entity.
// Returns model.ErrNotFound if the project_id references a non-existent project.
func createDecision(ctx context.Context, q querier, p model.CreateDecision) (*model.Decision, error) {
	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating decision: %w", err)
	}
	now := formatTime(time.Now())

	decisionType := p.DecisionType
	if decisionType == "" {
		decisionType = model.DecisionTypeTechnical
	}

	decidedBy := p.DecidedBy
	if decidedBy == "" {
		decidedBy = model.DecidedByHuman
	}
	status := p.Status
	if status == "" {
		status = model.DecisionStatusProposed
	}
	impactLevel := p.ImpactLevel
	confidence := p.Confidence

	alternatives := p.Alternatives
	if alternatives == nil {
		alternatives = []string{}
	}
	altJSON, err := json.Marshal(alternatives)
	if err != nil {
		return nil, fmt.Errorf("marshaling alternatives: %w", err)
	}

	_, err = q.ExecContext(ctx,
		`INSERT INTO decisions (id, project_id, title, description, decision_type, status, rationale, alternatives, decided_by, impact_level, confidence, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, p.ProjectID, p.Title, p.Description, decisionType, status, p.Rationale, string(altJSON), decidedBy, impactLevel, confidence, now, now,
	)
	if err != nil {
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("project %s: %w", p.ProjectID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("creating decision: %w", err)
	}

	return getDecision(ctx, q, id)
}

// decisionSearchPlan is the single local definition of decision-search
// matching and ordering. Terms are case-insensitive literal substrings. A row
// is admitted when any distinct term matches, then ranked by total distinct
// term coverage, title coverage, recency, and immutable ID.
type decisionSearchPlan struct {
	words           []string
	textPredicate   string
	textArgs        []any
	basePredicate   string
	baseArgs        []any
	matchedTermRank string
	titleTermRank   string
	matchedRankArgs []any
	titleRankArgs   []any
}

func buildDecisionSearchPlan(query string, filter storage.DecisionFilter) decisionSearchPlan {
	plan := decisionSearchPlan{words: distinctSearchTerms(query)}
	var baseConditions []string
	appendProjectScope(&baseConditions, &plan.baseArgs, "project_id", filter.ProjectIDs)
	if filter.ProjectID != "" {
		baseConditions = append(baseConditions, "project_id = ?")
		plan.baseArgs = append(plan.baseArgs, filter.ProjectID)
	}
	if filter.DecisionType != "" {
		baseConditions = append(baseConditions, "decision_type = ?")
		plan.baseArgs = append(plan.baseArgs, filter.DecisionType)
	}
	if filter.Status != "" {
		baseConditions = append(baseConditions, "status = ?")
		plan.baseArgs = append(plan.baseArgs, filter.Status)
	}
	if filter.DesignReview {
		baseConditions = append(baseConditions, "decided_by = ? AND status IN (?, ?, ?)")
		plan.baseArgs = append(plan.baseArgs, model.DecidedByHuman, model.DecisionStatusProposed, model.DecisionStatusApproved, model.DecisionStatusImplemented)
	}
	plan.basePredicate = strings.Join(baseConditions, " AND ")
	if len(plan.words) == 0 {
		return plan
	}

	termClauses := make([]string, 0, len(plan.words))
	matchedRanks := make([]string, 0, len(plan.words))
	titleRanks := make([]string, 0, len(plan.words))
	for _, word := range plan.words {
		pattern := "%" + escapeLikePattern(word) + "%"
		termClauses = append(termClauses, "(LOWER(title) LIKE ? ESCAPE '\\' OR LOWER(description) LIKE ? ESCAPE '\\' OR LOWER(rationale) LIKE ? ESCAPE '\\')")
		plan.textArgs = append(plan.textArgs, pattern, pattern, pattern)
		matchedRanks = append(matchedRanks, "CASE WHEN LOWER(title) LIKE ? ESCAPE '\\' OR LOWER(description) LIKE ? ESCAPE '\\' OR LOWER(rationale) LIKE ? ESCAPE '\\' THEN 1 ELSE 0 END")
		plan.matchedRankArgs = append(plan.matchedRankArgs, pattern, pattern, pattern)
		titleRanks = append(titleRanks, "CASE WHEN LOWER(title) LIKE ? ESCAPE '\\' THEN 1 ELSE 0 END")
		plan.titleRankArgs = append(plan.titleRankArgs, pattern)
	}
	plan.textPredicate = "(" + strings.Join(termClauses, " OR ") + ")"
	plan.matchedTermRank = "(" + strings.Join(matchedRanks, " + ") + ")"
	plan.titleTermRank = "(" + strings.Join(titleRanks, " + ") + ")"
	return plan
}

func distinctSearchTerms(query string) []string {
	return coreknowledge.DistinctSearchTerms(query)
}

func (p decisionSearchPlan) where() (string, []any) {
	conditions := []string{p.textPredicate}
	if p.basePredicate != "" {
		conditions = append(conditions, p.basePredicate)
	}
	args := append(append([]any{}, p.textArgs...), p.baseArgs...)
	return strings.Join(conditions, " AND "), args
}

// searchDecisions returns full decision rows matching searchQuery using the
// shared decisionSearchWhere match strategy. Returns an empty slice when the
// query has no searchable terms or the decisions table is absent.
func searchDecisions(ctx context.Context, q querier, filter storage.DecisionSearchFilter) ([]model.Decision, error) {
	plan := buildDecisionSearchPlan(filter.Query, storage.DecisionFilter{ProjectID: filter.ProjectID, ProjectIDs: filter.ProjectIDs})
	if len(plan.words) == 0 {
		return []model.Decision{}, nil
	}
	where, whereArgs := plan.where()

	query := `SELECT id, project_id, title, description, decision_type, status, superseded_by, rationale, alternatives, decided_by, impact_level, confidence, created_at, updated_at
		FROM decisions
		WHERE ` + where + " ORDER BY " + plan.matchedTermRank + " DESC, " + plan.titleTermRank + " DESC, created_at DESC, id DESC"
	args := append([]any{}, whereArgs...)
	args = append(args, plan.matchedRankArgs...)
	args = append(args, plan.titleRankArgs...)

	query, args = sqlpaging.Append(query, args, filter.Limit, filter.Offset)

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		if isNoSuchTableError(err) {
			return []model.Decision{}, nil
		}
		return nil, fmt.Errorf("searching decisions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var decisions []model.Decision
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning decision: %w", err)
		}
		decisions = append(decisions, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating decision search rows: %w", err)
	}

	if decisions == nil {
		decisions = []model.Decision{}
	}

	return decisions, nil
}

// scanDecision scans a decision row from either *sql.Row or *sql.Rows.
func scanDecision(s scanner) (model.Decision, error) {
	var d model.Decision
	var createdAt, updatedAt string
	var alternativesJSON string

	err := s.Scan(&d.ID, &d.ProjectID, &d.Title, &d.Description, &d.DecisionType, &d.Status, &d.SupersededBy,
		&d.Rationale, &alternativesJSON, &d.DecidedBy, &d.ImpactLevel, &d.Confidence, &createdAt, &updatedAt)
	if err != nil {
		return model.Decision{}, err
	}

	d.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.Decision{}, fmt.Errorf("parsing created_at: %w", err)
	}
	d.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return model.Decision{}, fmt.Errorf("parsing updated_at: %w", err)
	}

	if err := json.Unmarshal([]byte(alternativesJSON), &d.Alternatives); err != nil {
		return model.Decision{}, fmt.Errorf("parsing alternatives: %w", err)
	}

	return d, nil
}

func (s *SQLiteStore) ListDecisions(ctx context.Context, filter storage.DecisionFilter) ([]model.Decision, error) {
	return listDecisions(ctx, s.db, filter)
}

func (s *SQLiteStore) GetDecision(ctx context.Context, id string) (*model.Decision, error) {
	return getDecision(ctx, s.db, id)
}

func (s *SQLiteStore) CreateDecision(ctx context.Context, p model.CreateDecision) (*model.Decision, error) {
	return createExported(s, "decisions", func(v *model.Decision) string { return v.ID }, func() (*model.Decision, error) {
		return createDecision(ctx, s.db, p)
	})
}

func (s *SQLiteStore) SearchDecisions(ctx context.Context, filter storage.DecisionSearchFilter) ([]model.Decision, error) {
	return searchDecisions(ctx, s.db, filter)
}

func (t *txStore) ListDecisions(ctx context.Context, filter storage.DecisionFilter) ([]model.Decision, error) {
	return listDecisions(ctx, t.tx, filter)
}

func (t *txStore) GetDecision(ctx context.Context, id string) (*model.Decision, error) {
	return getDecision(ctx, t.tx, id)
}

func (t *txStore) CreateDecision(ctx context.Context, p model.CreateDecision) (*model.Decision, error) {
	return createExported(t, "decisions", func(v *model.Decision) string { return v.ID }, func() (*model.Decision, error) {
		return createDecision(ctx, t.tx, p)
	})
}

func (t *txStore) SearchDecisions(ctx context.Context, filter storage.DecisionSearchFilter) ([]model.Decision, error) {
	return searchDecisions(ctx, t.tx, filter)
}
