package mcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

// stubCostsQuerier records the args it was called with and returns a canned
// payload/error.
type stubCostsQuerier struct {
	gotGroupBy string
	gotGroupID string
	gotSince   time.Time
	result     json.RawMessage
	err        error
}

func (s *stubCostsQuerier) GetCostsSummary(_ context.Context, groupBy, groupID string, since time.Time) (json.RawMessage, error) {
	s.gotGroupBy = groupBy
	s.gotGroupID = groupID
	s.gotSince = since
	return s.result, s.err
}

func newCostsTool(t *testing.T, q mcp.CostsQuerier) *mcp.DaemonTool {
	t.Helper()
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "worker-a", Adapter: "test", MaxConcurrent: 1}})
	return mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{CostsQuerier: q})
}

func TestCostsMCPTool_DefaultGroupByExecutor(t *testing.T) {
	stub := &stubCostsQuerier{result: json.RawMessage(`{"group_by":"executor"}`)}
	tool := newCostsTool(t, stub)

	result := callDaemonTool(t, tool, map[string]any{"action": "costs"})
	if result.IsError {
		t.Fatalf("costs returned error: %s", daemonResultText(t, result))
	}
	if stub.gotGroupBy != "executor" {
		t.Fatalf("group_by = %q, want executor (default)", stub.gotGroupBy)
	}
	if !stub.gotSince.IsZero() {
		t.Fatalf("since = %v, want zero (all-time default)", stub.gotSince)
	}
	if got := daemonResultText(t, result); got != `{"group_by":"executor"}` {
		t.Fatalf("result text = %q", got)
	}
}

func TestCostsMCPTool_ExplicitGroupAndSince(t *testing.T) {
	stub := &stubCostsQuerier{result: json.RawMessage(`{"group_by":"release"}`)}
	tool := newCostsTool(t, stub)

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "costs",
		"group_by": "release",
		"group_id": "rel-9",
		"since":    "7d",
	})
	if result.IsError {
		t.Fatalf("costs returned error: %s", daemonResultText(t, result))
	}
	if stub.gotGroupBy != "release" || stub.gotGroupID != "rel-9" {
		t.Fatalf("group_by/group_id = %q/%q, want release/rel-9", stub.gotGroupBy, stub.gotGroupID)
	}
	// "7d" -> a lower bound roughly 7 days in the past.
	wantLB := time.Now().Add(-7 * 24 * time.Hour)
	if stub.gotSince.Before(wantLB.Add(-time.Hour)) || stub.gotSince.After(wantLB.Add(time.Hour)) {
		t.Fatalf("since = %v, want ~%v", stub.gotSince, wantLB)
	}
}

func TestCostsMCPTool_InvalidSince(t *testing.T) {
	stub := &stubCostsQuerier{result: json.RawMessage(`{}`)}
	tool := newCostsTool(t, stub)

	result := callDaemonTool(t, tool, map[string]any{"action": "costs", "since": "banana"})
	if !result.IsError {
		t.Fatal("expected error for invalid since")
	}
	if got := daemonResultText(t, result); !strings.Contains(got, "invalid since") {
		t.Fatalf("error text = %q, want to contain 'invalid since'", got)
	}
}

func TestCostsMCPTool_NoQuerier(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "worker-a", Adapter: "test", MaxConcurrent: 1}})
	tool := mcp.NewDaemonTool(reg) // no CostsQuerier wired

	result := callDaemonTool(t, tool, map[string]any{"action": "costs"})
	if !result.IsError {
		t.Fatal("expected error when no costs querier is configured")
	}
	if got := daemonResultText(t, result); !strings.Contains(got, "costs unavailable") {
		t.Fatalf("error text = %q, want to contain 'costs unavailable'", got)
	}
}
