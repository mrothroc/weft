package plugin

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDecodeCLIControl(t *testing.T) {
	want := CLIControl{Stdout: "report\n", Stderr: "notice\n", ExitCode: 2, Error: "failed"}
	raw, err := json.Marshal(CLIControlEnvelope{CLI: &want})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := DecodeCLIControl(raw)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("DecodeCLIControl() = (%+v, %v), want (%+v, true)", got, ok, want)
	}
}

func TestDecodeCLIControlLeavesOrdinaryResultsUntouched(t *testing.T) {
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"status":"ok"}`),
		json.RawMessage(`{"_weft_cli":null}`),
		json.RawMessage(`not-json`),
	} {
		if got, ok := DecodeCLIControl(raw); ok {
			t.Fatalf("DecodeCLIControl(%q) = %+v, want unhandled", raw, got)
		}
	}
}
