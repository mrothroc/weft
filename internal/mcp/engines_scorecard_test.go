package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestEnginesTool_ScorecardRowsOrderEngineAndSplitEngines(t *testing.T) {
	rate := 0.5
	payload := map[string]daemonproto.EngineMetrics{
		"zeta": {Groups: []daemonproto.OmegaScore{{
			Model: "m", Effort: "high", GateName: "g", VerdictCount: 3, FirstAttemptPassRate: &rate, Omega: 0.25, Stable: false,
		}}},
		"alpha": {Groups: []daemonproto.OmegaScore{
			{Model: "m", Effort: "high", GateName: "g", VerdictCount: 5, FirstAttemptPassRate: &rate, Omega: 0.75, Stable: true},
			{Model: "m", GateName: "g", VerdictCount: 1, Omega: 0, Stable: false},
		}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeInvoke{result: raw}
	tool := NewEnginesTool(f.invoke)
	req := gomcp.CallToolRequest{}
	req.Params.Name = "engines"
	req.Params.Arguments = map[string]any{"action": "scorecard", "project_id": "p1", "since": "7d"}
	res, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %s", enginesResultText(t, res))
	}
	if f.gotMethod != daemonproto.MethodMetrics {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonproto.MethodMetrics)
	}
	params := decodeParams(t, f.gotParams)
	if params["project_id"] != "p1" || params["since"] != "7d" {
		t.Fatalf("params = %s", f.gotParams)
	}
	var rows []EngineScorecardRow
	if err := json.Unmarshal([]byte(enginesResultText(t, res)), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %+v, want 3", rows)
	}
	wantKeys := []string{"alpha|m||g", "alpha|m|high|g", "zeta|m|high|g"}
	for i, row := range rows {
		got := strings.Join([]string{row.Engine, row.Model, row.Effort, row.Gate}, "|")
		if got != wantKeys[i] {
			t.Fatalf("row %d key = %q, want %q; rows=%+v", i, got, wantKeys[i], rows)
		}
	}
	if rows[0].Effort != "" || rows[0].Evaluations != 1 {
		t.Fatalf("empty-effort row = %+v", rows[0])
	}
	if rows[1].Engine != "alpha" || rows[2].Engine != "zeta" || rows[1].Evaluations != 5 || !rows[1].Stable || rows[1].Omega != 0.75 {
		t.Fatalf("engine rows = %+v", rows)
	}
}

func TestEnginesTool_DefinitionAndUnknownProjectError(t *testing.T) {
	tool := NewEnginesTool((&fakeInvoke{err: errors.New("NOT_FOUND: project missing not found")}).invoke)
	def := tool.Definition()
	if def.Name != "engines" {
		t.Fatalf("tool name = %q, want engines", def.Name)
	}
	for _, field := range []string{"action", "project_id", "since"} {
		if _, ok := def.InputSchema.Properties[field]; !ok {
			t.Fatalf("schema missing %q: %+v", field, def.InputSchema.Properties)
		}
	}
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"action": "scorecard", "project_id": "missing"}
	res, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(enginesResultText(t, res), "project missing not found") {
		t.Fatalf("unknown-project result = %+v text=%q", res, enginesResultText(t, res))
	}
}

func TestEnginesTool_EmptyScorecardIsJSONArray(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{}`)}
	tool := NewEnginesTool(f.invoke)
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"action": "scorecard", "project_id": "p1"}
	res, err := tool.Handle(context.Background(), req)
	if err != nil || res.IsError {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := enginesResultText(t, res); got != "[]" {
		t.Fatalf("empty scorecard JSON = %q, want []", got)
	}
}

func enginesResultText(t *testing.T, res *gomcp.CallToolResult) string {
	t.Helper()
	if res == nil || len(res.Content) == 0 {
		t.Fatalf("missing tool result content: %+v", res)
	}
	text, ok := gomcp.AsTextContent(res.Content[0])
	if !ok {
		t.Fatalf("not text content: %T", res.Content[0])
	}
	return text.Text
}

func TestEnginesScorecard_RowsSortedByEngineModelEffortGate(t *testing.T) {
	raw, _ := json.Marshal(map[string]daemonproto.EngineMetrics{
		"b": {Groups: []daemonproto.OmegaScore{
			{Model: "z", Effort: "", GateName: "g"},
			{Model: "a", Effort: "low", GateName: "g2"},
			{Model: "a", Effort: "low", GateName: "g1"},
			{Model: "a", Effort: "high", GateName: "g"},
		}},
		"a": {Groups: []daemonproto.OmegaScore{{Model: "m", Effort: "", GateName: "g"}}},
	})
	rows, err := QueryEngineScorecard(context.Background(), (&fakeInvoke{result: raw}).invoke, "p", "")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(rows))
	for i, row := range rows {
		got[i] = strings.Join([]string{row.Engine, row.Model, row.Effort, row.Gate}, "|")
	}
	want := []string{"a|m||g", "b|a|high|g", "b|a|low|g1", "b|a|low|g2", "b|z||g"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestEnginesTool_RefusesMalformedSince(t *testing.T) {
	called := false
	tool := NewEnginesTool(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		called = true
		return json.RawMessage(`{}`), nil
	})
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"action": "scorecard", "project_id": "p", "since": "not-a-window"}
	res, err := tool.Handle(context.Background(), req)
	if err != nil || !res.IsError || !strings.Contains(enginesResultText(t, res), "invalid since") || called {
		t.Fatalf("res=%+v err=%v called=%t", res, err, called)
	}
}
