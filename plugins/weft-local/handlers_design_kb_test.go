package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestDesignReviewChecksLocalKnowledge(t *testing.T) {
	p := testPlugin(t)
	ctx := t.Context()
	taskID := createTaskForDesignReviewFindings(t, p, ctx)
	task, err := p.services.entity.Tasks.Get(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	other, err := p.store.CreateProject(ctx, model.CreateProject{Name: "Other design scope"})
	if err != nil {
		t.Fatal(err)
	}
	for _, excluded := range []model.CreateDecision{
		{ProjectID: other.ID, DecidedBy: "human", Status: "approved"},
		{ProjectID: task.ProjectID, DecidedBy: "human", Status: "rejected"},
		{ProjectID: task.ProjectID, DecidedBy: "human", Status: "superseded"},
		{ProjectID: task.ProjectID, DecidedBy: "agent", Status: "approved"},
	} {
		excluded.Title = "Quarterly Archive Retention"
		excluded.Rationale = "Retrievable review findings must be retained for 90 days."
		if _, err := p.store.CreateDecision(ctx, excluded); err != nil {
			t.Fatal(err)
		}
	}
	design := seedDesignForReviewFindings(t, p, ctx, taskID, approvedDesignReviewContent(t))
	params := map[string]any{"action": "review", "design_id": design.ID}
	if control := reviewDesignForFindings(t, p, ctx, params); control.Status != model.ReviewVerdictStructuralPreconditionPassed {
		t.Fatalf("out-of-scope decisions affected review: %+v", control)
	}
	decision, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
		"action": "decide", "project_id": task.ProjectID, "title": "Quarterly Archive Retention",
		"rationale": "Retrievable review findings must be retained for 90 days.", "decided_by": "human",
	}))
	if err != nil {
		t.Fatal(err)
	}
	var stored model.Decision
	if err := json.Unmarshal(decision, &stored); err != nil || stored.ID == "" {
		t.Fatalf("decision seed = %s, %v", decision, err)
	}
	review := reviewDesignForFindings(t, p, ctx, params)
	if review.Status != model.ReviewVerdictNeedsRevision {
		t.Fatalf("unaddressed local decision: status = %q, want needs_revision", review.Status)
	}
	for _, finding := range review.Findings {
		if finding.Category == "Constraint Coverage" && finding.Severity == "MEDIUM" && strings.Contains(finding.Message, stored.ID) {
			return
		}
	}
	t.Fatalf("missing finding for decision %s: %+v", stored.ID, review.Findings)
}

type unavailableDesignKnowledge struct{ storage.Store }

func (unavailableDesignKnowledge) SearchKnowledge(context.Context, string, storage.DecisionFilter) (*model.SearchResult, error) {
	return nil, errors.New("decision lookup failed")
}

func TestDesignReviewSurfacesKnowledgeFailure(t *testing.T) {
	p := testPlugin(t)
	ctx := t.Context()
	taskID := createTaskForDesignReviewFindings(t, p, ctx)
	seedDesignForReviewFindings(t, p, ctx, taskID, approvedDesignReviewContent(t))
	p.services.knowledge.Knowledge = service.NewKnowledgeService(unavailableDesignKnowledge{p.store})

	raw, err := p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{"action": "review", "task_id": taskID}))
	if err != nil {
		t.Fatal(err)
	}
	var review struct {
		Status      string `json:"status"`
		Unevaluated []struct {
			Name   string `json:"name"`
			Reason string `json:"reason"`
		} `json:"unevaluated"`
	}
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	if review.Status != "unable_to_evaluate" {
		t.Fatalf("KB outage: status = %q, want unable_to_evaluate", review.Status)
	}
	for _, dimension := range review.Unevaluated {
		if dimension.Name == "Constraint Coverage" && dimension.Reason == "KB decision search unavailable" {
			return
		}
	}
	t.Fatalf("missing unavailable coverage diagnosis: %s", raw)
}
