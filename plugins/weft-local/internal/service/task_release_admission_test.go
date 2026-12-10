package service

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestActiveWorkflowReleaseAdmissionBindings(t *testing.T) {
	def, err := NewWorkflowProcessDefinitionLookup(nil, "").ProcessDefinitionForTask(t.Context(), &model.Task{})
	if err != nil {
		t.Fatal(err)
	}
	missing := func(def *process.ProcessDefinition) []string {
		t.Helper()
		roles, err := workflowStateIntents(def)
		if err != nil {
			t.Fatal(err)
		}
		var result []string
		for from := range def.States {
			targets := slices.Clone(def.Transitions[from])
			for _, to := range def.Universal {
				if from != to && !slices.Contains(targets, to) {
					targets = append(targets, to)
				}
			}
			for _, to := range targets {
				role := roles[to]
				if role != model.TaskStatusClaimed && role != model.TaskStatusInProgress {
					continue
				}
				if !slices.Contains(MatchingPreconditionChecks(def.Preconditions, from, to), "release_in_progress") {
					result = append(result, from+" -> "+to)
				}
			}
		}
		slices.Sort(result)
		return result
	}
	if gaps := missing(def); len(gaps) != 0 {
		t.Errorf("missing release_in_progress bindings: %v", gaps)
	}
	active, err := os.ReadFile("../../../../.weft/process.yaml")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0o700); err != nil {
		t.Fatal(err)
	}
	project, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = project.Close() })
	if err := project.WriteFile(".weft/process.yaml", active, 0o600); err != nil {
		t.Fatal(err)
	}
	tier1, err := NewWorkflowProcessDefinitionLookup(nil, root).ProcessDefinitionForTask(t.Context(), &model.Task{})
	if err != nil {
		t.Fatal(err)
	}
	if tier1.Name != "weft-development" {
		t.Fatalf("resolved %q instead of active project workflow", tier1.Name)
	}
	if gaps := missing(tier1); len(gaps) != 0 {
		t.Errorf("active project workflow missing release_in_progress bindings: %v", gaps)
	}
	for _, state := range []process.State{
		{Name: "new_owner", StatusProjection: "claimed"},
		{Name: "new_executor", ExecutorAction: "transform"},
	} {
		def.States[state.Name] = state
		def.Transitions[def.Initial] = append(def.Transitions[def.Initial], state.Name)
		if gaps := missing(def); !slices.Contains(gaps, def.Initial+" -> "+state.Name) {
			t.Errorf("missing binding for new role %q escaped detection: %v", state.Name, gaps)
		}
	}
}
