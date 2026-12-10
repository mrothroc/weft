package weftlocal

import (
	"context"
	"encoding/json"
	"testing"
)

// These tests were COMMITTED FIRST as characterization of today's behaviour
// (commit af20959eb) and are INVERTED here by the fix commit. That ordering is
// the proof that the fix changes behaviour rather than restating it: each
// assertion below formerly pinned the fall-through.
//
// WHAT WAS PINNED BEFORE -> WHAT IS PINNED NOW (per case):
//
//   - absent  : row(s) returned, success, no error  -> INVALID_PARAMS naming the field
//   - empty   : row(s) returned, success, no error  -> INVALID_PARAMS naming the field
//   - whitespace: empty list (whitespace scoped the store query)  -> INVALID_PARAMS naming the field
//
// The seeding is kept: it proves the refusal happens BEFORE the store is
// touched, so a refused request cannot return the unscoped list-all that an
// absent id used to produce.
//
// Handlers are called through HandleRequest over a temp store from testPlugin —
// never ~/.weft.

// --- tasks.list_deps --------------------------------------------------------

func TestRequiredIDCharacterization_TasksListDeps(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	projectID := charProject(t, p, ctx)

	// Seed two dependency edges across three tasks, so an unscoped list would
	// visibly return them.
	taskA := charCreate(t, p, ctx, "tasks", map[string]any{"action": "create", "project_id": projectID, "name": "A"})
	taskB := charCreate(t, p, ctx, "tasks", map[string]any{"action": "create", "project_id": projectID, "name": "B"})
	taskC := charCreate(t, p, ctx, "tasks", map[string]any{"action": "create", "project_id": projectID, "name": "C"})
	charCall(t, p, ctx, "tasks", map[string]any{"action": "add_dep", "task_id": taskA, "depends_on_task_id": taskB})
	charCall(t, p, ctx, "tasks", map[string]any{"action": "add_dep", "task_id": taskC, "depends_on_task_id": taskA})

	for _, tc := range []struct {
		name  string
		field string
		value any
	}{
		{name: "absent"},
		{name: "empty", field: "task_id", value: ""},
		{name: "whitespace", field: "task_id", value: "   "},
		{name: "null", field: "task_id", value: nil},
		{name: "empty-alias", field: "id", value: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, direction := range []struct {
				name  string
				value string
			}{
				{name: "default"},
				{name: "blocked_by", value: "blocked_by"},
				{name: "blocks", value: "blocks"},
				{name: "all", value: "all"},
			} {
				t.Run(direction.name, func(t *testing.T) {
					payload := map[string]any{"action": "list_deps"}
					if tc.field != "" {
						payload[tc.field] = tc.value
					}
					if direction.value != "" {
						payload["direction"] = direction.value
					}
					raw, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, payload))
					if err == nil {
						var edges []json.RawMessage
						if err := json.Unmarshal(raw, &edges); err != nil {
							t.Fatalf("decode unexpected success: %v", err)
						}
						t.Fatalf("want INVALID_PARAMS naming task_id, got success with %d edges", len(edges))
					}
					assertInvalidParamsNames(t, err, "task_id")
				})
			}
		})
	}
}

// --- releases.list_deps -----------------------------------------------------

func TestRequiredIDCharacterization_ReleasesListDeps(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	projectID := charProject(t, p, ctx)

	relA := charCreate(t, p, ctx, "releases", map[string]any{"action": "create", "project_id": projectID, "name": "relA"})
	relB := charCreate(t, p, ctx, "releases", map[string]any{"action": "create", "project_id": projectID, "name": "relB"})
	charCall(t, p, ctx, "releases", map[string]any{"action": "add_dep", "release_id": relA, "depends_on_release_id": relB})

	for _, tc := range []struct {
		name  string
		value string
		omit  bool
	}{
		{name: "absent", omit: true},
		{name: "empty", value: ""},
		{name: "whitespace", value: "   "},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			payload := map[string]any{"action": "list_deps"}
			if !tc.omit {
				payload["release_id"] = tc.value
			}
			_, err := p.HandleRequest(ctx, "releases", mustMarshal(t, payload))
			// formerly: expected success returning the single seeded edge.
			assertInvalidParamsNames(t, err, "release_id")
		})
	}
}

// --- tasks.list_work_logs ---------------------------------------------------

func TestRequiredIDCharacterization_TasksListWorkLogs(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	projectID := charProject(t, p, ctx)

	// Work logs are a lifecycle side-effect: claim writes one, log_progress
	// writes another. Seed two tasks so an unscoped dump would span BOTH.
	taskA := charCreate(t, p, ctx, "tasks", map[string]any{"action": "create", "project_id": projectID, "name": "A"})
	taskB := charCreate(t, p, ctx, "tasks", map[string]any{"action": "create", "project_id": projectID, "name": "B"})
	for _, id := range []string{taskA, taskB} {
		charCall(t, p, ctx, "tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": "char-agent"})
		charCall(t, p, ctx, "tasks", map[string]any{"action": "log_progress", "task_id": id, "agent_id": "char-agent", "percentage": 10, "notes": "char"})
	}

	for _, tc := range []struct {
		name  string
		value string
		omit  bool
	}{
		{name: "absent", omit: true},
		{name: "empty", value: ""},
		{name: "whitespace", value: "   "},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			payload := map[string]any{"action": "list_work_logs"}
			if !tc.omit {
				payload["task_id"] = tc.value
			}
			_, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, payload))
			// formerly: expected success returning all 4 seeded work logs across
			// both task ids.
			assertInvalidParamsNames(t, err, "task_id")
		})
	}
}
