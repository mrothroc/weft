package runtimeinit_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

type workflowReleaseReads struct {
	*pluginsqlite.SQLiteStore
	hideAttestation bool
	reads           int
	statusReads     int
}

func (s *workflowReleaseReads) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	s.reads++
	return s.SQLiteStore.GetRelease(ctx, id)
}

func (s *workflowReleaseReads) ListStatusTransitions(ctx context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	s.statusReads++
	return s.SQLiteStore.ListStatusTransitions(ctx, filter)
}

func (s *workflowReleaseReads) GetLatestDesignAttestation(ctx context.Context, id string) (*model.DesignAttestation, error) {
	if s.hideAttestation {
		return nil, model.ErrNotFound
	}
	return s.SQLiteStore.GetLatestDesignAttestation(ctx, id)
}

const runtimeAttestationContent = `<problem_analysis>context</problem_analysis><proposed_solution>existing solution<alternatives_considered>other</alternatives_considered></proposed_solution><implementation_plan>implement<phases>test</phases></implementation_plan><technical_decisions>reuse</technical_decisions><testing_strategy>verify</testing_strategy><risk_assessment>compatibility</risk_assessment>`

func attestRuntimeDesign(t *testing.T, store *pluginsqlite.SQLiteStore, taskID, author string) {
	t.Helper()
	ctx := context.Background()
	design, err := store.CreateDesign(ctx, model.CreateDesign{TaskID: taskID, Content: runtimeAttestationContent, Author: author})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	structural, err := designgate.NewDesignReviewPipeline("local", service.NewKnowledgeService(store).SearchDesignDecisions).Run(ctx, designgate.DesignInput{Document: designgate.ParseSections(design.Content), TaskID: taskID, ProjectID: task.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := service.NewReviewResultService(store).RecordStructuralDesignReview(ctx, design, structural)
	if err != nil {
		t.Fatal(err)
	}
	tasks := service.NewTaskService(service.DepsFromFullStore(store))
	if _, err := service.NewDesignAttestationService(store, tasks).Attest(ctx, service.DesignAttestationCommand{TaskID: taskID, StructuralReviewID: receipt.ID, ReviewerID: "reviewer", ReviewerKind: "agent", Verdict: "APPROVED"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Claim(ctx, taskID, author); err != nil {
		t.Fatal(err)
	}
}

const customEntryDefinition = `process: {name: custom-entry}
initial: prepared
states:
 - {name: prepared}
 - {name: working, executor_action: execute}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: prepared, to: [working]}
 - {from: working, to: [checked]}
preconditions:
 - transition: {from: prepared, to: working}
   check: release_in_progress
`

func newExecutionEntryFixture(t *testing.T, definition string, needsDesign ...bool) (*service.TaskService, *pluginsqlite.SQLiteStore, *workflowReleaseReads, string, string) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(root, "entry.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "custom entry"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "not started", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	base := service.NewTaskService(service.DepsFromFullStore(store))
	create := model.CreateTask{ProjectID: project.ID, ReleaseID: release.ID, Title: "custom guarded work"}
	actor, reason := "fixture operator", "seed active-release task for execution precondition tests"
	task, err := base.Create(ctx, create, service.WithReleaseAdditionApproval(taskpolicy.ReleaseAdditionApproval{
		ApprovedBy: &actor, Reason: &reason,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(needsDesign) > 0 && needsDesign[0] {
		if _, err := base.TransitionTask(ctx, task.ID, service.TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Reason: "requires design"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = base.Claim(ctx, task.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if len(needsDesign) > 0 && needsDesign[0] {
		attestRuntimeDesign(t, store, task.ID, "owner")
	}
	planned := "planned"
	if _, err := store.UpdateRelease(ctx, release.ID, model.UpdateRelease{Status: &planned}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if definition != "" {
		if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(definition), 0600); err != nil {
			t.Fatal(err)
		}
	}
	counted := &workflowReleaseReads{SQLiteStore: store, hideAttestation: true}
	definitions := service.NewWorkflowProcessDefinitionLookup(store, root)
	svc := service.NewTaskService(service.DepsFromFullStore(store), service.WithWorkflowStateDefinitions(definitions), service.WithExecutionPreconditionEvaluator(runtimeinit.NewExecutionPreconditionEvaluator(counted)), service.WithPreconditionEvaluator(runtimeinit.NewTaskPreconditionEvaluator(counted, definitions)))
	return svc, store, counted, task.ID, release.ID
}

func TestWorkflowState_CustomExecutionPreconditionRefuses(t *testing.T) {
	ctx := context.Background()
	svc, store, counted, id, _ := newExecutionEntryFixture(t, customEntryDefinition)
	if err := svc.EnterWorkflowState(ctx, id, "owner", "", "prepared"); err != nil {
		t.Fatal(err)
	}
	err := svc.EnterWorkflowState(ctx, id, "owner", "prepared", "working")
	if counted.reads != 1 {
		t.Errorf("custom execution-edge precondition evaluated %d times, want exactly once", counted.reads)
	}
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), `still in "planned"`) {
		t.Errorf("custom execution-edge precondition must refuse work entry: %v", err)
	}
	after, err := store.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != model.TaskStatusClaimed {
		t.Errorf("refused entry changed storage to %s", after.Status)
	}
}

func TestWorkflowState_ExecutionPreconditionsAcrossStorageNoop(t *testing.T) {
	definition := strings.Replace(customEntryDefinition, " - {name: checked,", " - {name: polished, executor_action: transform}\n - {name: checked,", 1)
	definition = strings.Replace(definition, " - {from: working, to: [checked]}", " - {from: working, to: [polished]}\n - {from: polished, to: [checked]}", 1)
	definition += " - transition: {from: working, to: polished}\n   check: approved_design_if_required\n"
	svc, store, counted, id, release := newExecutionEntryFixture(t, definition, true)
	ctx := context.Background()
	active := "in_progress"
	if _, err := store.UpdateRelease(ctx, release, model.UpdateRelease{Status: &active}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnterWorkflowState(ctx, id, "owner", "prepared", "working"); err != nil {
		t.Fatal(err)
	}
	if counted.reads != 1 || counted.statusReads != 0 {
		t.Fatalf("first execution edge selected wrong bindings: release=%d design=%d", counted.reads, counted.statusReads)
	}
	before, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	err = svc.EnterWorkflowState(ctx, id, "owner", "working", "polished")
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "approved design") {
		t.Fatalf("same-storage edge bypassed its design binding: %v", err)
	}
	if counted.reads != 1 || counted.statusReads != 1 {
		t.Fatalf("second edge selected wrong bindings: release=%d design=%d", counted.reads, counted.statusReads)
	}
	// Reveal the genuine pre-work attestation through a scoped reader wrapper;
	// no lifecycle or evidence is fabricated after implementation entry.
	counted.hideAttestation = false
	if err := svc.EnterWorkflowState(ctx, id, "owner", "working", "polished"); err != nil {
		t.Fatal(err)
	}
	if counted.reads != 1 || counted.statusReads != 2 {
		t.Fatalf("accepted second edge did not evaluate once: release=%d design=%d", counted.reads, counted.statusReads)
	}
	after, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before)+1 {
		t.Fatalf("same-storage execution edge did not write one work check: %+v", after)
	}
	last := after[len(before)]
	if last.FromStatus != last.ToStatus || last.ActionAudit == nil || last.ActionAudit.ReleaseCheck == nil ||
		last.ActionAudit.ReleaseCheck.From != "working" || last.ActionAudit.ReleaseCheck.To != "polished" {
		t.Fatalf("same-storage execution history = %+v", last)
	}
}

func TestWorkflowState_UndeclaredExecutionEdgeRefused(t *testing.T) {
	for _, edge := range [][2]string{{"unknown", "working"}, {"checked", "working"}, {"working", "prepared"}} {
		t.Run(edge[0]+"_"+edge[1], func(t *testing.T) {
			svc, store, counted, id, _ := newExecutionEntryFixture(t, customEntryDefinition)
			err := svc.EnterWorkflowState(context.Background(), id, "owner", edge[0], edge[1])
			if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "undeclared workflow edge") {
				t.Fatalf("undeclared edge admitted: %v", err)
			}
			if counted.reads != 0 {
				t.Fatal("undeclared edge evaluated predicate")
			}
			rows, err := store.ListTaskProgress(context.Background(), storage.TaskProgressFilter{TaskID: id})
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 0 {
				t.Fatal("refused edge wrote receipt")
			}
		})
	}
}

func TestWorkflowState_StockEntryEvaluatesOnce(t *testing.T) {
	for _, from := range []string{"", "claimed"} {
		t.Run("from_"+from, func(t *testing.T) {
			svc, store, counted, id, release := newExecutionEntryFixture(t, "")
			ctx := context.Background()
			active := "in_progress"
			if _, err := store.UpdateRelease(ctx, release, model.UpdateRelease{Status: &active}); err != nil {
				t.Fatal(err)
			}
			if err := svc.EnterWorkflowState(ctx, id, "owner", from, "in_progress"); err != nil {
				t.Fatal(err)
			}
			// A subsequent run starting here performs no new traversal or storage write.
			if err := svc.EnterWorkflowState(ctx, id, "owner", "", "in_progress"); err != nil {
				t.Fatal(err)
			}
			if counted.reads != 1 || counted.statusReads != 1 {
				t.Fatalf("stock entry release=%d design=%d, want once each", counted.reads, counted.statusReads)
			}
		})
	}
}

func TestWorkflowState_ExplicitSelfLoopEvaluatesOnce(t *testing.T) {
	definition := strings.Replace(customEntryDefinition, "to: [checked]", "to: [working, checked]", 1)
	definition += " - transition: {from: working, to: working}\n   check: release_in_progress\n"
	svc, store, counted, id, release := newExecutionEntryFixture(t, definition)
	ctx := context.Background()
	active := "in_progress"
	if _, err := store.UpdateRelease(ctx, release, model.UpdateRelease{Status: &active}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnterWorkflowState(ctx, id, "owner", "prepared", "working"); err != nil {
		t.Fatal(err)
	}
	counted.reads = 0
	if err := svc.EnterWorkflowState(ctx, id, "owner", "working", "working"); err != nil {
		t.Fatal(err)
	}
	if counted.reads != 1 {
		t.Fatalf("self-loop evaluated %d times, want once", counted.reads)
	}
}

func TestWorkflowState_UnknownExecutionPreconditionRefused(t *testing.T) {
	svc, _, _, id, _ := newExecutionEntryFixture(t, strings.ReplaceAll(customEntryDefinition, "release_in_progress", "missing_check"))
	err := svc.EnterWorkflowState(context.Background(), id, "owner", "prepared", "working")
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "missing_check") {
		t.Fatalf("unknown predicate admitted: %v", err)
	}
}
