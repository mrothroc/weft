package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestCreateRelationshipSupersedesDecisionAtomically(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "direct supersession"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	target, err := store.CreateDecision(ctx, model.CreateDecision{
		ProjectID: project.ID, Title: "old answer", Description: "body must survive",
		Rationale: "rationale must survive", Alternatives: []string{"alternative"}, DecidedBy: model.DecidedByAgent,
	})
	if err != nil {
		t.Fatalf("create target: %v", err)
	}
	replacement, err := store.CreateDecision(ctx, model.CreateDecision{
		ProjectID: project.ID, Title: "new answer", DecidedBy: model.DecidedByHuman,
	})
	if err != nil {
		t.Fatalf("create replacement: %v", err)
	}

	if _, err := store.CreateRelationship(ctx, supersession(replacement.ID, target.ID)); err != nil {
		t.Fatalf("CreateRelationship supersedes: %v", err)
	}
	got, err := store.GetDecision(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetDecision: %v", err)
	}
	if got.Status != model.DecisionStatusSuperseded || got.SupersededBy != replacement.ID {
		t.Errorf("target retirement = status %q superseded_by %q, want superseded/%q", got.Status, got.SupersededBy, replacement.ID)
	}
	if got.Description != target.Description || got.Rationale != target.Rationale || len(got.Alternatives) != 1 {
		t.Errorf("target body was not retained: %#v", got)
	}

	history, err := store.ListDecisionHistory(ctx, storage.HistoryFilter{DecisionID: target.ID})
	if err != nil {
		t.Fatalf("ListDecisionHistory: %v", err)
	}
	if len(history) != 2 {
		t.Fatalf("history count = %d, want status + superseded_by entries: %#v", len(history), history)
	}
	fields := map[string]model.HistoryEntry{}
	for _, entry := range history {
		fields[entry.FieldChanged] = entry
		if entry.ChangedBy != replacement.DecidedBy {
			t.Errorf("history changed_by = %q, want replacement author %q", entry.ChangedBy, replacement.DecidedBy)
		}
		var raw string
		if err := store.db.QueryRow(`SELECT changed_at FROM knowledge_history WHERE id = ?`, entry.ID).Scan(&raw); err != nil {
			t.Fatalf("read raw history timestamp: %v", err)
		}
		if entry.ChangedAt.Format(timefmt.RFC3339FixedNano) != raw {
			t.Errorf("history timestamp = %q, want fixed-width %q", raw, entry.ChangedAt.Format(timefmt.RFC3339FixedNano))
		}
	}
	if fields["status"].NewValue != model.DecisionStatusSuperseded {
		t.Errorf("status history = %#v", fields["status"])
	}
	if fields["superseded_by"].NewValue != replacement.ID {
		t.Errorf("superseded_by history = %#v", fields["superseded_by"])
	}

	filtered, err := store.SearchKnowledge(ctx, "answer", storage.DecisionFilter{
		ProjectID: project.ID, Status: model.DecisionStatusSuperseded, Limit: 10,
	})
	if err != nil {
		t.Fatalf("SearchKnowledge superseded: %v", err)
	}
	if len(filtered.Items) != 1 || filtered.Items[0].ID != target.ID {
		t.Errorf("superseded search = %#v, want target %s", filtered.Items, target.ID)
	}
}

func TestSupersessionRollsBackMarkWhenRelationshipInsertFails(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "rollback supersession"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	target, err := store.CreateDecision(ctx, model.CreateDecision{ProjectID: project.ID, Title: "target"})
	if err != nil {
		t.Fatalf("create target: %v", err)
	}
	replacement, err := store.CreateDecision(ctx, model.CreateDecision{ProjectID: project.ID, Title: "replacement"})
	if err != nil {
		t.Fatalf("create replacement: %v", err)
	}
	if _, err := store.db.Exec(`CREATE TRIGGER reject_supersedes BEFORE INSERT ON knowledge_relationships
		WHEN NEW.relation_type = 'supersedes' BEGIN SELECT RAISE(FAIL, 'injected edge failure'); END`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}

	if _, err := store.SupersedeDecision(ctx, supersession(replacement.ID, target.ID)); err == nil || !strings.Contains(err.Error(), "injected edge failure") {
		t.Fatalf("SupersedeDecision error = %v, want injected edge failure", err)
	}
	got, err := store.GetDecision(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetDecision: %v", err)
	}
	if got.Status == model.DecisionStatusSuperseded || got.SupersededBy != "" {
		t.Errorf("failed transaction left retirement state: %#v", got)
	}
	history, err := store.ListDecisionHistory(ctx, storage.HistoryFilter{DecisionID: target.ID})
	if err != nil {
		t.Fatalf("ListDecisionHistory: %v", err)
	}
	if len(history) != 0 {
		t.Errorf("failed transaction left history: %#v", history)
	}
}

func TestSupersedeDecisionRejectsNonDecisionEndpoints(t *testing.T) {
	store := newTestStore(t)
	_, err := store.CreateRelationship(context.Background(), model.CreateRelationship{
		SourceID: "a", SourceType: "task", TargetID: "b", TargetType: "task", RelationType: model.RelationTypeSupersedes,
	})
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("CreateRelationship error = %v, want ErrInvalid", err)
	}
}

func TestSupersedeDecisionRepairsLegacyEdgeWithoutDuplicateHistory(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "legacy repair"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	target, err := store.CreateDecision(ctx, model.CreateDecision{ProjectID: project.ID, Title: "legacy target"})
	if err != nil {
		t.Fatalf("create target: %v", err)
	}
	replacement, err := store.CreateDecision(ctx, model.CreateDecision{ProjectID: project.ID, Title: "legacy replacement"})
	if err != nil {
		t.Fatalf("create replacement: %v", err)
	}
	legacy, err := createRelationship(ctx, store.db, supersession(replacement.ID, target.ID))
	if err != nil {
		t.Fatalf("seed inert relationship: %v", err)
	}

	repaired, err := store.SupersedeDecision(ctx, supersession(replacement.ID, target.ID))
	if err != nil {
		t.Fatalf("repair supersession: %v", err)
	}
	if repaired.ID != legacy.ID {
		t.Errorf("repair relationship ID = %q, want existing %q", repaired.ID, legacy.ID)
	}
	got, err := store.GetDecision(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetDecision: %v", err)
	}
	if got.Status != model.DecisionStatusSuperseded || got.SupersededBy != replacement.ID {
		t.Errorf("repaired target = %#v", got)
	}
	history, err := store.ListDecisionHistory(ctx, storage.HistoryFilter{DecisionID: target.ID})
	if err != nil {
		t.Fatalf("ListDecisionHistory: %v", err)
	}
	if len(history) != 2 {
		t.Errorf("repair history count = %d, want 2", len(history))
	}

	if _, err := store.SupersedeDecision(ctx, supersession(replacement.ID, target.ID)); err != nil {
		t.Fatalf("idempotent retry: %v", err)
	}
	historyAfterRetry, err := store.ListDecisionHistory(ctx, storage.HistoryFilter{DecisionID: target.ID})
	if err != nil {
		t.Fatalf("ListDecisionHistory after retry: %v", err)
	}
	if len(historyAfterRetry) != len(history) {
		t.Errorf("retry history count = %d, want unchanged %d", len(historyAfterRetry), len(history))
	}
}

func supersession(sourceID, targetID string) model.CreateRelationship {
	return model.CreateRelationship{
		SourceID: sourceID, SourceType: "decision", TargetID: targetID, TargetType: "decision",
		RelationType: model.RelationTypeSupersedes,
	}
}
