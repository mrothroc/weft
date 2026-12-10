package runtimeinit_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	"wefthq.dev/weft/plugins/weft-local/sqlitestore"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// Release ordering comes only from explicit release dependencies, and those
// order deploys, never claims (KB 17e65ab5, KB 93417419). These tests drive
// every task-claim path against the REAL bundled workflow: plain claim, the
// status-update path, and the ad hoc state edge. The scheduler path is covered
// in pluginserver/daemoncontract.

type orderingFixture struct {
	store  *sqlitestore.SQLiteStore
	root   string
	taskID string
	lower  string // the lower-numbered (or depended-on) release, left undeployed
	upper  string // the release that holds the task
}

// newOrderingFixture seeds two in-progress releases and a todo task in upper.
// labelled puts both releases in train:t (phase 1 and phase 3); dependent
// declares upper -> lower with releases add_dep. Neither ever deploys lower.
func newOrderingFixture(t *testing.T, labelled, dependent bool) orderingFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	store, err := sqlitestore.NewForWrite(ctx, filepath.Join(root, "ordering.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "release ordering"})
	if err != nil {
		t.Fatal(err)
	}
	labels := func(phase string) []string {
		if !labelled {
			return nil
		}
		return []string{"train:t", "phase:" + phase}
	}
	lower, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "lower", Status: "in_progress", Labels: labels("1")})
	if err != nil {
		t.Fatal(err)
	}
	upper, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "upper", Status: "in_progress", Labels: labels("3")})
	if err != nil {
		t.Fatal(err)
	}
	if dependent {
		if _, err := store.CreateReleaseDependency(ctx, model.CreateReleaseDependency{ReleaseID: upper.ID, DependsOnReleaseID: lower.ID}); err != nil {
			t.Fatal(err)
		}
	}
	actor, reason := "fixture operator", "seed an active-release task for release-ordering tests"
	task, err := service.NewTaskService(service.DepsFromFullStore(store)).Create(ctx,
		model.CreateTask{ProjectID: project.ID, ReleaseID: upper.ID, Title: "work in the upper release"},
		service.WithReleaseAdditionApproval(taskpolicy.ReleaseAdditionApproval{ApprovedBy: &actor, Reason: &reason}))
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStatusTodo {
		t.Fatalf("seeded task status = %q, want todo", task.Status)
	}
	return orderingFixture{store: store, root: root, taskID: task.ID, lower: lower.ID, upper: upper.ID}
}

// rootService is the production task service with claim-authorship
// enforcement OFF, the shipped default.
func (f orderingFixture) rootService() *service.TaskService {
	return runtimeinit.NewRootTaskService(f.store, f.root, false)
}

// claimPaths runs one claim of the fixture task through each path and returns
// the error per path name. Each path gets its own fresh fixture so one path's
// claim cannot satisfy another's.
func claimPaths(t *testing.T, labelled, dependent bool) map[string]error {
	t.Helper()
	ctx := context.Background()
	out := map[string]error{}

	plain := newOrderingFixture(t, labelled, dependent)
	_, out["plain claim"] = plain.rootService().Claim(ctx, plain.taskID, "agent")

	update := newOrderingFixture(t, labelled, dependent)
	_, out["status update"] = update.rootService().TransitionTask(ctx, update.taskID, service.TaskTransitionCommand{
		Status: model.TaskStatusClaimed, ClaimedBy: "agent", ChangedBy: "agent", Reason: "claim through the status-update path",
	})

	adhoc := newOrderingFixture(t, labelled, dependent)
	svc := adhoc.rootService()
	if _, err := svc.Claim(ctx, adhoc.taskID, "agent"); err != nil {
		t.Fatalf("ad hoc path setup claim: %v", err)
	}
	out["ad hoc state edge"] = svc.EnterWorkflowState(ctx, adhoc.taskID, "agent", "todo", "claimed")
	return out
}

// PIN (green before and after): a declared release dependency orders DEPLOYS
// and never gates a claim (KB 93417419), on every path.
func TestReleaseOrdering_DeclaredDependencyDoesNotGateClaim(t *testing.T) {
	for path, err := range claimPaths(t, false, true) {
		if err != nil {
			t.Errorf("%s refused a claim because a release dependency is undeployed: %v (dependencies order deploys only, KB 93417419)", path, err)
		}
	}
}

// claimedBy asserts the task is claimed by agent after a successful claim.
func claimedBy(t *testing.T, f orderingFixture, agent string) {
	t.Helper()
	got, err := f.store.GetTask(context.Background(), f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.TaskStatusClaimed || got.ClaimedBy != agent {
		t.Fatalf("after claim: status=%q claimed_by=%q, want claimed by %q", got.Status, got.ClaimedBy, agent)
	}
}

func TestReleaseOrdering_PlainClaimRecordsOwner(t *testing.T) {
	f := newOrderingFixture(t, true, true)
	if _, err := f.rootService().Claim(context.Background(), f.taskID, "agent"); err != nil {
		t.Fatal(err)
	}
	claimedBy(t, f, "agent")
}

// guard against a vacuous pass: the fixture really is behind an undeployed
// lower release, both by label and by declared dependency.
func TestReleaseOrdering_FixtureIsBehindAnUndeployedRelease(t *testing.T) {
	f := newOrderingFixture(t, true, true)
	ctx := context.Background()
	lower, err := f.store.GetRelease(ctx, f.lower)
	if err != nil {
		t.Fatal(err)
	}
	if lower.Status == string(model.ReleaseStatusDeployed) || !strings.Contains(strings.Join(lower.Labels, ","), "phase:1") {
		t.Fatalf("lower release must be an undeployed phase-1 release, got status=%q labels=%v", lower.Status, lower.Labels)
	}
	deps, err := f.store.ListReleaseDependencies(ctx, storage.ReleaseDependencyFilter{ReleaseID: f.upper})
	if err != nil || len(deps) != 1 || deps[0].DependsOnReleaseID != f.lower {
		t.Fatalf("upper must depend on lower: deps=%v err=%v", deps, err)
	}
}

// TestADR0001ClaimLaneDiscriminator is a PIN (green before and after) for ADR
// 0001's evidence: one fixture, two lanes, opposite answers. The precondition
// registry enforces the definition's `preconditions:` bindings; the bundled
// SDLCPrerequisitePolicy does not implement release_in_progress unless it was
// wired with a release store, so on the same fixture it admits. The fixture
// workflow binds the REAL registered check release_in_progress on
// {todo -> claimed} for a task whose release is still planned. Until 2026-11-25
// this evidence used a label-ordering check that no longer exists; the check
// was removed with the label-ordering policy (KB 17e65ab5). release_in_progress
// still discriminates because the registry reads the binding and the policy
// does not.
func TestADR0001ClaimLaneDiscriminator(t *testing.T) {
	ctx := context.Background()
	f := newOrderingFixture(t, false, false)
	planned := "planned"
	if _, err := f.store.UpdateRelease(ctx, f.upper, model.UpdateRelease{Status: &planned}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, ".weft"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, ".weft", "process.yaml"), []byte(discriminatorWorkflow), 0o600); err != nil {
		t.Fatal(err)
	}

	task, err := f.store.GetTask(ctx, f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStatusTodo {
		t.Fatalf("fixture task status = %q, want todo", task.Status)
	}

	// LANE B: the production precondition registry evaluates the binding and
	// refuses because the release is still planned.
	evaluate := runtimeinit.NewTaskPreconditionEvaluator(f.store, service.NewWorkflowProcessDefinitionLookup(f.store, f.root))
	laneB := evaluate(ctx, task, model.TaskStatusTodo, model.TaskStatusClaimed)
	if laneB == nil || !strings.Contains(laneB.Error(), `still in "planned"`) {
		t.Fatalf("LANE B (precondition registry) must refuse with release_in_progress's reason, got: %v", laneB)
	}

	// LANE A: the SDLCPrerequisitePolicy the claim handler delegates to,
	// constructed without a release store, admits on the same fixture. It does
	// not implement release_in_progress in that shape, so the two lanes cannot
	// agree by accident.
	res, err := service.NewSDLCPrerequisitePolicy().CheckPrerequisites(ctx, task, false)
	if err != nil {
		t.Fatalf("LANE A (SDLCPrerequisitePolicy, store-less) errored: %v", err)
	}
	if !res.MayBegin {
		t.Fatalf("LANE A (SDLCPrerequisitePolicy, store-less) must admit, got may_begin=false reason=%q", res.Reason)
	}
}

// discriminatorWorkflow is a project workflow holding exactly the edges the
// fixture traverses, with a real registered precondition bound on the claim
// edge. Project files carry no declarative gate configuration.
const discriminatorWorkflow = `process: {name: adr0001-discriminator}
initial: todo
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: claimed}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [completed]}
preconditions:
 - transition: {from: todo, to: claimed}
   check: release_in_progress
`
