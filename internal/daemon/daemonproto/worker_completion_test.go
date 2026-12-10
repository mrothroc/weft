package daemonproto

import (
	"encoding/json"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func TestWorkerCompletionRoundTrip(t *testing.T) {
	const raw = `{"lease_token":"lease","result":{"success":true,"completion":{"gate_evaluations":0,"revisions":1,"scope":"current_run"}}}`
	var params public.WorkerCompleteParams
	if err := json.Unmarshal([]byte(raw), &params); err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Result struct {
			Completion map[string]any `json:"completion"`
		}
	}
	if err := json.Unmarshal(wire, &got); err != nil {
		t.Fatal(err)
	}
	if got.Result.Completion["gate_evaluations"] != float64(0) || got.Result.Completion["revisions"] != float64(1) || got.Result.Completion["scope"] != "current_run" {
		t.Fatalf("completion lost over wire: %s", wire)
	}
}
