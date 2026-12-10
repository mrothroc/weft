package weftlocal

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

// TestIDFlagCoalesce_GetAcceptsBothCanonicalAndLegacy proves the handler
// coalesce: a single-entity get succeeds whether the id arrives under the
// canonical entity-qualified key (task_id/release_id/…) OR the legacy bare
// `id` key. The legacy path is the MCP wire back-compat guarantee; the
// canonical path is what the `--<entity>-id`/`--id` CLI flags now send.
func TestIDFlagCoalesce_GetAcceptsBothCanonicalAndLegacy(t *testing.T) {
	p := newLiveGuidancePlugin(t)

	proj := liveCall(t, p, "projects", map[string]any{"action": "create", "name": "Coalesce Proj"})
	projID := jsonField(t, proj, "id")

	// canonical: project_id
	byCanonical := liveCall(t, p, "projects", map[string]any{"action": "get", "project_id": projID})
	if got := jsonField(t, byCanonical, "id"); got != projID {
		t.Fatalf("get by project_id returned %q, want %q", got, projID)
	}
	// legacy: id
	byLegacy := liveCall(t, p, "projects", map[string]any{"action": "get", "id": projID})
	if got := jsonField(t, byLegacy, "id"); got != projID {
		t.Fatalf("get by legacy id returned %q, want %q", got, projID)
	}

	// tasks: canonical task_id AND legacy id
	epic := liveCall(t, p, "epics", map[string]any{"action": "create", "project_id": projID, "name": "E"})
	epicID := jsonField(t, epic, "id")
	journey := liveCall(t, p, "journeys", map[string]any{"action": "create", "epic_id": epicID, "name": "J"})
	journeyID := jsonField(t, journey, "id")
	task := liveCall(t, p, "tasks", map[string]any{"action": "create", "project_id": projID, "journey_id": journeyID, "name": "T"})
	taskID := jsonField(t, task, "id")

	byTaskID := liveCall(t, p, "tasks", map[string]any{"action": "get", "task_id": taskID})
	if got := jsonField(t, byTaskID, "id"); got != taskID {
		t.Fatalf("get by task_id returned %q, want %q", got, taskID)
	}
	byTaskLegacy := liveCall(t, p, "tasks", map[string]any{"action": "get", "id": taskID})
	if got := jsonField(t, byTaskLegacy, "id"); got != taskID {
		t.Fatalf("get by legacy id returned %q, want %q", got, taskID)
	}
}

// TestCreateResponseCreatedID asserts the create-response labeling contract:
// every create action returns a top-level `created_id` equal to the newly
// created entity's own id, distinct from any parent id it also echoes. A
// generic build script can read `.created_id` unambiguously.
func TestCreateResponseCreatedID(t *testing.T) {
	p := newLiveGuidancePlugin(t)

	proj := liveCall(t, p, "projects", map[string]any{"action": "create", "name": "P"})
	projID := jsonField(t, proj, "id")
	assertCreatedID(t, "projects", proj, projID, "")

	epic := liveCall(t, p, "epics", map[string]any{"action": "create", "project_id": projID, "name": "E"})
	epicID := jsonField(t, epic, "id")
	assertCreatedID(t, "epics", epic, epicID, projID)

	journey := liveCall(t, p, "journeys", map[string]any{"action": "create", "epic_id": epicID, "name": "J"})
	journeyID := jsonField(t, journey, "id")
	// journeys create echoes the parent epic_id alongside its own id — the
	// exact shape that caused the wrong-id extraction bug.
	assertCreatedID(t, "journeys", journey, journeyID, epicID)

	release := liveCall(t, p, "releases", map[string]any{"action": "create", "project_id": projID, "name": "R"})
	relID := jsonField(t, release, "id")
	assertCreatedID(t, "releases", release, relID, projID)

	task := liveCall(t, p, "tasks", map[string]any{"action": "create", "project_id": projID, "journey_id": journeyID, "name": "T"})
	taskID := jsonField(t, task, "id")
	assertCreatedID(t, "tasks", task, taskID, "")

	decision := liveCall(t, p, "decisions", map[string]any{
		"action": "create", "project_id": projID, "title": "D", "description": "d",
		"type": "technical", "rationale": "because", "decided_by": "human",
	})
	if _, ok := rawField(decision, "id"); ok {
		decID := jsonField(t, decision, "id")
		assertCreatedID(t, "decisions", decision, decID, "")
	}

	// designs `store` is create-shaped under another verb: the same
	// labeling contract must hold so `weft designs create` and
	// `weft designs store` responses are consistent.
	design := liveCall(t, p, "designs", testfixture.DesignInput(map[string]any{"action": "store", "task_id": taskID, "agent_id": "id-convention-author"}, "<problem_analysis>p</problem_analysis><proposed_solution>s</proposed_solution><implementation_plan>i</implementation_plan>"))
	if _, ok := rawField(design, "id"); ok {
		designID := jsonField(t, design, "id")
		assertCreatedID(t, "designs(store)", design, designID, taskID)
	} else if _, ok := rawField(design, "created_id"); ok {
		t.Fatalf("designs store: created_id present without own id\nraw: %s", design)
	}
}

// TestCreatedIDAbsentOnNonCreate asserts created_id is a create-only label: a
// get/update response must NOT carry it (it is scoped to the create chokepoint).
func TestCreatedIDAbsentOnNonCreate(t *testing.T) {
	p := newLiveGuidancePlugin(t)
	proj := liveCall(t, p, "projects", map[string]any{"action": "create", "name": "P"})
	projID := jsonField(t, proj, "id")
	got := liveCall(t, p, "projects", map[string]any{"action": "get", "project_id": projID})
	if _, ok := rawField(got, "created_id"); ok {
		t.Fatalf("get response must not carry created_id: %s", got)
	}
}

func assertCreatedID(t *testing.T, entity string, raw json.RawMessage, wantOwnID, parentID string) {
	t.Helper()
	createdID := jsonField(t, raw, "created_id")
	if createdID != wantOwnID {
		t.Fatalf("%s create: created_id=%q, want own id %q\nraw: %s", entity, createdID, wantOwnID, raw)
	}
	if parentID != "" && createdID == parentID {
		t.Fatalf("%s create: created_id equals PARENT id %q (must be the entity's own id)\nraw: %s", entity, parentID, raw)
	}
}

func jsonField(t *testing.T, raw json.RawMessage, key string) string {
	t.Helper()
	v, ok := rawField(raw, key)
	if !ok {
		t.Fatalf("response missing %q: %s", key, raw)
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		t.Fatalf("field %q not a string: %v\nraw: %s", key, err, raw)
	}
	return s
}

func rawField(raw json.RawMessage, key string) (json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, false
	}
	v, ok := m[key]
	return v, ok
}
