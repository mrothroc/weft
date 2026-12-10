package runtimeinit

import (
	"testing"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

func TestStockReasonScopedReviewBindings(t *testing.T) {
	def, err := process.ParseProcessYAML(sdlccontract.MustRead("software-engineering"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, b := range def.GateBindings {
		if b.Gate == "design_review" || b.Gate == "code_review" {
			seen[b.Gate] = true
			if b.UnavailablePolicy() != gate.OnUnavailableAllowIfUnresolved || b.AllowUnresolved == "" {
				t.Errorf("binding %+v", b)
			}
		}
	}
	for _, name := range []string{"design_review", "code_review"} {
		if !seen[name] {
			t.Errorf("missing %s", name)
		}
	}
}
