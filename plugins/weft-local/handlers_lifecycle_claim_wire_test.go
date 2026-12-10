package weftlocal

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestTaskLifecycleClaimWire(t *testing.T) {
	for _, tc := range []struct {
		name        string
		needsDesign bool
		approved    bool
		enforce     bool
		outcome     string
	}{
		{name: "needs_design_observe", needsDesign: true, outcome: "NOT_APPLICABLE"},
		{name: "todo_observe", outcome: "NOT_APPLICABLE"},
		{name: "needs_design_enforce", needsDesign: true, enforce: true, outcome: "NOT_APPLICABLE"},
		{name: "todo_enforce", enforce: true, outcome: "NOT_APPLICABLE"},
		{name: "match", approved: true, enforce: true, outcome: "MATCH"},
		{name: "mismatch_observe", approved: true, outcome: "MISMATCH"},
		{name: "stale_authority", approved: true, enforce: true, outcome: "NOT_APPLICABLE"},
		{name: "waived", approved: true, enforce: true, outcome: "WAIVED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := b4HandlerStore(t)
			var opts []Option
			if tc.enforce {
				opts = append(opts, WithClaimAuthorshipEnforcement())
			}
			p := b4HandlerPlugin(t, store, opts...)
			project := liveProjectID(t, p)
			var id string
			if tc.approved {
				id = seedApprovedDesign(t, p, store, project, "author")
			} else {
				id = liveTaskID(t, p, project, "", "wire claim", tc.needsDesign)
				want := "todo"
				if tc.needsDesign {
					want = "needs_design"
				}
				if got := b4HandlerGet(t, store, id).Status; string(got) != want {
					t.Fatalf("initial status=%s, want %s", got, want)
				}
			}
			if tc.name == "stale_authority" {
				// Invalidate the attestation by changing the recorded author in this temporary store.
				res, err := store.DB().ExecContext(context.Background(), "UPDATE designs SET author = '' WHERE task_id = ?", id)
				if err != nil {
					t.Fatal(err)
				}
				if n, err := res.RowsAffected(); err != nil || n != 1 {
					t.Fatalf("historical fixture rows=%d err=%v", n, err)
				}
			}
			actor := "executor"
			if tc.outcome == "MATCH" {
				actor = "author"
			}
			args := map[string]any{"action": "claim", "task_id": id, "agent_id": actor}
			if tc.outcome == "WAIVED" {
				args["design_cleared_by"] = "coordinator"
				args["design_cleared_reason"] = "author unavailable"
			}
			raw := liveCall(t, p, "tasks", args)
			response := lifecycleResponseObject(t, raw)
			requireClaimWireSummary(t, response, tc.outcome)
			for key, want := range map[string]string{"id": id, "status": "claimed", "claimed_by": actor} {
				var got string
				if err := json.Unmarshal(response[key], &got); err != nil || got != want {
					t.Fatalf("%s=%q, want %q (err=%v)", key, got, want, err)
				}
			}
			if g := lifecycleResponseObject(t, response["pattern_guidance"]); g["required_actions"] == nil {
				t.Fatal("claim summary displaced pattern_guidance.required_actions")
			}
		})
	}
}

func lifecycleResponseObject(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		t.Fatalf("expected JSON object: %s (err=%v)", raw, err)
	}
	return object
}

func requireClaimWireSummary(t *testing.T, response map[string]json.RawMessage, outcome string) {
	t.Helper()
	raw, exists := response["authorship"]
	if !exists || string(raw) == "null" {
		t.Fatalf("missing top-level authorship: %s", raw)
	}
	summary := lifecycleResponseObject(t, raw)
	var got, reason string
	if err := json.Unmarshal(summary["outcome"], &got); err != nil || got != outcome {
		t.Fatalf("authorship.outcome=%q, want %q (err=%v)", got, outcome, err)
	}
	if err := json.Unmarshal(summary["reason"], &reason); err != nil || strings.TrimSpace(reason) == "" {
		t.Fatalf("missing authorship.reason: %s (err=%v)", raw, err)
	}
}
