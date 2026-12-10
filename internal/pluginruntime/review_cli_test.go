package pluginruntime

import (
	"testing"

	"wefthq.dev/weft/core/result"
)

func TestGateResultFromNeutralReason(t *testing.T) {
	for _, name := range []string{"", "selected"} {
		got, disposition, err := GateResultFromNeutralResult(name, &result.Result{GateName: "reported", Reason: "  fixture reason  "})
		wantName := name
		if wantName == "" {
			wantName = "reported"
		}
		if err != nil || got.Passed || got.GateName != wantName || got.Reason != "  fixture reason  " || disposition != "needs_revision" {
			t.Fatalf("got %+v, %q, %v", got, disposition, err)
		}
	}
	if _, _, err := GateResultFromNeutralResult("selected", nil); err == nil {
		t.Fatal("nil result accepted")
	}
}
