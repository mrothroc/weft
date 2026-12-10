package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// fakeProjectGetter records how many times the store was consulted so the
// caching test can prove memoization without reaching into unexported state.
type fakeProjectGetter struct {
	project *model.Project
	err     error
	calls   int
}

func (g *fakeProjectGetter) GetProject(context.Context, string) (*model.Project, error) {
	g.calls++
	if g.err != nil {
		return nil, g.err
	}
	return g.project, nil
}

// TestWorkflowProcessDefinitionLookup_DefaultsToGeneratedProcess pins the
// production shape: projects are routinely created with no explicit
// process_name, and the prerequisite policy FAILS CLOSED when it gets no
// definition. If this fallback ever returned nil, every design-stage task would
// silently go back to being undispatchable, so the fallback is load-bearing
// rather than cosmetic.
func TestWorkflowProcessDefinitionLookup_DefaultsToGeneratedProcess(t *testing.T) {
	lookup := NewWorkflowProcessDefinitionLookup(&fakeProjectGetter{
		project: &model.Project{ID: "proj-1", ProcessName: ""},
	}, "")

	definition, err := lookup.ProcessDefinitionForTask(context.Background(),
		&model.Task{ID: "task-1", ProjectID: "proj-1", Status: model.TaskStatusNeedsDesign})
	if err != nil {
		t.Fatalf("ProcessDefinitionForTask: %v", err)
	}
	if definition == nil {
		t.Fatal("definition = nil for a project with no explicit process_name")
	}
	if definition.Name != model.TaskProcessName {
		t.Fatalf("definition.Name = %q, want the generated default %q", definition.Name, model.TaskProcessName)
	}
	// The state metadata the prerequisite policy reads must actually be
	// present in the SHIPPED workflow, not merely parseable.
	state, ok := definition.States[string(model.TaskStatusNeedsDesign)]
	if !ok {
		t.Fatalf("%s has no %s state", model.TaskProcessName, model.TaskStatusNeedsDesign)
	}
	if state.ExecutorAction != executorActionDesign {
		t.Errorf("needs_design executor_action = %q, want %q", state.ExecutorAction, executorActionDesign)
	}
	if !state.Claimable {
		t.Error("needs_design is not claimable in the shipped workflow; the design stage must be claimable " +
			"for an executor to be dispatched to write the design")
	}
}

// TestWorkflowProcessDefinitionLookup_UsesProjectProcessName proves the
// per-project process selection is honored rather than always resolving the
// generated default.
func TestWorkflowProcessDefinitionLookup_UsesProjectProcessName(t *testing.T) {
	lookup := NewWorkflowProcessDefinitionLookup(&fakeProjectGetter{
		project: &model.Project{ID: "proj-2", ProcessName: "simple-pipeline"},
	}, "")

	definition, err := lookup.ProcessDefinitionForTask(context.Background(),
		&model.Task{ID: "task-2", ProjectID: "proj-2", Status: model.TaskStatusTodo})
	if err != nil {
		t.Fatalf("ProcessDefinitionForTask: %v", err)
	}
	if definition == nil || definition.Name != "simple-pipeline" {
		t.Fatalf("definition = %+v, want the project's simple-pipeline process", definition)
	}
}

// TestWorkflowProcessDefinitionLookup_ProjectProcessFileOverridesBundled is the
// regression guard for a defect this lookup shipped in review: it originally
// read the bundled workflow directly, so a project that overrides its process
// on disk got the BUNDLED definition instead of its own.
//
// That is not a cosmetic mismatch. The override below is the shape used by
// test/e2e TestE2EDesignEnforcementFlow — a design state that is NOT claimable,
// with no needs_design -> claimed edge. Handing the prerequisite policy the
// bundled definition (where the design state IS claimable) makes the policy
// admit a claim the project explicitly forbids. The bundled workflow must never
// be able to LOOSEN a project's own process definition.
func TestWorkflowProcessDefinitionLookup_ProjectProcessFileOverridesBundled(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	override := `process:
  name: design-locked
  version: "1.0"

states:
  - name: todo
  - name: claimed
  # Declares the design stage, but locks it: the design must be produced
  # out-of-band, so the state is NOT claimable. The bundled
  # software-engineering workflow declares the same state claimable — that
  # divergence is the whole point of this fixture.
  - name: needs_design
    executor_action: design
  - name: design_ready
  - name: ready_for_implementation
  - name: in_progress
  - name: completed
    terminal: true
    terminal_kind: success

initial: todo

transitions:
  - from: todo
    to: [claimed, needs_design]
  - from: claimed
    to: [in_progress]
  - from: needs_design
    to: [design_ready]
  - from: design_ready
    to: [ready_for_implementation]
  - from: ready_for_implementation
    to: [claimed]
  - from: in_progress
    to: [completed]
`
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(override), 0o644); err != nil {
		t.Fatalf("write process.yaml: %v", err)
	}

	lookup := NewWorkflowProcessDefinitionLookup(&fakeProjectGetter{
		project: &model.Project{ID: "proj-override", ProcessName: model.TaskProcessName},
	}, root)

	definition, err := lookup.ProcessDefinitionForTask(context.Background(),
		&model.Task{ID: "task-override", ProjectID: "proj-override", Status: model.TaskStatusNeedsDesign})
	if err != nil {
		t.Fatalf("ProcessDefinitionForTask: %v", err)
	}
	if definition == nil || definition.Name != "design-locked" {
		t.Fatalf("definition = %+v, want the project-local design-locked override", definition)
	}
	if definition.States[string(model.TaskStatusNeedsDesign)].Claimable {
		t.Fatal("resolved a definition whose design state is claimable; the project-local override " +
			"declares it NOT claimable, and resolving the looser bundled workflow would let the " +
			"prerequisite policy admit a claim this project forbids")
	}

	// And the policy built on that definition must actually refuse the claim.
	policy := NewSDLCPrerequisitePolicy(WithPrerequisiteProcessDefinitions(lookup))
	result, err := policy.CheckPrerequisites(context.Background(),
		&model.Task{ID: "task-override", ProjectID: "proj-override", Status: model.TaskStatusNeedsDesign}, false)
	if err != nil {
		t.Fatalf("CheckPrerequisites: %v", err)
	}
	if result.MayBegin {
		t.Fatal("MayBegin = true under a process whose design state is not claimable")
	}
}

// TestWorkflowProcessDefinitionLookup_ProjectLoadFailureFallsBack pins that a
// store failure degrades to the generated default rather than propagating an
// error. The prerequisite policy treats a resolution error as "no definition"
// and fails closed, which would turn a transient store blip into a dispatch
// outage for every design-stage task.
func TestWorkflowProcessDefinitionLookup_ProjectLoadFailureFallsBack(t *testing.T) {
	lookup := NewWorkflowProcessDefinitionLookup(&fakeProjectGetter{err: errors.New("store unavailable")}, "")

	definition, err := lookup.ProcessDefinitionForTask(context.Background(),
		&model.Task{ID: "task-3", ProjectID: "proj-3", Status: model.TaskStatusNeedsDesign})
	if err != nil {
		t.Fatalf("ProcessDefinitionForTask: %v", err)
	}
	if definition == nil || definition.Name != model.TaskProcessName {
		t.Fatalf("definition = %+v, want fallback to %q", definition, model.TaskProcessName)
	}
}

// TestWorkflowProcessDefinitionLookup_UnknownProcessReturnsError pins that an
// unresolvable process name surfaces an error (which the policy turns into its
// fail-closed branch) rather than a nil definition with a nil error.
func TestWorkflowProcessDefinitionLookup_UnknownProcessReturnsError(t *testing.T) {
	lookup := NewWorkflowProcessDefinitionLookup(&fakeProjectGetter{
		project: &model.Project{ID: "proj-4", ProcessName: "no-such-process"},
	}, "")

	definition, err := lookup.ProcessDefinitionForTask(context.Background(),
		&model.Task{ID: "task-4", ProjectID: "proj-4", Status: model.TaskStatusNeedsDesign})
	if err == nil {
		t.Fatal("ProcessDefinitionForTask returned nil error for an unknown process name")
	}
	if definition != nil {
		t.Fatalf("definition = %+v, want nil for an unknown process name", definition)
	}
}

// TestWorkflowProcessDefinitionLookup_CachesParsedDefinitions proves the parse
// is memoized and the cached CARRIER is shared across calls. CheckPrerequisites
// runs on the dispatch and claim hot paths, so re-parsing the workflow YAML per
// call would be a real cost. The project read is intentionally NOT cached (a
// project's process_name can change), which this test also documents by
// asserting the getter is called every time.
//
// The carrier identity is asserted through ResolvedProcessForTask (which returns
// the cached carrier): the SAME pointer on two calls is the memoization proof,
// because a cache miss would construct a new carrier. ProcessDefinitionForTask
// cannot serve this check — it now returns a defensive COPY, so two distinct
// pointers there are the isolation behaviour, not a cache miss.
func TestWorkflowProcessDefinitionLookup_CachesParsedDefinitions(t *testing.T) {
	projects := &fakeProjectGetter{project: &model.Project{ID: "proj-5", ProcessName: model.TaskProcessName}}
	lookup := NewWorkflowProcessDefinitionLookup(projects, "")
	task := &model.Task{ID: "task-5", ProjectID: "proj-5", Status: model.TaskStatusNeedsDesign}

	_, first, err := lookup.ResolvedProcessForTask(context.Background(), task)
	if err != nil {
		t.Fatalf("first ResolvedProcessForTask: %v", err)
	}
	_, second, err := lookup.ResolvedProcessForTask(context.Background(), task)
	if err != nil {
		t.Fatalf("second ResolvedProcessForTask: %v", err)
	}
	if first != second {
		t.Error("the carrier was re-created on the second call; the parsed definition must be memoized per process name")
	}
	if projects.calls != 2 {
		t.Errorf("project getter calls = %d, want 2 (project lookup is deliberately not cached)", projects.calls)
	}
}

// TestWorkflowProcessDefinitionLookup_DefinitionForTaskIsIsolatedFromCache is
// the cache-poisoning proof. ProcessDefinitionForTask keeps its legacy
// *coreprocess.ProcessDefinition signature for bootstrap.go and
// prerequisite_policy.go, but it must NOT hand out the cached pointee: mutating
// what it returns must not change what a later ResolvedProcessForTask carrier
// reports. Against a version that returned the cached pointer this goes red.
func TestWorkflowProcessDefinitionLookup_DefinitionForTaskIsIsolatedFromCache(t *testing.T) {
	projects := &fakeProjectGetter{project: &model.Project{ID: "proj-5b", ProcessName: model.TaskProcessName}}
	lookup := NewWorkflowProcessDefinitionLookup(projects, "")
	task := &model.Task{ID: "task-5b", ProjectID: "proj-5b", Status: model.TaskStatusNeedsDesign}
	ctx := context.Background()

	mutable, err := lookup.ProcessDefinitionForTask(ctx, task)
	if err != nil {
		t.Fatalf("ProcessDefinitionForTask: %v", err)
	}
	if mutable == nil {
		t.Fatal("ProcessDefinitionForTask returned nil")
	}

	// Mutate EVERY field the carrier's accessors read, through the returned
	// definition. If any of these writes reach the cache, the assertions below
	// see it.
	mutable.Name = "poisoned-name"
	mutable.Initial = "poisoned-initial"
	mutable.States["poisoned-state"] = coreprocess.State{Name: "poisoned-state", ExecutorAction: "transform"}
	delete(mutable.States, string(model.TaskStatusNeedsDesign))
	mutable.Transitions["poisoned-from"] = []string{"poisoned-to"}
	mutable.Universal = append(mutable.Universal, "poisoned-universal")

	_, cached, err := lookup.ResolvedProcessForTask(ctx, task)
	if err != nil {
		t.Fatalf("ResolvedProcessForTask after mutation: %v", err)
	}
	if cached == nil {
		t.Fatal("ResolvedProcessForTask returned a nil carrier")
	}
	if cached.Name() != model.TaskProcessName {
		t.Errorf("cached carrier name = %q, want %q; a caller poisoned the cache through ProcessDefinitionForTask", cached.Name(), model.TaskProcessName)
	}
	if cached.Initial() == "poisoned-initial" {
		t.Error("cached carrier Initial was poisoned through ProcessDefinitionForTask")
	}
	if _, ok := cached.State("poisoned-state"); ok {
		t.Error("cached carrier gained an injected state through ProcessDefinitionForTask")
	}
	if _, ok := cached.State(string(model.TaskStatusNeedsDesign)); !ok {
		t.Error("cached carrier lost its needs_design state through ProcessDefinitionForTask")
	}
	if _, ok := cached.Transitions()["poisoned-from"]; ok {
		t.Error("cached carrier gained an injected transition through ProcessDefinitionForTask")
	}
	for _, target := range cached.Universal() {
		if target == "poisoned-universal" {
			t.Error("cached carrier gained an injected universal target through ProcessDefinitionForTask")
		}
	}

	// And the accessors themselves must be isolated too: mutating what States()
	// returns must not touch the carrier either.
	states := cached.States()
	states["poisoned-via-accessor"] = coreprocess.State{Name: "poisoned-via-accessor"}
	if _, ok := cached.State("poisoned-via-accessor"); ok {
		t.Error("cached carrier was mutated through the States() accessor's return value")
	}
}

// TestWorkflowProcessDefinitionLookup_NilTask pins the caller-contract guard.
func TestWorkflowProcessDefinitionLookup_NilTask(t *testing.T) {
	lookup := NewWorkflowProcessDefinitionLookup(&fakeProjectGetter{}, "")
	if _, err := lookup.ProcessDefinitionForTask(context.Background(), nil); err == nil {
		t.Fatal("ProcessDefinitionForTask(nil) = nil error, want error")
	}
}
