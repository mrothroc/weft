package runtimeexecutor

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// captureLogs redirects the package-level slog default to a buffer for the
// duration of the test — the capture idiom already used elsewhere in the
// weft-local plugin (see embeddedstorage / sharedhandlers tests).
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prior) })
	return &buf
}

func hydratorForAC(ac string) *SDLCHydrator {
	return &SDLCHydrator{store: &mockSDLCStore{
		tasks:    map[string]*model.Task{"t1": {ID: "t1", Status: model.TaskStatusTodo, AcceptanceCriteria: ac}},
		projects: map[string]*model.Project{},
		releases: map[string]*model.Release{},
		designs:  map[string]*model.Design{},
		deps:     map[string][]model.TaskDependency{},
	}}
}

// TestSDLCHydrator_ParseStepsThreeStates pins how hydration routes the three
// ParseSteps states. State 3 must not fail hydration and must not present as
// state 1: verification stays empty, and the misunderstanding is logged.
func TestSDLCHydrator_ParseStepsThreeStates(t *testing.T) {
	const numbered = "1. The gate refuses X.\n2. make check green."

	t.Run("state3 numbered prose warns, stays empty, succeeds", func(t *testing.T) {
		buf := captureLogs(t)
		quest, err := hydratorForAC(numbered).Hydrate(context.Background(), map[string]any{"task_id": "t1"})
		if err != nil {
			t.Fatalf("Hydrate: %v (state 3 must not fail hydration)", err)
		}
		if len(quest.Verification) != 0 {
			t.Errorf("Verification = %+v, want empty on state 3", quest.Verification)
		}
		logged := buf.String()
		if !strings.Contains(logged, "acceptance criteria present, zero verification steps parsed") {
			t.Errorf("warning not emitted; log = %q", logged)
		}
		if !strings.Contains(logged, "task_id=t1") {
			t.Errorf("warning does not name the task id; log = %q", logged)
		}
	})

	t.Run("state1 empty emits no warning", func(t *testing.T) {
		buf := captureLogs(t)
		quest, err := hydratorForAC("").Hydrate(context.Background(), map[string]any{"task_id": "t1"})
		if err != nil {
			t.Fatalf("Hydrate: %v", err)
		}
		if len(quest.Verification) != 0 {
			t.Errorf("Verification = %+v, want empty on state 1", quest.Verification)
		}
		if got := buf.String(); got != "" {
			t.Errorf("state 1 emitted a log, want none: %q", got)
		}
	})

	t.Run("state2 sectioned yields steps and no warning", func(t *testing.T) {
		buf := captureLogs(t)
		quest, err := hydratorForAC("**Behavioral:**\n- go test ./... passes\n").Hydrate(context.Background(), map[string]any{"task_id": "t1"})
		if err != nil {
			t.Fatalf("Hydrate: %v", err)
		}
		if len(quest.Verification) != 1 {
			t.Fatalf("Verification = %+v, want 1 step", quest.Verification)
		}
		if got := buf.String(); got != "" {
			t.Errorf("state 2 emitted a log, want none: %q", got)
		}
	})
}
