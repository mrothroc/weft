package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// TestEffectRootMismatchDispatchDiagnostic pins that both foreground outputs
// carry the typed reason and the named-roots remedy, never the generic
// preparation next_step.
func TestEffectRootMismatchDispatchDiagnostic(t *testing.T) {
	mismatch := &adhoclease.EffectRootMismatchError{
		Pinned:  "/private/runtime-a/adhoc-effect-locks",
		Current: "/private/runtime-b/adhoc-effect-locks",
	}
	result := dispatch.DispatchOutcome{Placement: "adhoc"}
	wants := []string{
		adhoclease.ErrorKindEffectRootMismatch,
		"/private/runtime-a/adhoc-effect-locks",
		"/private/runtime-b/adhoc-effect-locks",
		"/private/runtime-a",
		"WEFT_RUNTIME_DIR",
	}
	generic := "Correct the reported source, task or executor problem before dispatch."

	t.Run("text", func(t *testing.T) {
		var out bytes.Buffer
		_ = renderDispatchAs("text", &out, result, mismatch)
		got := out.String()
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("text refusal missing %q:\n%s", want, got)
			}
		}
		if strings.Contains(got, generic) {
			t.Errorf("text refusal kept generic next_step:\n%s", got)
		}
	})
	t.Run("json", func(t *testing.T) {
		var out bytes.Buffer
		_ = renderDispatchAs("json", &out, result, mismatch)
		var summary struct {
			ErrorKind string `json:"error_kind"`
			Message   string `json:"message"`
			Cause     string `json:"cause"`
			NextStep  string `json:"next_step"`
		}
		if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
			t.Fatalf("invalid json: %v\n%s", err, &out)
		}
		if summary.ErrorKind != adhoclease.ErrorKindEffectRootMismatch {
			t.Fatalf("json error_kind = %q", summary.ErrorKind)
		}
		combined := summary.ErrorKind + " " + summary.Message + " " + summary.Cause + " " + summary.NextStep
		for _, want := range wants {
			if !strings.Contains(combined, want) {
				t.Errorf("json refusal missing %q: %+v", want, summary)
			}
		}
		if strings.Contains(summary.NextStep, generic) {
			t.Errorf("json refusal kept generic next_step: %q", summary.NextStep)
		}
	})
}
