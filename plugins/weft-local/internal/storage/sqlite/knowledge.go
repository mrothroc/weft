package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	coreknowledge "wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/core/sqlpaging"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// createRelationship inserts a new knowledge relationship.
func createRelationship(ctx context.Context, q querier, p model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating relationship: %w", err)
	}
	now := formatTime(time.Now())

	_, err = q.ExecContext(ctx,
		`INSERT INTO knowledge_relationships (id, source_id, source_type, target_id, target_type, relation_type, description, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, p.SourceID, p.SourceType, p.TargetID, p.TargetType, p.RelationType, p.Description, now,
	)
	if err != nil {
		return nil, fmt.Errorf("creating relationship: %w", err)
	}

	return getRelationship(ctx, q, id)
}

type decisionSupersessionResult struct {
	relationship        *model.KnowledgeRelationship
	target              *model.Decision
	relationshipCreated bool
	targetChanged       bool
}

// supersedeDecision atomically retires a decision and creates its navigation
// edge. The target decision is the authoritative citation view; the
// relationship is its graph projection. Callers must execute this helper in a
// transaction so neither representation can commit alone.
func supersedeDecision(ctx context.Context, q querier, p model.CreateRelationship) (*decisionSupersessionResult, error) {
	if p.SourceType != "decision" || p.TargetType != "decision" {
		return nil, fmt.Errorf("supersedes requires decision source_type and target_type: %w", model.ErrInvalid)
	}
	if p.SourceID == p.TargetID {
		return nil, fmt.Errorf("decision %s cannot supersede itself: %w", p.SourceID, model.ErrInvalid)
	}

	source, err := getDecision(ctx, q, p.SourceID)
	if err != nil {
		return nil, fmt.Errorf("supersession source: %w", err)
	}
	target, err := getDecision(ctx, q, p.TargetID)
	if err != nil {
		return nil, fmt.Errorf("supersession target: %w", err)
	}

	incoming, err := incomingDecisionSupersedes(ctx, q, p.TargetID)
	if err != nil {
		return nil, err
	}
	if len(incoming) > 1 {
		return nil, fmt.Errorf("decision %s has multiple existing supersedes relationships; audited reconciliation required: %w", p.TargetID, model.ErrConflict)
	}

	var existing *model.KnowledgeRelationship
	if len(incoming) == 1 {
		existing = &incoming[0]
		if existing.SourceID != p.SourceID {
			return nil, fmt.Errorf("decision %s is already superseded by %s: %w", p.TargetID, existing.SourceID, model.ErrConflict)
		}
	}

	if target.SupersededBy != "" && target.SupersededBy != p.SourceID {
		return nil, fmt.Errorf("decision %s is already superseded by %s: %w", p.TargetID, target.SupersededBy, model.ErrConflict)
	}
	knownRetry := existing != nil || target.SupersededBy == p.SourceID
	if (source.Status == model.DecisionStatusSuperseded || source.SupersededBy != "") && !knownRetry {
		return nil, fmt.Errorf("superseded decision %s cannot supersede another decision: %w", p.SourceID, model.ErrConflict)
	}
	if target.Status == model.DecisionStatusSuperseded && target.SupersededBy == "" && existing == nil {
		return nil, fmt.Errorf("decision %s is superseded without an unambiguous replacement; audited reconciliation required: %w", p.TargetID, model.ErrConflict)
	}

	result := &decisionSupersessionResult{relationship: existing, target: target}
	newSupersededBy := p.SourceID
	statusChanged := target.Status != model.DecisionStatusSuperseded
	pointerChanged := target.SupersededBy != newSupersededBy
	if statusChanged || pointerChanged {
		now := time.Now()
		if _, err := q.ExecContext(ctx,
			`UPDATE decisions SET status = ?, superseded_by = ?, updated_at = ? WHERE id = ?`,
			model.DecisionStatusSuperseded, newSupersededBy, formatTime(now), target.ID,
		); err != nil {
			return nil, fmt.Errorf("marking decision %s superseded: %w", target.ID, err)
		}
		if statusChanged {
			if err := insertDecisionHistory(ctx, q, target.ID, "status", target.Status, model.DecisionStatusSuperseded, source.DecidedBy, now); err != nil {
				return nil, err
			}
		}
		if pointerChanged {
			if err := insertDecisionHistory(ctx, q, target.ID, "superseded_by", target.SupersededBy, newSupersededBy, source.DecidedBy, now); err != nil {
				return nil, err
			}
		}
		result.target, err = getDecision(ctx, q, target.ID)
		if err != nil {
			return nil, fmt.Errorf("reading marked decision %s: %w", target.ID, err)
		}
		result.targetChanged = true
	}

	if existing == nil {
		result.relationship, err = createRelationship(ctx, q, p)
		if err != nil {
			return nil, err
		}
		result.relationshipCreated = true
	}
	return result, nil
}

func incomingDecisionSupersedes(ctx context.Context, q querier, targetID string) ([]model.KnowledgeRelationship, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, source_id, source_type, target_id, target_type, relation_type, description, created_at
		 FROM knowledge_relationships
		 WHERE target_id = ? AND target_type = 'decision' AND relation_type = 'supersedes'
		 ORDER BY created_at DESC, id DESC`, targetID)
	if err != nil {
		return nil, fmt.Errorf("listing supersedes relationships for decision %s: %w", targetID, err)
	}
	defer func() { _ = rows.Close() }()

	var relationships []model.KnowledgeRelationship
	for rows.Next() {
		relationship, err := scanRelationship(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning supersedes relationship for decision %s: %w", targetID, err)
		}
		relationships = append(relationships, relationship)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating supersedes relationships for decision %s: %w", targetID, err)
	}
	return relationships, nil
}

func insertDecisionHistory(ctx context.Context, q querier, decisionID, field, oldValue, newValue, changedBy string, changedAt time.Time) error {
	id, err := model.GenerateID()
	if err != nil {
		return fmt.Errorf("creating %s history for decision %s: %w", field, decisionID, err)
	}
	if _, err := q.ExecContext(ctx,
		`INSERT INTO knowledge_history (id, decision_id, field_changed, old_value, new_value, changed_by, changed_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, decisionID, field, oldValue, newValue, changedBy, formatTime(changedAt),
	); err != nil {
		return fmt.Errorf("creating %s history for decision %s: %w", field, decisionID, err)
	}
	return nil
}

// getRelationship retrieves a single knowledge relationship by ID.
func getRelationship(ctx context.Context, q querier, id string) (*model.KnowledgeRelationship, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, source_id, source_type, target_id, target_type, relation_type, description, created_at
		 FROM knowledge_relationships WHERE id = ?`, id,
	)
	r, err := scanRelationship(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("relationship %s: %w", id, model.ErrNotFound)
		}
		return nil, fmt.Errorf("getting relationship %s: %w", id, err)
	}
	return &r, nil
}

// listRelationships returns relationships matching the given filter.
func listRelationships(ctx context.Context, q querier, filter storage.KnowledgeRelFilter) ([]model.KnowledgeRelationship, error) {
	query := `SELECT id, source_id, source_type, target_id, target_type, relation_type, description, created_at
		FROM knowledge_relationships`
	var args []any
	var conditions []string

	if filter.SourceID != "" {
		conditions = append(conditions, "source_id = ?")
		args = append(args, filter.SourceID)
	}
	if filter.TargetID != "" {
		conditions = append(conditions, "target_id = ?")
		args = append(args, filter.TargetID)
	}
	if filter.RelationType != "" {
		conditions = append(conditions, "relation_type = ?")
		args = append(args, filter.RelationType)
	}

	return finishListOrdered(ctx, q, query, conditions, args,
		" ORDER BY created_at DESC, id DESC", filter.Limit, filter.Offset,
		labels("relationship"), scanRelationship)
}

// searchKnowledge searches the decisions table using LIKE for title, description, rationale.
// Public search returns an empty result for a missing table. Review evidence requires the table.
func searchKnowledge(ctx context.Context, q querier, query string, filter storage.DecisionFilter) (*model.SearchResult, error) {
	plan := buildDecisionSearchPlan(query, filter)
	corpusSize, totalCount, err := countDecisionSearchCorpus(ctx, q, plan)
	if err != nil {
		if !filter.DesignReview && isNoSuchTableError(err) {
			return emptyKnowledgeSearchResult(query), nil
		}
		return nil, fmt.Errorf("counting knowledge search corpus: %w", err)
	}
	if len(plan.words) == 0 || totalCount == 0 {
		return &model.SearchResult{
			Items:      []model.SearchItem{},
			TotalCount: totalCount,
			CorpusSize: corpusSize,
			Query:      query,
			Message:    coreknowledge.SearchResultMessage(totalCount, corpusSize),
		}, nil
	}

	whereClause, whereArgs := plan.where()
	sqlQuery := `SELECT id, title, description, rationale FROM decisions WHERE ` + whereClause +
		" ORDER BY " + plan.matchedTermRank + " DESC, " + plan.titleTermRank + " DESC, created_at DESC, id DESC"
	selectArgs := append([]any{}, whereArgs...)
	selectArgs = append(selectArgs, plan.matchedRankArgs...)
	selectArgs = append(selectArgs, plan.titleRankArgs...)
	sqlQuery, selectArgs = sqlpaging.Append(sqlQuery, selectArgs, filter.Limit, filter.Offset)

	rows, err := q.QueryContext(ctx, sqlQuery, selectArgs...)
	if err != nil {
		if !filter.DesignReview && isNoSuchTableError(err) {
			return emptyKnowledgeSearchResult(query), nil
		}
		return nil, fmt.Errorf("searching knowledge: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var items []model.SearchItem
	for rows.Next() {
		var id, title, description, rationale string
		if err := rows.Scan(&id, &title, &description, &rationale); err != nil {
			return nil, fmt.Errorf("scanning knowledge row: %w", err)
		}

		matchedOn, snippet := selectSnippet(plan.words, title, description, rationale)

		items = append(items, model.SearchItem{
			ID:        id,
			Type:      "decision",
			Title:     title,
			Rationale: rationale,
			Snippet:   snippet,
			Score:     decisionSearchScore(plan.words, title, description, rationale),
			MatchedOn: matchedOn,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating knowledge search rows: %w", err)
	}
	if items == nil {
		items = []model.SearchItem{}
	}

	return &model.SearchResult{
		Items:      items,
		TotalCount: totalCount,
		CorpusSize: corpusSize,
		Query:      query,
		Message:    coreknowledge.SearchResultMessage(totalCount, corpusSize),
	}, nil
}

func countDecisionSearchCorpus(ctx context.Context, q querier, plan decisionSearchPlan) (corpusSize, totalCount int, err error) {
	if len(plan.words) == 0 {
		query := "SELECT COUNT(*) FROM decisions"
		if plan.basePredicate != "" {
			query += " WHERE " + plan.basePredicate
		}
		err = q.QueryRowContext(ctx, query, plan.baseArgs...).Scan(&corpusSize)
		return corpusSize, 0, err
	}

	query := "SELECT COUNT(*), COALESCE(SUM(CASE WHEN " + plan.textPredicate + " THEN 1 ELSE 0 END), 0) FROM decisions"
	args := append([]any{}, plan.textArgs...)
	if plan.basePredicate != "" {
		query += " WHERE " + plan.basePredicate
		args = append(args, plan.baseArgs...)
	}
	err = q.QueryRowContext(ctx, query, args...).Scan(&corpusSize, &totalCount)
	return corpusSize, totalCount, err
}

func emptyKnowledgeSearchResult(query string) *model.SearchResult {
	return &model.SearchResult{
		Items:      []model.SearchItem{},
		TotalCount: 0,
		CorpusSize: 0,
		Query:      query,
		Message:    coreknowledge.SearchResultMessage(0, 0),
	}
}

func decisionSearchScore(words []string, title, description, rationale string) float64 {
	return coreknowledge.SearchScore(words, title, description+"\n"+rationale)
}

func selectSnippet(words []string, title, description, rationale string) (matchedOn, snippet string) {
	lowerWords := make([]string, len(words))
	for i, word := range words {
		lowerWords[i] = strings.ToLower(word)
	}

	fields := []struct {
		name      string
		text      string
		lowerText string
	}{
		{name: "title", text: title, lowerText: strings.ToLower(title)},
		{name: "description", text: description, lowerText: strings.ToLower(description)},
		{name: "rationale", text: rationale, lowerText: strings.ToLower(rationale)},
	}

	matchedOn = fields[0].name
	bestText := fields[0].text
	bestLowerText := fields[0].lowerText
	bestCount := -1
	for _, field := range fields {
		count := matchingTermCount(lowerWords, field.lowerText)
		if count > bestCount {
			matchedOn = field.name
			bestText = field.text
			bestLowerText = field.lowerText
			bestCount = count
		}
	}

	return matchedOn, snippetWindow(lowerWords, bestText, bestLowerText)
}

func matchingTermCount(lowerWords []string, lowerText string) int {
	count := 0
	for _, word := range lowerWords {
		if strings.Contains(lowerText, word) {
			count++
		}
	}
	return count
}

// snippetWindow slices in rune space so UTF-8 snippets stay valid after anchoring.
func snippetWindow(lowerWords []string, text, lowerText string) string {
	const (
		maxSnippetRunes = 200
		leadingContext  = 40
	)

	// A string's byte length is an upper bound on its rune count, so when the raw
	// text already fits the window there is nothing to anchor and we skip the
	// []rune allocation entirely.
	if len(text) <= maxSnippetRunes {
		return text
	}
	runes := []rune(text)
	if len(runes) <= maxSnippetRunes {
		return text
	}

	lowerRunes := []rune(lowerText)
	firstMatch := earliestTermIndex(lowerWords, lowerRunes)
	if firstMatch < 0 {
		firstMatch = 0
	}
	start := firstMatch - leadingContext
	if start < 0 {
		start = 0
	}
	end := start + maxSnippetRunes
	if end > len(runes) {
		end = len(runes)
		start = end - maxSnippetRunes
		if start < 0 {
			start = 0
		}
	}

	snippet := string(runes[start:end])
	if start > 0 {
		snippet = "..." + snippet
	}
	if end < len(runes) {
		snippet += "..."
	}
	return snippet
}

// earliestTermIndex returns a rune offset matching the rune-indexed snippet window.
func earliestTermIndex(lowerWords []string, lowerRunes []rune) int {
	firstMatch := -1
	for _, word := range lowerWords {
		index := runeIndex(lowerRunes, []rune(word))
		if index >= 0 && (firstMatch < 0 || index < firstMatch) {
			firstMatch = index
		}
	}
	return firstMatch
}

func runeIndex(s, sub []rune) int {
	if len(sub) == 0 {
		return 0
	}
	if len(sub) > len(s) {
		return -1
	}
	for i := 0; i <= len(s)-len(sub); i++ {
		match := true
		for j := range sub {
			if s[i+j] != sub[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

// getKnowledgeContext finds relationships involving the given entity.
func getKnowledgeContext(ctx context.Context, q querier, entityID, entityType string) (*model.ContextResult, error) {
	// Find all relationships where this entity is source or target.
	rels, err := listRelationships(ctx, q, storage.KnowledgeRelFilter{SourceID: entityID})
	if err != nil {
		return nil, fmt.Errorf("getting source relationships: %w", err)
	}
	targetRels, err := listRelationships(ctx, q, storage.KnowledgeRelFilter{TargetID: entityID})
	if err != nil {
		return nil, fmt.Errorf("getting target relationships: %w", err)
	}
	rels = append(rels, targetRels...)

	return &model.ContextResult{
		Topic:         entityID,
		Items:         []model.ContextItem{},
		Relationships: rels,
	}, nil
}

// listDecisionHistory returns history entries for a given decision.
func listDecisionHistory(ctx context.Context, q querier, filter storage.HistoryFilter) ([]model.HistoryEntry, error) {
	// Newest first. rowid (monotonic insertion order) is a deterministic
	// secondary key so history rows sharing the same changed_at instant still
	// order stably; the fixed-width timestamp format keeps the primary key sound
	// for distinct instants.
	sqlQuery := `SELECT id, decision_id, field_changed, old_value, new_value, changed_by, changed_at
		FROM knowledge_history WHERE decision_id = ? ORDER BY changed_at DESC, rowid DESC`
	var args []any
	args = append(args, filter.DecisionID)

	sqlQuery, args = sqlpaging.Append(sqlQuery, args, filter.Limit, filter.Offset)

	rows, err := q.QueryContext(ctx, sqlQuery, args...)
	if err != nil {
		return nil, fmt.Errorf("listing decision history: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var entries []model.HistoryEntry
	for rows.Next() {
		e, err := scanHistoryEntry(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning history entry: %w", err)
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating history rows: %w", err)
	}
	if entries == nil {
		entries = []model.HistoryEntry{}
	}
	return entries, nil
}

// scanRelationship scans a knowledge relationship row.
func scanRelationship(s scanner) (model.KnowledgeRelationship, error) {
	var r model.KnowledgeRelationship
	var createdAt string

	err := s.Scan(&r.ID, &r.SourceID, &r.SourceType, &r.TargetID, &r.TargetType,
		&r.RelationType, &r.Description, &createdAt)
	if err != nil {
		return model.KnowledgeRelationship{}, err
	}

	r.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.KnowledgeRelationship{}, fmt.Errorf("parsing created_at: %w", err)
	}
	return r, nil
}

// scanHistoryEntry scans a knowledge history row.
func scanHistoryEntry(s scanner) (model.HistoryEntry, error) {
	var e model.HistoryEntry
	var changedAt string

	err := s.Scan(&e.ID, &e.DecisionID, &e.FieldChanged, &e.OldValue, &e.NewValue,
		&e.ChangedBy, &changedAt)
	if err != nil {
		return model.HistoryEntry{}, err
	}

	e.ChangedAt, err = time.Parse(time.RFC3339Nano, changedAt)
	if err != nil {
		return model.HistoryEntry{}, fmt.Errorf("parsing changed_at: %w", err)
	}
	return e, nil
}

func (s *SQLiteStore) CreateRelationship(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	if p.RelationType == model.RelationTypeSupersedes {
		return s.SupersedeDecision(ctx, p)
	}
	return createExported(s, "knowledge_relationships", func(v *model.KnowledgeRelationship) string { return v.ID }, func() (*model.KnowledgeRelationship, error) {
		return createRelationship(ctx, s.db, p)
	})
}

func (s *SQLiteStore) SupersedeDecision(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	var relationship *model.KnowledgeRelationship
	err := s.WithTx(ctx, func(tx storage.Store) error {
		var err error
		relationship, err = tx.SupersedeDecision(ctx, p)
		return err
	})
	if err != nil {
		return nil, err
	}
	return relationship, nil
}

func (s *SQLiteStore) ListRelationships(ctx context.Context, filter storage.KnowledgeRelFilter) ([]model.KnowledgeRelationship, error) {
	return listRelationships(ctx, s.db, filter)
}

func (s *SQLiteStore) SearchKnowledge(ctx context.Context, query string, filter storage.DecisionFilter) (*model.SearchResult, error) {
	return searchKnowledge(ctx, s.db, query, filter)
}

func (s *SQLiteStore) GetKnowledgeContext(ctx context.Context, entityID, entityType string) (*model.ContextResult, error) {
	return getKnowledgeContext(ctx, s.db, entityID, entityType)
}

func (s *SQLiteStore) ListDecisionHistory(ctx context.Context, filter storage.HistoryFilter) ([]model.HistoryEntry, error) {
	return listDecisionHistory(ctx, s.db, filter)
}

func (t *txStore) CreateRelationship(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	if p.RelationType == model.RelationTypeSupersedes {
		return t.SupersedeDecision(ctx, p)
	}
	return createExported(t, "knowledge_relationships", func(v *model.KnowledgeRelationship) string { return v.ID }, func() (*model.KnowledgeRelationship, error) {
		return createRelationship(ctx, t.tx, p)
	})
}

func (t *txStore) SupersedeDecision(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	result, err := supersedeDecision(ctx, t.tx, p)
	if err != nil {
		return nil, err
	}
	if result.targetChanged {
		t.maybeExport("decisions", result.target.ID, result.target)
	}
	if result.relationshipCreated {
		t.maybeExport("knowledge_relationships", result.relationship.ID, result.relationship)
	}
	return result.relationship, nil
}

func (t *txStore) ListRelationships(ctx context.Context, filter storage.KnowledgeRelFilter) ([]model.KnowledgeRelationship, error) {
	return listRelationships(ctx, t.tx, filter)
}

func (t *txStore) SearchKnowledge(ctx context.Context, query string, filter storage.DecisionFilter) (*model.SearchResult, error) {
	return searchKnowledge(ctx, t.tx, query, filter)
}

func (t *txStore) GetKnowledgeContext(ctx context.Context, entityID, entityType string) (*model.ContextResult, error) {
	return getKnowledgeContext(ctx, t.tx, entityID, entityType)
}

func (t *txStore) ListDecisionHistory(ctx context.Context, filter storage.HistoryFilter) ([]model.HistoryEntry, error) {
	return listDecisionHistory(ctx, t.tx, filter)
}
