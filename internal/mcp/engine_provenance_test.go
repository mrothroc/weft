package mcp

import (
	"encoding/json"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// TestAdhocResultCarriesEngineProvenance proves the MCP ad hoc result carries
// the same engine provenance object the CLI surfaces do. It decodes the outcome
// from JSON so the assertion is behavioural on a checkout that has not learned
// the field: the object is simply absent and the test fails.
func TestAdhocResultCarriesEngineProvenance(t *testing.T) {
	const payload = `{"placement":"adhoc","run_id":"run-fixture","engine_provenance":{"run_id":"run-fixture","executor":"pig","adapter":"pi","provider":"openrouter","model":"openrouter/deepseek/deepseek-v4.1-flash:nitro"}}`
	var out dispatch.DispatchOutcome
	if err := json.Unmarshal([]byte(payload), &out); err != nil {
		t.Fatal(err)
	}
	rendered, err := renderAdhocDispatchOutcome(out, nil)
	if err != nil || rendered == nil || len(rendered.Content) == 0 {
		t.Fatalf("render ad hoc outcome: result=%v err=%v", rendered, err)
	}
	text, ok := rendered.Content[0].(gomcp.TextContent)
	if !ok {
		t.Fatalf("result content is %T, want text", rendered.Content[0])
	}
	var got struct {
		EngineProvenance *struct {
			RunID    string `json:"run_id"`
			Executor string `json:"executor"`
			Adapter  string `json:"adapter"`
			Provider string `json:"provider"`
			Model    string `json:"model"`
		} `json:"engine_provenance"`
	}
	if err := json.Unmarshal([]byte(text.Text), &got); err != nil {
		t.Fatalf("result is not one JSON object: %v\n%s", err, text.Text)
	}
	if got.EngineProvenance == nil {
		t.Fatalf("MCP ad hoc result has no engine_provenance object:\n%s", text.Text)
	}
	p := got.EngineProvenance
	if p.RunID != "run-fixture" || p.Executor != "pig" || p.Adapter != "pi" || p.Provider != "openrouter" || p.Model != "openrouter/deepseek/deepseek-v4.1-flash:nitro" {
		t.Fatalf("MCP engine_provenance=%+v", *p)
	}
}
