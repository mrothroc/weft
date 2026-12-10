package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// designs.status and designs.review take one of several alternative lookup
// shapes. The flat schema `required` list cannot express "one of these", so
// the handler owns the rule; these tests pin every shape and the refusal.
func TestDesignsStatusAcceptsAlternativeLookups(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	taskID := createTaskForDesignReviewFindings(t, p, ctx)
	design := seedDesignForReviewFindings(t, p, ctx, taskID, incompleteDesignReviewContent())

	cases := []struct {
		name string
		args map[string]any
	}{
		{"by-task_id-without-session_id", map[string]any{"action": "status", "task_id": taskID}},
		{"by-id-without-session_id", map[string]any{"action": "status", "id": design.ID}},
		{"by-session_id-alone", map[string]any{"action": "status", "session_id": "local-review-session"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := p.HandleRequest(ctx, "designs", mustMarshal(t, tc.args))
			if err != nil {
				t.Fatalf("designs status %s: %v", tc.name, err)
			}
			var resp map[string]any
			if err := json.Unmarshal(raw, &resp); err != nil {
				t.Fatalf("unmarshal status: %v", err)
			}
			if len(resp) == 0 {
				t.Fatalf("designs status %s returned an empty response", tc.name)
			}
		})
	}
}

// Whitespace-only lookup values are blank, not a store filter, on both paths.
func TestDesignsLookupsRejectWhitespaceOnly(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	taskID := createTaskForDesignReviewFindings(t, p, ctx)
	seedDesignForReviewFindings(t, p, ctx, taskID, incompleteDesignReviewContent())

	for _, args := range []map[string]any{
		{"action": "status", "task_id": "   "},
		{"action": "status", "id": "   "},
		{"action": "status", "session_id": "   "},
		{"action": "review", "task_id": "   "},
		{"action": "review", "id": "   "},
	} {
		raw, err := p.HandleRequest(ctx, "designs", mustMarshal(t, args))
		if err == nil {
			t.Fatalf("blank lookup %v succeeded: %s", args, raw)
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" {
			t.Fatalf("blank lookup %v: want INVALID_PARAMS, got %v", args, err)
		}
	}
}

func TestDesignsStatusWithoutAnyLookupRefuses(t *testing.T) {
	p := testPlugin(t)
	raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, map[string]any{"action": "status"}))
	if err == nil {
		t.Fatalf("status with no lookup succeeded: %s", raw)
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" {
		t.Fatalf("status with no lookup: want INVALID_PARAMS, got %v", err)
	}
	for _, want := range []string{"id", "task_id", "session_id"} {
		if !strings.Contains(pe.Message, want) {
			t.Fatalf("refusal %q does not name the alternative %q", pe.Message, want)
		}
	}
}

func TestDesignsReviewAcceptsDesignID(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	taskID := createTaskForDesignReviewFindings(t, p, ctx)
	design := seedDesignForReviewFindings(t, p, ctx, taskID, incompleteDesignReviewContent())

	raw, err := p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{
		"action": "review",
		"id":     design.ID,
	}))
	if err != nil {
		t.Fatalf("designs review by design id: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal review: %v", err)
	}
	if got, _ := resp["design_id"].(string); got != design.ID {
		t.Fatalf("review by design id resolved design_id = %q, want %q", got, design.ID)
	}
}

func TestDesignsReviewWithoutTaskIDOrIDRefuses(t *testing.T) {
	p := testPlugin(t)
	raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, map[string]any{"action": "review"}))
	if err == nil {
		t.Fatalf("review with no lookup succeeded: %s", raw)
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" {
		t.Fatalf("review with no lookup: want INVALID_PARAMS, got %v", err)
	}
	for _, want := range []string{"id", "task_id"} {
		if !strings.Contains(pe.Message, want) {
			t.Fatalf("refusal %q does not name the alternative %q", pe.Message, want)
		}
	}
}
