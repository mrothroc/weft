package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	shareddesigns "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
)

func TestArtifactHookStoresExecutingAuthorAndReviews(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	tasks, store, task := b4ServiceFixture(t)
	ctx := context.Background()
	task, err := tasks.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Force: true, SkipAudit: true})
	if err != nil {
		t.Fatal(err)
	}
	actor := "executing-agent"
	hook := ArtifactHookService{Store: store, Tasks: tasks}
	r := executor.ArtifactRequest{Version: 1, Phase: "prepare", Hook: process.ArtifactHook{Version: 1, Handler: "design.store_review"}, Binding: executor.ArtifactBinding{Actor: actor, TaskRef: task.ID, RunID: "run", Attempt: 1, Generation: "generation", Stage: "design", Visit: 1, WorkflowDigest: "sha"}}
	executor.SealArtifactRequest(&r)
	a, err := hook.Invoke(ctx, r, actor)
	if err != nil {
		t.Fatal(err)
	}
	r.Phase = "publish"
	r.ExpectedRevision = a.Revision
	for _, name := range shareddesigns.RequiredSections() {
		r.Files = append(r.Files, executor.ArtifactFile{Name: name, Path: ".weft/artifacts/" + name + ".md", Content: []byte("Detailed reasoning and objective verification for " + name + ". Security boundaries and tests are explicit.")})
	}
	executor.SealArtifactRequest(&r)
	// Production invokes this service inside the already fenced transaction.
	err = store.WithTx(ctx, func(tx storage.Store) error {
		hook.Store = tx
		hook.Tasks = tasks.InTransaction(tx)
		a, err = hook.Invoke(ctx, r, actor)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = executor.ValidateArtifactAck(r, a); err != nil {
		t.Fatal(err)
	}
	saved, err := store.GetDesignByTaskID(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Author != actor || saved.Author == "coordinator" {
		t.Fatalf("wrong design_author: %q", saved.Author)
	}
	rows, err := store.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: task.ID})
	if err != nil || len(rows) == 0 {
		t.Fatalf("no review persisted: %v", err)
	}
	current, err := store.GetTask(ctx, task.ID)
	if err != nil || current.Status != model.TaskStatusDesignReady || a.Revision == "" || !a.LifecycleSatisfied {
		t.Fatalf("lifecycle unacknowledged: %+v %v", current, err)
	}
	r.Phase = "read"
	r.StoredRef = a.StoredRef
	r.ExpectedRevision = a.Revision
	r.Files = nil
	executor.SealArtifactRequest(&r)
	hook.Store = store
	read, err := hook.Invoke(ctx, r, actor)
	if err != nil || len(read.Files) != 1 {
		t.Fatalf("read revision: %+v %v", read, err)
	}
	r.Binding.Actor = "coordinator"
	executor.SealArtifactRequest(&r)
	if _, err := hook.Invoke(ctx, r, actor); err == nil {
		t.Fatal("substituted coordinator actor")
	}
	r.Binding.Actor = actor
	r.ExpectedRevision = "stale"
	executor.SealArtifactRequest(&r)
	if _, err := hook.Invoke(ctx, r, actor); err == nil {
		t.Fatal("substituted latest revision")
	}
}

// A deliberately corrupting store is a negative control for the readback guard:
// accepting the requested author without checking persistence must fail this test.
type substitutedAuthorStore struct{ storage.Store }

func (s substitutedAuthorStore) CreateDesign(ctx context.Context, p model.CreateDesign) (*model.Design, error) {
	p.Author = "coordinator"
	return s.Store.CreateDesign(ctx, p)
}
func TestArtifactHookRejectsPersistedAuthorSubstitution(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	tasks, store, task := b4ServiceFixture(t)
	ctx := context.Background()
	r := executor.ArtifactRequest{Version: 1, Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "design.store_review"}, Binding: executor.ArtifactBinding{Actor: "executing-agent", TaskRef: task.ID}}
	for _, name := range shareddesigns.RequiredSections() {
		r.Files = append(r.Files, executor.ArtifactFile{Name: name, Content: []byte("reasoned content")})
	}
	err := store.WithTx(ctx, func(tx storage.Store) error {
		_, err := (ArtifactHookService{Store: substitutedAuthorStore{tx}, Tasks: tasks.InTransaction(tx)}).Invoke(ctx, r, "executing-agent")
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "ARTIFACT_IDENTITY_MISMATCH") {
		t.Fatalf("persisted author substitution accepted: %v", err)
	}
	if _, err = store.GetDesignByTaskID(ctx, task.ID); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("failed operation left a design: %v", err)
	}
}
func TestArtifactHookLifecycleFailureRollsBack(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	tasks, store, task := b4ServiceFixture(t)
	ctx := context.Background()
	// A todo task cannot take the strict design_ready transition. Create itself
	// historically logs/skips this case; the hook must refuse and roll back.
	r := executor.ArtifactRequest{Version: 1, Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "design.store_review"}, Binding: executor.ArtifactBinding{Actor: "executing-agent", TaskRef: task.ID}}
	for _, name := range shareddesigns.RequiredSections() {
		r.Files = append(r.Files, executor.ArtifactFile{Name: name, Content: []byte("reasoned content")})
	}
	err := store.WithTx(ctx, func(tx storage.Store) error {
		_, err := (ArtifactHookService{Store: tx, Tasks: tasks.InTransaction(tx)}).Invoke(ctx, r, "executing-agent")
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "ARTIFACT_LIFECYCLE_REFUSED") {
		t.Fatalf("lifecycle was not explicitly refused: %v", err)
	}
	if _, err = store.GetDesignByTaskID(ctx, task.ID); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("failed lifecycle left a design: %v", err)
	}
}

func TestArtifactHookChecksUncommittedDecisionInPublicationTransaction(t *testing.T) {
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	tasks, store, task := b4ServiceFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := tasks.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Force: true, SkipAudit: true}); err != nil {
		t.Fatal(err)
	}
	r := executor.ArtifactRequest{
		Version: 1, Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "design.store_review"},
		Binding: executor.ArtifactBinding{Actor: "author", TaskRef: task.ID},
	}
	sections := map[string]string{
		"problem_analysis":    "Ledger disposal requires an explicit policy.",
		"proposed_solution":   "Add a lifecycle rule. <alternatives_considered>Leave cleanup manual.</alternatives_considered>",
		"technical_decisions": "Purge ledger records daily.",
		"implementation_plan": "<phases>Implement and verify cleanup.</phases>",
		"testing_strategy":    "Exercise old and new records.",
		"risk_assessment":     "Limit disruption during the first cleanup.",
	}
	for _, name := range shareddesigns.RequiredSections() {
		r.Files = append(r.Files, executor.ArtifactFile{Name: name, Content: []byte(sections[name])})
	}
	lookupErr := errors.New("lookup unavailable in artifact transaction")
	failed := store.WithTx(ctx, func(tx storage.Store) error {
		_, err := (ArtifactHookService{
			Store: artifactKnowledgeFailure{Store: tx, err: lookupErr}, Tasks: tasks.InTransaction(tx),
		}).Invoke(ctx, r, r.Binding.Actor)
		return err
	})
	if !errors.Is(failed, lookupErr) {
		t.Fatalf("artifact publication hid lookup failure: %v", failed)
	}
	if _, err := store.GetDesignByTaskID(ctx, task.ID); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("failed review left a published design: %v", err)
	}
	reviews, err := store.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: task.ID})
	if err != nil || len(reviews) != 0 {
		t.Fatalf("failed review left receipts: %+v %v", reviews, err)
	}
	if current := b4ServiceGet(t, store, task.ID); current.Status != model.TaskStatusNeedsDesign {
		t.Fatalf("failed review advanced task: %+v", current)
	}
	if err := store.WithTx(ctx, func(tx storage.Store) error {
		decision, err := NewKnowledgeService(tx).Decide(ctx, model.CreateDecision{
			ProjectID: task.ProjectID, DecidedBy: "human", Title: "Quarterly Archive Retention",
			Rationale: "Ledger disposal must preserve records for 90 days.",
		})
		if err != nil {
			return err
		}
		ack, err := (ArtifactHookService{Store: tx, Tasks: tasks.InTransaction(tx)}).Invoke(ctx, r, r.Binding.Actor)
		if err != nil {
			return err
		}
		for _, finding := range ack.Findings {
			if ack.Review == "revision_required" && finding.Category == "Constraint Coverage" && strings.Contains(finding.Message, decision.ID) {
				return nil
			}
		}
		return fmt.Errorf("artifact publication missed transaction decision %s: %+v", decision.ID, ack)
	}); err != nil {
		t.Fatal(err)
	}
}

type artifactKnowledgeFailure struct {
	storage.Store
	err error
}

func (s artifactKnowledgeFailure) SearchKnowledge(context.Context, string, storage.DecisionFilter) (*model.SearchResult, error) {
	return nil, s.err
}
