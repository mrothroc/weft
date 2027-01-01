package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
)

func scorecardFakeInvoke(t *testing.T, result map[string]daemonproto.EngineMetrics, gotParams *json.RawMessage) mcp.DaemonInvoke {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		if method != daemonproto.MethodMetrics {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		if gotParams != nil {
			*gotParams = append((*gotParams)[:0], params...)
		}
		return raw, nil
	}
}

func runEnginesScorecardCommand(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newEnginesScorecardCommand()
	cmd.SilenceUsage = true
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetContext(context.Background())
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestEnginesScorecard_JSONTextOrderAndTwoEngines(t *testing.T) {
	saved := enginesScorecardInvokeSource
	t.Cleanup(func() { enginesScorecardInvokeSource = saved })
	rate := 0.5
	var gotParams json.RawMessage
	enginesScorecardInvokeSource = func() (mcp.DaemonInvoke, error) {
		return scorecardFakeInvoke(t, map[string]daemonproto.EngineMetrics{
			"zeta": {Groups: []daemonproto.OmegaScore{{Model: "m", Effort: "high", GateName: "g", VerdictCount: 2, FirstAttemptPassRate: &rate, Omega: 0.2, Stable: false}}},
			"alpha": {Groups: []daemonproto.OmegaScore{
				{Model: "m", Effort: "high", GateName: "g", VerdictCount: 5, FirstAttemptPassRate: &rate, Omega: 0.75, Stable: true},
				{Model: "m", GateName: "g", VerdictCount: 1, Omega: 0, Stable: false},
			}},
		}, &gotParams), nil
	}
	out, err := runEnginesScorecardCommand(t, "--project-id", "p1", "--output-format", "json", "--since", "7d")
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{}
	if err := json.Unmarshal(gotParams, &params); err != nil {
		t.Fatal(err)
	}
	if params["project_id"] != "p1" || params["since"] != "7d" {
		t.Fatalf("metrics params = %s", gotParams)
	}
	var rows []mcp.EngineScorecardRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("json output %q: %v", out, err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %+v, want 3", rows)
	}
	wantKeys := []string{"alpha|m||g", "alpha|m|high|g", "zeta|m|high|g"}
	for i, row := range rows {
		key := strings.Join([]string{row.Engine, row.Model, row.Effort, row.Gate}, "|")
		if key != wantKeys[i] {
			t.Fatalf("row %d = %q, want %q; all=%+v", i, key, wantKeys[i], rows)
		}
	}
	if rows[0].Effort != "" || rows[1].Evaluations != 5 || !rows[1].Stable || rows[1].Omega != 0.75 || rows[2].Engine != "zeta" {
		t.Fatalf("row values = %+v", rows)
	}

	text, err := runEnginesScorecardCommand(t, "--project-id", "p1")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) != 4 {
		t.Fatalf("text lines = %d:\n%s", len(lines), text)
	}
	if !strings.Contains(lines[0], "ENGINE") || !strings.Contains(lines[1], "alpha") || !strings.Contains(lines[2], "alpha") || !strings.Contains(lines[3], "zeta") {
		t.Fatalf("text order:\n%s", text)
	}
}

func TestEnginesScorecard_EmptyTextNoDataJSONEmptyArray(t *testing.T) {
	saved := enginesScorecardInvokeSource
	t.Cleanup(func() { enginesScorecardInvokeSource = saved })
	enginesScorecardInvokeSource = func() (mcp.DaemonInvoke, error) {
		return scorecardFakeInvoke(t, map[string]daemonproto.EngineMetrics{}, nil), nil
	}
	text, err := runEnginesScorecardCommand(t, "--project-id", "p1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(text), "no engine scorecard data") {
		t.Fatalf("empty text = %q", text)
	}
	raw, err := runEnginesScorecardCommand(t, "--project-id", "p1", "--output-format", "json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(raw) != "[]" {
		t.Fatalf("empty JSON = %q", raw)
	}
}

func TestEnginesScorecard_MalformedSinceUsageErrorAndUnknownProject(t *testing.T) {
	saved := enginesScorecardInvokeSource
	t.Cleanup(func() { enginesScorecardInvokeSource = saved })
	called := false
	enginesScorecardInvokeSource = func() (mcp.DaemonInvoke, error) {
		called = true
		return nil, errors.New("should not invoke")
	}
	if out, err := runEnginesScorecardCommand(t, "--project-id", "p1", "--since", "not-a-window"); err == nil || !strings.Contains(err.Error(), "invalid --since") || out != "" {
		t.Fatalf("malformed since out=%q err=%v", out, err)
	}
	if called {
		t.Fatal("malformed --since invoked the daemon")
	}
	enginesScorecardInvokeSource = func() (mcp.DaemonInvoke, error) {
		return func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
			return nil, errors.New("project missing not found")
		}, nil
	}
	if _, err := runEnginesScorecardCommand(t, "--project-id", "missing"); err == nil || !strings.Contains(err.Error(), "project missing not found") {
		t.Fatalf("unknown project err = %v", err)
	}
}

func TestEnginesScorecard_SinceWindowExcludesOlderRecords(t *testing.T) {
	// The provider's EngineOmega applies the window; this test pins that the
	// CLI forwards the window to the metrics method and renders only the
	// in-window response. The service-level window exclusion is exercised in
	// TestDaemonMetrics_ScorecardSinceWindow.
	saved := enginesScorecardInvokeSource
	t.Cleanup(func() { enginesScorecardInvokeSource = saved })
	var gotParams json.RawMessage
	enginesScorecardInvokeSource = func() (mcp.DaemonInvoke, error) {
		return scorecardFakeInvoke(t, map[string]daemonproto.EngineMetrics{
			"engine": {Groups: []daemonproto.OmegaScore{{Model: "m", Effort: "high", GateName: "g", VerdictCount: 2, Omega: 0.5}}},
		}, &gotParams), nil
	}
	out, err := runEnginesScorecardCommand(t, "--project-id", "p1", "--since", "24h", "--output-format", "json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []mcp.EngineScorecardRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 || rows[0].Evaluations != 2 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	var params map[string]any
	if err := json.Unmarshal(gotParams, &params); err != nil || params["since"] != "24h" {
		t.Fatalf("params=%s err=%v", gotParams, err)
	}
}
