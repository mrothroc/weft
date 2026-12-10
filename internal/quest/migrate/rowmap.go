package migrate

import (
	"database/sql"

	"wefthq.dev/weft/internal/quest"
)

// The row*Map helpers render a source row as a JSON-friendly map for the orphan
// report, mapping SQL NULL to a JSON null (nil) rather than a zero value so the
// report faithfully reflects the source.

func nullStr(ns sql.NullString) any {
	if !ns.Valid {
		return nil
	}
	return ns.String
}

func nullInt(ni sql.NullInt64) any {
	if !ni.Valid {
		return nil
	}
	return ni.Int64
}

func questRowMap(q quest.QuestRow) map[string]any {
	return map[string]any{
		"id":              q.ID,
		"workstream":      q.Workstream,
		"name":            q.Name,
		"description":     q.Description,
		"status":          q.Status,
		"token_budget":    q.TokenBudget,
		"tokens_used":     q.TokensUsed,
		"parent_quest_id": nullStr(q.ParentQuestID),
		"stack_position":  nullInt(q.StackPosition),
		"summary":         q.Summary,
		"stowed_at":       nullStr(q.StowedAt),
		"archived_at":     nullStr(q.ArchivedAt),
		"created_at":      q.CreatedAt,
		"updated_at":      q.UpdatedAt,
		"completed_at":    nullStr(q.CompletedAt),
	}
}

func strandRowMap(s quest.StrandRow) map[string]any {
	return map[string]any{
		"id":               s.ID,
		"quest_id":         s.QuestID,
		"name":             s.Name,
		"description":      s.Description,
		"status":           s.Status,
		"token_budget":     s.TokenBudget,
		"tokens_used":      s.TokensUsed,
		"parent_strand_id": nullStr(s.ParentStrandID),
		"created_at":       s.CreatedAt,
		"updated_at":       s.UpdatedAt,
		"completed_at":     nullStr(s.CompletedAt),
		"archived_at":      nullStr(s.ArchivedAt),
	}
}

func journalRowMap(j quest.JournalRow) map[string]any {
	return map[string]any{
		"id":           j.ID,
		"quest_id":     j.QuestID,
		"strand_id":    nullStr(j.StrandID),
		"event_type":   j.EventType,
		"payload_json": j.PayloadJSON,
		"created_at":   j.CreatedAt,
	}
}

// The *Refs helpers surface the FK targets a row points at, so a reader of the
// report can immediately see which parent id was missing.

func questRefs(q quest.QuestRow) map[string]string {
	if !q.ParentQuestID.Valid {
		return nil
	}
	return map[string]string{"parent_quest_id": q.ParentQuestID.String}
}

func strandRefs(s quest.StrandRow) map[string]string {
	refs := map[string]string{"quest_id": s.QuestID}
	if s.ParentStrandID.Valid {
		refs["parent_strand_id"] = s.ParentStrandID.String
	}
	return refs
}

func journalRefs(j quest.JournalRow) map[string]string {
	refs := map[string]string{"quest_id": j.QuestID}
	if j.StrandID.Valid {
		refs["strand_id"] = j.StrandID.String
	}
	return refs
}
