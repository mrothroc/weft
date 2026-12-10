package weftlocal

import (
	"encoding/json"
	"testing"
	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

func TestScopedReadResultCLIControlDetection(t *testing.T) {
	for _, body := range []string{`{"items":[]}`, `{"items":[{"text":"_weft_cli"}]}`, `{"items":[],"_weft_cli":{"stdout":"{\"items\":[]}"}}`} {
		base := HandlerResult{encode: func(any) (json.RawMessage, error) { return json.RawMessage(body), nil }}
		result := scopedReadResult(base, scope.Result{Source: "all", AllProjects: true}, nil)
		raw, err := result.encode(nil)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]json.RawMessage
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		if out["applied_filters"] == nil {
			t.Fatalf("missing outer echo: %s", raw)
		}
		if control, ok := out["_weft_cli"]; ok {
			var cli struct {
				Stdout string `json:"stdout"`
			}
			if err := json.Unmarshal(control, &cli); err != nil {
				t.Fatal(err)
			}
			var stdout map[string]json.RawMessage
			if err := json.Unmarshal([]byte(cli.Stdout), &stdout); err != nil {
				t.Fatal(err)
			}
			if stdout["applied_filters"] == nil {
				t.Fatalf("missing CLI echo: %s", raw)
			}
		}
	}
}
