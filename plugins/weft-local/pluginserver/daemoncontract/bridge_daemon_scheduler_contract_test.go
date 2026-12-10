package daemoncontract_test

import (
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/internal/daemon"
)

// These tests pin the shared public scheduler records against literal JSON keys.
// Hydration remains a host concern; protocol records grant no queue authority.

func TestSchedulerContract_LeaseShape(t *testing.T) {
	t.Parallel()
	lease := daemonproto.SchedulerWorkLease{
		LeaseToken: "lt",
		Item: daemonproto.WorkItem{
			Key:      "t1",
			Kind:     "weftlocal.sdlc-task",
			Priority: 2,
			Payload:  json.RawMessage(`{}`),
			Metadata: map[string]string{"task_id": "t1"},
		},
		ExpiresAt: time.Now(),
		Attempt:   1,
	}
	assertKeys(t, jsonKeys(t, lease), []string{
		"version", "acquisition", "lease_token", "item", "expires_at", "attempt",
	})
}

func TestSchedulerContract_WorkItemShape(t *testing.T) {
	t.Parallel()
	// WorkItem carries an Engine omitempty field; a fully populated value renders
	// all keys the host expects.
	item := daemonproto.WorkItem{
		Key:      "t1",
		Kind:     "weftlocal.sdlc-task",
		Engine:   "claude",
		Priority: 2,
		Payload:  json.RawMessage(`{}`),
		Metadata: map[string]string{"task_id": "t1"},
	}
	assertKeys(t, jsonKeys(t, item), []string{
		"key", "kind", "engine", "priority", "payload", "metadata",
	})
}

func TestSchedulerContract_HydratedWorkPayloadShape(t *testing.T) {
	t.Parallel()
	// Fully populated so omitempty fields render.
	payload := hostHydratedWorkPayload{
		Schema:   daemon.HydratedWorkPayloadSchema,
		TaskID:   "t1",
		ScopeID:  "scope-1",
		Priority: "high",
		Quest:    nil, // key still renders (no omitempty)
		Decision: hostHydratedLeaseDecision{
			Mode:                 "queue_selection",
			FrontierIDs:          []string{"scope-1"},
			Selector:             "scheduler.SelectWork",
			DependencyChecked:    true,
			PreconditionsChecked: false,
			GatesChecked:         false,
		},
	}
	assertKeys(t, jsonKeys(t, payload), []string{
		"schema", "task_id", "scope_id", "priority", "quest", "decision",
	})
	assertKeys(t, jsonKeys(t, payload.Decision), []string{
		"mode", "frontier_ids", "selector", "dependency_checked",
		"preconditions_checked", "gates_checked",
	})
}

func TestSchedulerContract_ParamAndResultShapes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		v    any
		want []string
	}{
		{"lease_params", daemonproto.SchedulerLeaseParams{Version: 1, Window: daemonproto.FrontierWindow{IDs: []string{"r"}}}, []string{"version", "window"}},
		{"lease_token", daemonproto.SchedulerLeaseTokenParams{Version: 1}, []string{"version", "acquisition"}},
		{"fail", daemonproto.SchedulerFailParams{Version: 1, Reason: "r"}, []string{"version", "acquisition", "effect_id", "command_digest", "reason"}},
		{"nack", daemonproto.SchedulerNackParams{Version: 1, Reason: "r"}, []string{"version", "acquisition", "reason"}},
		{"extend_params", daemonproto.SchedulerExtendParams{Version: 1, By: time.Minute}, []string{"version", "acquisition", "by"}},
		{"extend_result", daemonproto.SchedulerExtendResult{Version: 1, ExpiresAt: time.Now()}, []string{"version", "acquisition", "expires_at"}},
		{"scope_result", daemonproto.SchedulerScopeResult{FrontierIDs: []string{"r"}}, []string{"frontier_ids"}},
		{"on_item_complete_params", daemonproto.SchedulerOnItemCompleteParams{ItemKey: "t", ScopeID: "r"}, []string{"item_key", "scope_id"}},
		{"on_item_complete_result", daemonproto.SchedulerOnItemCompleteResult{ScopeChanged: true, FrontierIDs: []string{"r"}}, []string{"scope_changed", "frontier_ids"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertKeys(t, jsonKeys(t, tc.v), tc.want)
		})
	}
}

// TestSchedulerContract_FrontierWindowShape pins the neutral FrontierWindow JSON
// (ids is omitempty: an empty window must serialize to {} so the plugin treats
// it as the all-open-tasks scope).
func TestSchedulerContract_FrontierWindowShape(t *testing.T) {
	t.Parallel()
	empty := daemonproto.FrontierWindow{}
	if got := mustMarshal(t, empty); got != "{}" {
		t.Fatalf("empty FrontierWindow = %s, want {} (ids omitempty so empty window means all-open scope)", got)
	}
	populated := daemonproto.FrontierWindow{IDs: []string{"r1"}}
	assertKeys(t, jsonKeys(t, populated), []string{"ids"})
}

func mustMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}
