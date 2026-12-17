package mcp

import (
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"testing"
)

func TestDecodeDispatchEmptyPlacementDefaultsPool(t *testing.T) {
	var req gomcp.CallToolRequest
	req.Params.Arguments = map[string]any{"placement": ""}
	input, err := decodeDispatchInput(req)
	if err != nil || input.Placement != "pool" {
		t.Fatalf("empty placement=%q err=%v", input.Placement, err)
	}
}

func TestDecodeDispatchPlacementDefaultsAndRefusals(t *testing.T) {
	for _, tc := range []struct {
		raw  any
		want string
	}{{nil, "pool"}, {"pool", "pool"}, {"adhoc", "adhoc"}, {false, ""}, {"unknown", "unknown"}, {"Unknown", ""}, {"edge 1", ""}} {
		var req gomcp.CallToolRequest
		req.Params.Arguments = map[string]any{"placement": tc.raw}
		got, err := decodeDispatchInput(req)
		if got.Placement != tc.want || (err != nil) != (tc.want == "") {
			t.Fatalf("placement %v=%q,%v", tc.raw, got.Placement, err)
		}
	}
}

func TestDecodeDispatchCommitIdentity(t *testing.T) {
	var req gomcp.CallToolRequest
	const pair = "MCP User <mcp@example.invalid>"
	req.Params.Arguments = map[string]any{"placement": "adhoc", "commit_identity": pair}
	got, err := decodeDispatchInput(req)
	if err != nil || got.CommitIdentity.String() != pair {
		t.Fatalf("identity %v, error %v", got.CommitIdentity, err)
	}
	for _, bad := range []any{nil, 45, "", "broken"} {
		req.Params.Arguments["commit_identity"] = bad
		if _, err := decodeDispatchInput(req); err == nil {
			t.Errorf("accepted %#v", bad)
		}
	}
}
