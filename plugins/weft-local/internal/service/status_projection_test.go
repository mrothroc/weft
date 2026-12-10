package service

import (
	"testing"

	"wefthq.dev/weft/core/process"
	hostprocess "wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestWorkflowStatusProjectionUsesMarker(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	// The explicit status differs from the action's inferred role; opaque names
	// also prove this is not an alias-name table or a state-name inference.
	def, err := process.ParseProcessYAML([]byte(`process: {name: opaque}
initial: opaque_route
states:
 - {name: opaque_route, executor_action: implement, status_projection: needs_design}
 - {name: plain_observation, status_projection: claimed}
`))
	if err != nil {
		t.Fatal(err)
	}
	intents, err := workflowStateIntents(def)
	if err != nil {
		t.Fatal(err)
	}
	if intents["opaque_route"] != model.TaskStatusNeedsDesign || intents["plain_observation"] != model.TaskStatusClaimed {
		t.Fatalf("projection marker ignored: %v", intents)
	}
}

func TestWorkflowStatusProjectionRejectsPublicRouteNameAndUnknownTarget(t *testing.T) {
	for _, declaration := range []string{
		"{name: claimed, status_projection: in_progress}",
		"{name: opaque_route, status_projection: absent}",
		"{name: opaque_route, status_projection: opaque_route}",
	} {
		t.Run(declaration, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			def, err := process.ParseProcessYAML([]byte("process: {name: opaque}\ninitial: claimed\nstates:\n - " + declaration + "\n"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = workflowStateIntents(def); err == nil {
				t.Fatal("invalid plugin projection accepted", declaration)
			}
		})
	}
}

func TestResolvedRouteIsNotAValidTaskStatus(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	svc, store := newPluginTestTaskService(t)
	project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "projection", ProcessName: "projection-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := hostprocess.NewProcessResolver(t.Context(), t.TempDir(), hostprocess.NewProcessProviderFromMap(map[string][]byte{"projection-fixture": []byte(`process: {name: projection-fixture}
initial: todo
states:
 - {name: todo}
 - {name: in_progress, executor_action: implement}
 - {name: opaque_route, status_projection: in_progress, executor_action: implement}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: todo, to: [opaque_route, in_progress]}
 - {from: opaque_route, to: [completed]}
 - {from: in_progress, to: [completed]}
`)}))
	if err != nil {
		t.Fatal(err)
	}
	WithProcessResolver(resolver)(svc)
	task := &model.Task{ProjectID: project.ID}
	resolved, err := svc.resolveProcessForTask(t.Context(), task)
	if err != nil || resolved == nil {
		t.Fatalf("fixture did not resolve: %v", err)
	}
	if !svc.isValidStatus(t.Context(), task, model.TaskStatusInProgress) {
		t.Fatal("canonical status refused")
	}
	if svc.isValidStatus(t.Context(), task, model.TaskStatus("opaque_route")) {
		t.Fatal("resolved route accepted as a task status")
	}
	created, err := svc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "guarded route"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.TransitionTask(t.Context(), created.ID, TaskTransitionCommand{Status: model.TaskStatus("opaque_route"), Force: true}); err == nil {
		t.Fatal("forced task mutation persisted a route status")
	}
	saved, err := svc.Get(t.Context(), created.ID)
	if err != nil || saved.Status != model.TaskStatusTodo {
		t.Fatalf("route refusal changed stored task: %+v %v", saved, err)
	}

}
