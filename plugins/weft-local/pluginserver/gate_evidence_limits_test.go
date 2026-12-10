package pluginserver

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

func TestTypedWorkflowOpenEvidenceLimits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		artifact any
	}{
		{"large", strings.Repeat("x", 5<<20)},
		{"deep", json.RawMessage(strings.Repeat("[", 300) + "true" + strings.Repeat("]", 300))},
	} {
		for _, explicitRoot := range []bool{false, true} {
			rootName := "omitted_root"
			if explicitRoot {
				rootName = "explicit_root"
			}
			t.Run(tc.name+"/"+rootName, func(t *testing.T) {
				root := t.TempDir()
				input := coreworker.WorkflowGateInput{Artifact: tc.artifact}
				if explicitRoot {
					input.Root = root
				}
				runner := &evidenceRunner{result: &gate.GateResult{Passed: true}}
				adapter := runtimeGateAdapter{name: gatecatalog.Verification, projectRoot: root, runner: runner}
				result, err := adapter.Check(context.Background(), gate.StageOutput{Data: input})
				if err != nil || !result.Passed || runner.calls != 1 {
					t.Fatalf("typed open evidence refused: err=%v passed=%v calls=%d", err, result.Passed, runner.calls)
				}
				got, ok := runner.input.(coreworker.WorkflowGateInput)
				if !ok || got.Root != root {
					t.Fatalf("typed context lost: %#v", runner.input)
				}
				wantJSON, err := json.Marshal(tc.artifact)
				if err != nil {
					t.Fatal(err)
				}
				gotJSON, err := json.Marshal(got.Artifact)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(wantJSON, gotJSON) {
					t.Fatal("opaque artifact changed")
				}
				// The protocol classifier shares this evidence parser. A supplied root
				// is required in raw JSON, while the typed adapter defaults omission.
				input.Root = root
				raw, err := json.Marshal(input)
				if err != nil {
					t.Fatal(err)
				}
				if err := validateGateEvidence(gatecatalog.Verification, raw); err != nil {
					t.Fatalf("original evidence classifier refused: %v", err)
				}
			})
		}
	}
}
