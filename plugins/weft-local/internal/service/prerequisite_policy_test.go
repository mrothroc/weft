package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

type fakePrerequisiteReleaseStore struct {
	release *model.Release
	err     error
}

func (s fakePrerequisiteReleaseStore) GetRelease(context.Context, string) (*model.Release, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.release, nil
}

type fakePrerequisiteProcessDefinitionLookup struct {
	definition *coreprocess.ProcessDefinition
	err        error
}

func (l fakePrerequisiteProcessDefinitionLookup) ProcessDefinitionForTask(context.Context, *model.Task) (*coreprocess.ProcessDefinition, error) {
	return l.definition, l.err
}

func realSoftwareEngineeringDefinition(t *testing.T) *coreprocess.ProcessDefinition {
	t.Helper()

	data, err := workflows.Read(model.TaskProcessName)
	if err != nil {
		t.Fatalf("workflows.Read(%q): %v", model.TaskProcessName, err)
	}
	definition, err := coreprocess.ParseProcessYAML(data)
	if err != nil {
		t.Fatalf("ParseProcessYAML(%q): %v", model.TaskProcessName, err)
	}
	return definition
}

// TestSDLCPrerequisitePolicy_NilTask_Errors pins that a nil task is rejected
// with an invalid-argument error rather than panicking on a nil dereference of
// task.Status / task.ReleaseID.
func TestSDLCPrerequisitePolicy_NilTask_Errors(t *testing.T) {
	policy := NewSDLCPrerequisitePolicy()

	result, err := policy.CheckPrerequisites(context.Background(), nil, false)
	if err == nil {
		t.Fatal("CheckPrerequisites(nil task) = nil error, want error")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("CheckPrerequisites(nil task) err = %v, want errors.Is(..., ErrInvalid)", err)
	}
	if result.MayBegin {
		t.Fatalf("CheckPrerequisites(nil task) MayBegin = true, want false")
	}
}

// TestSDLCPrerequisitePolicy_NeedsDesign_Blocks pins the no-definition
// fail-closed fallback, not the general needs_design rule. A caller that cannot
// resolve claimability must preserve the legacy block and structured primer
// reference rather than guessing that design work may begin.
func TestSDLCPrerequisitePolicy_NeedsDesign_Blocks(t *testing.T) {
	policy := NewSDLCPrerequisitePolicy()
	task := &model.Task{ID: "task-needs-design", Status: model.TaskStatusNeedsDesign}

	result, err := policy.CheckPrerequisites(context.Background(), task, false)
	if err != nil {
		t.Fatalf("CheckPrerequisites: %v", err)
	}
	if result.MayBegin {
		t.Error("MayBegin = true, want false for needs_design task")
	}
	if len(result.RequiredPrimers) != 1 {
		t.Fatalf("RequiredPrimers length = %d, want 1", len(result.RequiredPrimers))
	}
	got := result.RequiredPrimers[0]
	if got.Type != "design" || got.State != "approved" {
		t.Errorf("primer = %+v, want {Type:design, State:approved}", got)
	}
	if !strings.Contains(result.Reason, "requires approved design") {
		t.Errorf("Reason = %q, want substring 'requires approved design'", result.Reason)
	}
	if !strings.Contains(result.Reason, task.ID) {
		t.Errorf("Reason should mention task ID %q, got %q", task.ID, result.Reason)
	}
}

func TestSDLCPrerequisitePolicy_DesignStage_ClaimableForDesignWork(t *testing.T) {
	policy := NewSDLCPrerequisitePolicy(
		WithPrerequisiteProcessDefinitions(fakePrerequisiteProcessDefinitionLookup{
			definition: realSoftwareEngineeringDefinition(t),
		}))
	task := &model.Task{ID: "task-design-work", Status: model.TaskStatusNeedsDesign}

	result, err := policy.CheckPrerequisites(context.Background(), task, false)
	if err != nil {
		t.Fatalf("CheckPrerequisites: %v", err)
	}
	if !result.MayBegin {
		t.Fatalf("MayBegin = false, want true for claimable design work; reason=%q", result.Reason)
	}
	if len(result.RequiredPrimers) != 1 {
		t.Fatalf("RequiredPrimers = %+v, want [{Type:design State:approved}]", result.RequiredPrimers)
	}
	if got := result.RequiredPrimers[0]; got.Type != "design" || got.State != "approved" {
		t.Fatalf("RequiredPrimers[0] = %+v, want {Type:design State:approved}", got)
	}
	if result.Reason != "" {
		t.Fatalf("Reason = %q, want empty for allowed design work", result.Reason)
	}
}

func TestSDLCPrerequisitePolicy_DesignStage_NotClaimable_StillBlocks(t *testing.T) {
	definition, err := coreprocess.ParseProcessYAML([]byte(`
process:
  name: non-claimable-design
states:
  - name: needs_design
    executor_action: design
initial: needs_design
`))
	if err != nil {
		t.Fatalf("ParseProcessYAML: %v", err)
	}
	policy := NewSDLCPrerequisitePolicy(
		WithPrerequisiteProcessDefinitions(fakePrerequisiteProcessDefinitionLookup{definition: definition}))
	task := &model.Task{ID: "task-non-claimable-design", Status: model.TaskStatusNeedsDesign}

	result, err := policy.CheckPrerequisites(context.Background(), task, false)
	if err != nil {
		t.Fatalf("CheckPrerequisites: %v", err)
	}
	if result.MayBegin {
		t.Fatal("MayBegin = true, want false for non-claimable design stage")
	}
	if len(result.RequiredPrimers) != 1 {
		t.Fatalf("RequiredPrimers = %+v, want approved design primer", result.RequiredPrimers)
	}
}

func TestSDLCPrerequisitePolicy_NoDefinitionLookup_FailsClosed(t *testing.T) {
	policy := NewSDLCPrerequisitePolicy()
	task := &model.Task{ID: "task-fail-closed", Status: model.TaskStatusNeedsDesign}

	result, err := policy.CheckPrerequisites(context.Background(), task, false)
	if err != nil {
		t.Fatalf("CheckPrerequisites: %v", err)
	}
	if result.MayBegin {
		t.Fatal("MayBegin = true, want false without a process-definition lookup")
	}
	if len(result.RequiredPrimers) != 1 {
		t.Fatalf("RequiredPrimers = %+v, want approved design primer", result.RequiredPrimers)
	}
	wantReason := "task task-fail-closed requires approved design before implementation; current status is needs_design"
	if result.Reason != wantReason {
		t.Fatalf("Reason = %q, want exact legacy reason %q", result.Reason, wantReason)
	}
}

func TestSDLCPrerequisitePolicy_NonDesignStates_UnaffectedWithDefinition(t *testing.T) {
	policy := NewSDLCPrerequisitePolicy(
		WithPrerequisiteProcessDefinitions(fakePrerequisiteProcessDefinitionLookup{
			definition: realSoftwareEngineeringDefinition(t),
		}))

	for _, status := range []model.TaskStatus{
		model.TaskStatusTodo,
		model.TaskStatusReadyForImplementation,
		model.TaskStatusInProgress,
	} {
		t.Run(string(status), func(t *testing.T) {
			task := &model.Task{ID: "task-" + string(status), Status: status}
			result, err := policy.CheckPrerequisites(context.Background(), task, false)
			if err != nil {
				t.Fatalf("CheckPrerequisites: %v", err)
			}
			if !result.MayBegin {
				t.Fatalf("MayBegin = false, want true for %s; reason=%q", status, result.Reason)
			}
			if len(result.RequiredPrimers) != 0 {
				t.Fatalf("RequiredPrimers = %+v, want empty for %s", result.RequiredPrimers, status)
			}
		})
	}
}

func TestSDLCPrerequisitePolicy_DesignStage_ReleaseBlockPreservesRequiredPrimers(t *testing.T) {
	policy := NewSDLCPrerequisitePolicy(
		WithPrerequisiteReleaseStore(fakePrerequisiteReleaseStore{
			release: &model.Release{ID: "rel-design", Status: "planned"},
		}),
		WithPrerequisiteProcessDefinitions(fakePrerequisiteProcessDefinitionLookup{
			definition: realSoftwareEngineeringDefinition(t),
		}))
	task := &model.Task{
		ID:        "task-design-release",
		Status:    model.TaskStatusNeedsDesign,
		ReleaseID: "rel-design",
	}

	result, err := policy.CheckPrerequisites(context.Background(), task, false)
	if err != nil {
		t.Fatalf("CheckPrerequisites: %v", err)
	}
	if result.MayBegin {
		t.Fatal("MayBegin = true, want release-in-progress rejection")
	}
	if len(result.RequiredPrimers) != 1 {
		t.Fatalf("RequiredPrimers = %+v, want approved design primer on release rejection", result.RequiredPrimers)
	}
}

func TestSDLCPrerequisitePolicy_DefinitionResolutionFailure_FailsClosed(t *testing.T) {
	tests := []struct {
		name   string
		lookup fakePrerequisiteProcessDefinitionLookup
	}{
		{name: "lookup error", lookup: fakePrerequisiteProcessDefinitionLookup{err: errors.New("lookup unavailable")}},
		{name: "nil definition", lookup: fakePrerequisiteProcessDefinitionLookup{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy := NewSDLCPrerequisitePolicy(WithPrerequisiteProcessDefinitions(tt.lookup))
			task := &model.Task{ID: "task-resolution-failure", Status: model.TaskStatusNeedsDesign}

			result, err := policy.CheckPrerequisites(context.Background(), task, false)
			if err != nil {
				t.Fatalf("CheckPrerequisites propagated definition resolution error: %v", err)
			}
			if result.MayBegin {
				t.Fatal("MayBegin = true, want fail-closed legacy block")
			}
			if len(result.RequiredPrimers) != 1 {
				t.Fatalf("RequiredPrimers = %+v, want approved design primer", result.RequiredPrimers)
			}
		})
	}
}

// TestSDLCPrerequisitePolicy_ReadyForImplementation_Allows verifies the
// unblock path: once the task has moved to ready_for_implementation, the
// policy allows the work session to begin.
func TestSDLCPrerequisitePolicy_ReadyForImplementation_Allows(t *testing.T) {
	policy := NewSDLCPrerequisitePolicy()
	task := &model.Task{ID: "task-ready", Status: model.TaskStatusReadyForImplementation}

	result, err := policy.CheckPrerequisites(context.Background(), task, false)
	if err != nil {
		t.Fatalf("CheckPrerequisites: %v", err)
	}
	if !result.MayBegin {
		t.Errorf("MayBegin = false, want true for ready_for_implementation task; reason=%q", result.Reason)
	}
	if len(result.RequiredPrimers) != 0 {
		t.Errorf("RequiredPrimers = %+v, want empty for allow path", result.RequiredPrimers)
	}
}

// TestSDLCPrerequisitePolicy_Todo_Allows covers the path where the task
// never required design ceremony — it started in todo. The SDLC policy
// allows the session to begin with no primer requirement.
func TestSDLCPrerequisitePolicy_Todo_Allows(t *testing.T) {
	policy := NewSDLCPrerequisitePolicy()
	task := &model.Task{ID: "task-todo", Status: model.TaskStatusTodo}

	result, err := policy.CheckPrerequisites(context.Background(), task, false)
	if err != nil {
		t.Fatalf("CheckPrerequisites: %v", err)
	}
	if !result.MayBegin {
		t.Errorf("MayBegin = false, want true for todo task; reason=%q", result.Reason)
	}
	if len(result.RequiredPrimers) != 0 {
		t.Errorf("RequiredPrimers = %+v, want empty for todo task", result.RequiredPrimers)
	}
}

// TestSDLCPrerequisitePolicy_Force_Bypass verifies the emergency-bypass path:
// when the caller explicitly forces (e.g. CLI --force), the policy allows
// the work session even on a needs_design task.
func TestSDLCPrerequisitePolicy_Force_Bypass(t *testing.T) {
	policy := NewSDLCPrerequisitePolicy()
	task := &model.Task{ID: "task-force", Status: model.TaskStatusNeedsDesign}

	result, err := policy.CheckPrerequisites(context.Background(), task, true)
	if err != nil {
		t.Fatalf("CheckPrerequisites: %v", err)
	}
	if !result.MayBegin {
		t.Errorf("MayBegin = false despite force=true; reason=%q", result.Reason)
	}
}

func TestSDLCPrerequisitePolicy_ReleaseInProgress(t *testing.T) {
	ctx := context.Background()
	task := &model.Task{ID: "task-release", Status: model.TaskStatusTodo, ReleaseID: "rel-1"}

	tests := []struct {
		name             string
		policy           *SDLCPrerequisitePolicy
		force            bool
		mayBegin         bool
		wantReasonSubstr string
	}{
		{
			name: "planned release blocks",
			policy: NewSDLCPrerequisitePolicy(
				WithPrerequisiteReleaseStore(fakePrerequisiteReleaseStore{
					release: &model.Release{ID: "rel-1", Status: "planned"},
				})),
			mayBegin: false,
		},
		{
			name: "in progress release allows",
			policy: NewSDLCPrerequisitePolicy(
				WithPrerequisiteReleaseStore(fakePrerequisiteReleaseStore{
					release: &model.Release{ID: "rel-1", Status: "in_progress"},
				})),
			mayBegin: true,
		},
		{
			name: "force bypasses release gate",
			policy: NewSDLCPrerequisitePolicy(
				WithPrerequisiteReleaseStore(fakePrerequisiteReleaseStore{
					release: &model.Release{ID: "rel-1", Status: "planned"},
				})),
			force:    true,
			mayBegin: true,
		},
		{
			// Store-less policy: a release-bound task is INTENTIONALLY
			// ALLOWED when no release store is wired. The store-less
			// SDLCPrerequisitePolicy is a design-primer-only policy that
			// skips the release-in-progress check by contract; production
			// enforces release-in-progress via the store-backed protocol
			// policy and process preconditions. Decision:
			// cfce38b2-61d5-4856-b9d1-fdd8aabd09dd. Do NOT change this to
			// fail-closed — that was tried (CL5 R4 item 2) and reverted.
			name:     "store-less policy intentionally allows when release store is nil — design-primer-only contract",
			policy:   NewSDLCPrerequisitePolicy(),
			mayBegin: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := tt.policy.CheckPrerequisites(ctx, task, tt.force)
			if err != nil {
				t.Fatalf("CheckPrerequisites: %v", err)
			}
			if result.MayBegin != tt.mayBegin {
				t.Fatalf("MayBegin = %v, want %v; reason=%q", result.MayBegin, tt.mayBegin, result.Reason)
			}
			if !tt.mayBegin {
				if result.Reason == "" {
					t.Fatal("blocked result has empty reason")
				}
				if len(result.RequiredPrimers) != 0 {
					t.Fatalf("RequiredPrimers = %+v, want none for release gate", result.RequiredPrimers)
				}
				if tt.wantReasonSubstr != "" && !strings.Contains(result.Reason, tt.wantReasonSubstr) {
					t.Fatalf("Reason = %q, want substring %q", result.Reason, tt.wantReasonSubstr)
				}
			}
		})
	}
}

func TestSDLCPrerequisitePolicy_ReleaseGetterErrorBlocks(t *testing.T) {
	getterErr := errors.New("release store unavailable")
	policy := NewSDLCPrerequisitePolicy(
		WithPrerequisiteReleaseStore(fakePrerequisiteReleaseStore{err: getterErr}))
	task := &model.Task{ID: "task-release-error", Status: model.TaskStatusTodo, ReleaseID: "rel-err"}

	result, err := policy.CheckPrerequisites(context.Background(), task, false)
	if err != nil {
		t.Fatalf("CheckPrerequisites: %v", err)
	}
	if result.MayBegin {
		t.Fatal("MayBegin = true, want false when release getter fails")
	}
	if !strings.Contains(result.Reason, getterErr.Error()) {
		t.Fatalf("Reason = %q, want getter error", result.Reason)
	}
}

// TestSDLCPrerequisitePolicy_ImplementsCoreInterface is a compile-time guard
// that the plugin's SDLC concrete satisfies the core service interface. If a
// future contributor renames a method or shifts a parameter type, this fails
// to compile rather than silently dropping the policy at runtime.
func TestSDLCPrerequisitePolicy_ImplementsCoreInterface(t *testing.T) {
	var _ PrerequisitePolicy = (*SDLCPrerequisitePolicy)(nil)
}
