package entityservice

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// newTestProviderWithAudit wires the core SDLC and Audit/Result adapters
// on a fresh SQLite store.
func newTestProviderWithAudit(t *testing.T) (*Provider, *pluginsqlite.SQLiteStore) {
	t.Helper()
	tmp := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmp, "test.db"), tmp, false)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	provider := NewProvider(Services{
		Projects:      service.NewProjectService(store),
		Tasks:         service.NewTaskService(service.DepsFromFullStore(store)),
		Designs:       service.NewDesignService(store, service.WithTaskStore(store)),
		ReviewResults: service.NewReviewResultService(store),
		Decisions:     service.NewDecisionService(store),
	})
	return provider, store
}

func seedTaskForDesign(t *testing.T, p *Provider, store *pluginsqlite.SQLiteStore) entity.Ref {
	t.Helper()
	ctx := context.Background()
	pid := seedProject(t, store)
	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindTask,
		Data: map[string]any{
			"project_id":   pid,
			"title":        "Task for Design",
			"needs_design": true,
		},
	})
	if err != nil {
		t.Fatalf("seed task: %v", err)
	}
	return rec.Ref
}

// --------------------------------------------------------------------
// Designs adapter
// --------------------------------------------------------------------

// validDesignContent satisfies the design content validator.
const validDesignContent = "<problem_analysis>p</problem_analysis>" +
	"<proposed_solution>s</proposed_solution>" +
	"<implementation_plan>i</implementation_plan>" +
	"<technical_decisions>td</technical_decisions>" +
	"<testing_strategy>ts</testing_strategy>" +
	"<risk_assessment>ra</risk_assessment>"

func TestDesigns_CRUD_RoundTrip(t *testing.T) {
	p, store := newTestProviderWithAudit(t)
	ctx := context.Background()
	taskRef := seedTaskForDesign(t, p, store)

	// Create.
	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindDesign,
		Data: map[string]any{
			"task_id": taskRef.ID,
			"content": validDesignContent,
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if rec.Ref.Kind != KindDesign {
		t.Fatalf("create returned bad kind: %v", rec.Ref.Kind)
	}

	// Get.
	got, err := p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Data["task_id"] != taskRef.ID {
		t.Errorf("get: task_id = %v", got.Data["task_id"])
	}

	// List filter by task_id.
	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindDesign,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "task_id", Op: entity.OpEqual, Value: taskRef.ID},
		}},
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 {
		t.Errorf("list: got %d rows, want 1", len(rows))
	}

	// Delete.
	if err := p.Delete(ctx, entity.DeleteOp{Ref: rec.Ref}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	_, err = p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if !errors.Is(err, apperrors.ErrNotFound) {
		t.Errorf("get after delete: expected ErrNotFound, got %v", err)
	}
}

func TestDesigns_CreatePersistsExplicitAgentID(t *testing.T) {
	p, store := newTestProviderWithAudit(t)
	ctx := context.Background()
	taskRef := seedTaskForDesign(t, p, store)

	if _, err := p.Create(ctx, entity.CreateOp{
		Kind: KindDesign,
		Data: map[string]any{
			"task_id":  taskRef.ID,
			"content":  validDesignContent,
			"agent_id": "  agent-explicit  ",
		},
	}); err != nil {
		t.Fatalf("create design: %v", err)
	}
	design, err := store.GetDesignByTaskID(ctx, taskRef.ID)
	if err != nil {
		t.Fatalf("GetDesignByTaskID: %v", err)
	}
	if design.Author != "agent-explicit" {
		t.Fatalf("persisted author = %q, want agent-explicit", design.Author)
	}
}

func TestDesigns_CreateFallsBackToCurrentTaskClaimant(t *testing.T) {
	p, store := newTestProviderWithAudit(t)
	ctx := context.Background()
	taskRef := seedTaskForDesign(t, p, store)

	if _, err := p.Transition(ctx, entity.LifecycleOp{
		Ref:    taskRef,
		Stage:  entity.LifecycleStage(model.TaskStatusClaimed),
		Extras: map[string]any{"agent_id": "agent-claimant"},
	}); err != nil {
		t.Fatalf("claim task: %v", err)
	}
	if _, err := p.Create(ctx, entity.CreateOp{
		Kind: KindDesign,
		Data: map[string]any{"task_id": taskRef.ID, "content": validDesignContent},
	}); err != nil {
		t.Fatalf("create design: %v", err)
	}
	design, err := store.GetDesignByTaskID(ctx, taskRef.ID)
	if err != nil {
		t.Fatalf("GetDesignByTaskID: %v", err)
	}
	if design.Author != "agent-claimant" {
		t.Fatalf("persisted author = %q, want agent-claimant", design.Author)
	}
}

func TestDesigns_Create_MissingSection_NowAllowed(t *testing.T) {
	p, store := newTestProviderWithAudit(t)
	ctx := context.Background()
	taskRef := seedTaskForDesign(t, p, store)

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindDesign,
		Data: map[string]any{
			"task_id": taskRef.ID,
			"content": "<problem_analysis>only one section</problem_analysis>",
		},
	})
	if err != nil {
		t.Fatalf("Create should allow missing sections for review gate enforcement: %v", err)
	}
	if rec.Ref.ID == "" {
		t.Fatalf("Create returned empty design ref: %+v", rec)
	}
}

func TestDesigns_Capabilities_Validate(t *testing.T) {
	p, _ := newTestProviderWithAudit(t)
	caps := p.Capabilities(KindDesign)
	if !caps.Validate {
		t.Fatalf("design Capabilities.Validate = false, want true")
	}

	var _ entity.ValidationProvider = p
}

func TestDesigns_Validate_CreateMissingSection_NowAllowed(t *testing.T) {
	p, store := newTestProviderWithAudit(t)
	ctx := context.Background()
	taskRef := seedTaskForDesign(t, p, store)

	_, err := p.Validate(ctx, entity.ValidationOp{
		Operation: entity.ValidationOperationCreate,
		Kind:      KindDesign,
		Data: map[string]any{
			"task_id": taskRef.ID,
			"content": "<problem_analysis>only one section</problem_analysis>",
		},
	})
	if err != nil {
		t.Fatalf("Validate create should allow missing sections for review gate enforcement: %v", err)
	}
}

func TestDesigns_Validate_UpdateApprovalWithoutReview_ReturnsErrInvalid(t *testing.T) {
	p, store := newTestProviderWithAudit(t)
	ctx := context.Background()
	taskRef := seedTaskForDesign(t, p, store)

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindDesign,
		Data: map[string]any{"task_id": taskRef.ID, "content": validDesignContent},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	_, err = p.Validate(ctx, entity.ValidationOp{
		Operation: entity.ValidationOperationUpdate,
		Ref:       rec.Ref,
		Data:      map[string]any{"status": "approved"},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for approval without clean review evidence, got %v", err)
	}
}

func TestDesigns_Validate_RefusesManualApproval(t *testing.T) {
	p, store := newTestProviderWithAudit(t)
	ctx := context.Background()
	taskRef := seedTaskForDesign(t, p, store)

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindDesign,
		Data: map[string]any{"task_id": taskRef.ID, "content": validDesignContent},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if _, err := p.Validate(ctx, entity.ValidationOp{
		Operation: entity.ValidationOperationTransition,
		Ref:       rec.Ref,
		Stage:     entity.LifecycleStage(model.DesignStatusApproved),
		Extras:    map[string]any{"approver": "human-reviewer"},
	}); err == nil {
		t.Fatal("entity validation admitted an unaudited approval")
	}

	got, err := p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if err != nil {
		t.Fatalf("get after validate: %v", err)
	}
	if got.Data["status"] != string(model.DesignStatusDraft) {
		t.Errorf("validate-only transition persisted status = %v, want draft", got.Data["status"])
	}
}

func TestDesigns_Validate_StaleVersion_ReturnsErrConflict(t *testing.T) {
	p, store := newTestProviderWithAudit(t)
	ctx := context.Background()
	taskRef := seedTaskForDesign(t, p, store)

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindDesign,
		Data: map[string]any{"task_id": taskRef.ID, "content": validDesignContent},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	time.Sleep(time.Millisecond)
	if _, err := p.Update(ctx, entity.UpdateOp{
		Ref:  rec.Ref,
		Data: map[string]any{"content": validDesignContent + "\n"},
	}); err != nil {
		t.Fatalf("update: %v", err)
	}

	_, err = p.Validate(ctx, entity.ValidationOp{
		Operation:      entity.ValidationOperationDelete,
		Ref:            rec.Ref,
		IfMatchVersion: rec.Version,
	})
	if !errors.Is(err, apperrors.ErrConflict) {
		t.Errorf("expected ErrConflict for stale design version, got %v", err)
	}
}

func TestDesigns_Get_NotFound_ReturnsErrNotFound(t *testing.T) {
	p, _ := newTestProviderWithAudit(t)
	_, err := p.Get(context.Background(), entity.GetOp{Ref: entity.Ref{Kind: KindDesign, ID: "ghost"}})
	if !errors.Is(err, apperrors.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

// --------------------------------------------------------------------
// ReviewResults adapter — get/list only (Capabilities.Create is false)
// --------------------------------------------------------------------

func TestReviewResults_Capabilities_NoCreate(t *testing.T) {
	p, _ := newTestProviderWithAudit(t)
	caps := p.Capabilities(KindReviewResult)
	if caps.Create {
		t.Errorf("review_result Capabilities.Create = true; want false (append-only via pipeline)")
	}
	if !caps.Get || !caps.List {
		t.Errorf("review_result Capabilities: Get/List expected true, got %+v", caps)
	}
}

func TestReviewResults_Create_ReturnsErrServiceUnavailable(t *testing.T) {
	p, _ := newTestProviderWithAudit(t)
	_, err := p.Create(context.Background(), entity.CreateOp{
		Kind: KindReviewResult,
		Data: map[string]any{"task_id": "t", "review_type": "design"},
	})
	if !errors.Is(err, apperrors.ErrServiceUnavailable) {
		t.Errorf("expected ErrServiceUnavailable (cap=false), got %v", err)
	}
}

func TestReviewResults_List_ByTask(t *testing.T) {
	p, store := newTestProviderWithAudit(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	task, _ := store.CreateTask(ctx, model.CreateTask{ProjectID: pid, Title: "T"})

	// Seed two review results directly via the store (bypasses pipeline).
	_, _ = store.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID: task.ID, ReviewType: "design", Verdict: "approved",
		FindingsJSON: "[]",
	})
	_, _ = store.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID: task.ID, ReviewType: "code", Verdict: "needs_revision",
		FindingsJSON: "[]",
	})

	// List all for the task.
	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindReviewResult,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "task_id", Op: entity.OpEqual, Value: task.ID},
		}},
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 2 {
		t.Errorf("list: got %d rows, want 2", len(rows))
	}

	// Filter by review_type.
	codeOnly, err := p.List(ctx, entity.ListOp{
		Kind: KindReviewResult,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "task_id", Op: entity.OpEqual, Value: task.ID},
			{Field: "review_type", Op: entity.OpEqual, Value: "code"},
		}},
	})
	if err != nil {
		t.Fatalf("list by review_type: %v", err)
	}
	if len(codeOnly) != 1 {
		t.Errorf("list code: got %d, want 1", len(codeOnly))
	}
	if codeOnly[0].Data["verdict"] != "needs_revision" {
		t.Errorf("verdict = %v", codeOnly[0].Data["verdict"])
	}
}

func TestReviewResults_Get_NotFound_ReturnsErrNotFound(t *testing.T) {
	p, _ := newTestProviderWithAudit(t)
	_, err := p.Get(context.Background(), entity.GetOp{Ref: entity.Ref{Kind: KindReviewResult, ID: "ghost"}})
	if !errors.Is(err, apperrors.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

// --------------------------------------------------------------------
// Decisions adapter — Create / Get / List only (no Update / Delete)
// --------------------------------------------------------------------

func TestDecisions_Capabilities_NoUpdate(t *testing.T) {
	p, _ := newTestProviderWithAudit(t)
	caps := p.Capabilities(KindDecision)
	if caps.Update {
		t.Errorf("decision Capabilities.Update = true; want false")
	}
	if caps.Delete {
		t.Errorf("decision Capabilities.Delete = true; want false")
	}
	if !caps.Create || !caps.Get || !caps.List {
		t.Errorf("decision Capabilities: Create/Get/List expected true, got %+v", caps)
	}
}

func TestDecisions_CRUD_RoundTrip(t *testing.T) {
	p, store := newTestProviderWithAudit(t)
	ctx := context.Background()
	pid := seedProject(t, store)

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindDecision,
		Data: map[string]any{
			"project_id":    pid,
			"title":         "Use SQLite",
			"description":   "for local mode",
			"decision_type": "architectural",
			"rationale":     "embedded, single-file",
			"alternatives":  []string{"postgres", "bolt"},
			"decided_by":    "human",
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if rec.Data["title"] != "Use SQLite" {
		t.Errorf("create: title = %v", rec.Data["title"])
	}
	alts, ok := rec.Data["alternatives"].([]string)
	if !ok || len(alts) != 2 {
		t.Errorf("create: alternatives = %v", rec.Data["alternatives"])
	}

	// Get.
	got, err := p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Data["decided_by"] != "human" {
		t.Errorf("get: decided_by = %v", got.Data["decided_by"])
	}

	// List by project + decision_type.
	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindDecision,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "project_id", Op: entity.OpEqual, Value: pid},
			{Field: "decision_type", Op: entity.OpEqual, Value: "architectural"},
		}},
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 {
		t.Errorf("list: got %d, want 1", len(rows))
	}
}

func TestDecisions_Create_MissingRecordingFieldsReturnsErrInvalid(t *testing.T) {
	p, store := newTestProviderWithAudit(t)
	pid := seedProject(t, store)
	for _, field := range []string{"title", "rationale", "decided_by"} {
		t.Run(field, func(t *testing.T) {
			data := map[string]any{
				"project_id": pid,
				"title":      "Decision fixture",
				"rationale":  "Valid rationale",
				"decided_by": "human",
			}
			delete(data, field)
			_, err := p.Create(t.Context(), entity.CreateOp{Kind: KindDecision, Data: data})
			if !errors.Is(err, apperrors.ErrInvalid) || !strings.Contains(err.Error(), field) {
				t.Errorf("create error = %v, want ErrInvalid naming %s", err, field)
			}
		})
	}
}

func TestDecisions_Update_NotSupported_ReturnsErrServiceUnavailable(t *testing.T) {
	p, _ := newTestProviderWithAudit(t)
	_, err := p.Update(context.Background(), entity.UpdateOp{
		Ref:  entity.Ref{Kind: KindDecision, ID: "x"},
		Data: map[string]any{"title": "y"},
	})
	if !errors.Is(err, apperrors.ErrServiceUnavailable) {
		t.Errorf("expected ErrServiceUnavailable, got %v", err)
	}
}
