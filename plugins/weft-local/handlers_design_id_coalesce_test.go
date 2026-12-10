package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// designs.review and designs.status must accept the canonical design_id id
// flag exactly like the sibling get/update/delete actions, with the legacy
// bare `id` retained as an alias. When both spellings are supplied they must
// agree; a disagreement is a caller bug and is refused with INVALID_PARAMS
// rather than silently resolved by the canonical-wins rule.
func TestDesignsReviewAndStatusAcceptDesignIDLookupShapes(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	taskID := createTaskForDesignReviewFindings(t, p, ctx)
	design := seedDesignForReviewFindings(t, p, ctx, taskID, incompleteDesignReviewContent())

	for _, action := range []string{"review", "status"} {
		cases := []struct {
			name string
			args map[string]any
		}{
			{"design_id alone", map[string]any{"action": action, "design_id": design.ID}},
			{"id alone", map[string]any{"action": action, "id": design.ID}},
			{"both equal", map[string]any{"action": action, "design_id": design.ID, "id": design.ID}},
		}
		for _, tc := range cases {
			t.Run(action+"/"+tc.name, func(t *testing.T) {
				raw, err := p.HandleRequest(ctx, "designs", mustMarshal(t, tc.args))
				if err != nil {
					t.Fatalf("designs %s %s: %v", action, tc.name, err)
				}
				var resp map[string]any
				if err := json.Unmarshal(raw, &resp); err != nil {
					t.Fatalf("unmarshal %s: %v", action, err)
				}
				if got, _ := resp["design_id"].(string); got != design.ID {
					t.Fatalf("%s %s resolved design_id = %q, want %q", action, tc.name, got, design.ID)
				}
			})
		}
	}
}

// A conflicting design_id/id pair is refused before any store lookup, on both
// actions, so a caller cannot accidentally address a different design than the
// one they named.
func TestDesignsReviewStatusRejectConflictingDesignIDAndID(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	taskID := createTaskForDesignReviewFindings(t, p, ctx)
	design := seedDesignForReviewFindings(t, p, ctx, taskID, incompleteDesignReviewContent())

	for _, action := range []string{"review", "status"} {
		t.Run(action, func(t *testing.T) {
			raw, err := p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{
				"action":    action,
				"design_id": design.ID,
				"id":        "a-different-design",
			}))
			if err == nil {
				t.Fatalf("designs %s with conflicting design_id/id succeeded: %s", action, raw)
			}
			var pe *ProtocolError
			if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" {
				t.Fatalf("designs %s conflict: want INVALID_PARAMS, got %v", action, err)
			}
			// The refusal must be the CONFLICT rule, not the consumption boundary
			// refusing design_id as an unknown parameter. Pin the message so this
			// test is red on code that only coalesces (canonical silently wins) and
			// stays red on code that has not wired design_id at all.
			if !strings.Contains(pe.Message, "conflicting values for design_id and id") {
				t.Fatalf("designs %s conflict refusal = %q, want it to name the conflict rule", action, pe.Message)
			}
		})
	}
}
