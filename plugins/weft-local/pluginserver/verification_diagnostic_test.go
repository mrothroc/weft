package pluginserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
)

func TestVerificationRejectionNamesFailingPackages(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"test", `import "testing"
func TestRoundTrip(t *testing.T) { t.Fatal("private-canary") }`, "TestRoundTrip"},
		{"setup", `import _ "example.invalid/widget"`, "setup failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for name, body := range map[string]string{"go.mod": "module example.invalid/widget\n\ngo 1.27\n", "widget.go": "package widget\n", "widget_test.go": "package widget\n" + tc.body + "\n"} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			handler := gatesEvaluateHandler(map[string]gate.Gate{"verification": &runtimeGateAdapter{name: "verification", projectRoot: root, runner: runtimegates.NewVerificationGateRunner(root)}})
			raw, err := handler(t.Context(), []byte(`{"gate_name":"verification","evidence_json":"{}"}`))
			if err != nil {
				t.Fatal(err)
			}
			neutral, err := plugin.DecodeGateResult("verification", "gates", raw)
			if err != nil {
				t.Fatal(err)
			}
			gr, _, err := pluginruntime.GateResultFromNeutralResult("verification", neutral)
			if err != nil {
				t.Fatal(err)
			}
			aggregate := gate.RunResult{Accepted: true}
			aggregate.Merge(gr)
			var record executor.GateEvaluationRecord
			record.ApplyVerdict(&aggregate)
			if record.Outcome != "rejected" || record.GateReason != "Build or tests failed" || !strings.Contains(string(raw), tc.want) {
				t.Fatalf("wrong trigger: %s", raw)
			}
			t.Logf("outcome=%s diagnostic=%q gate_reason=%q", record.Outcome, record.Diagnostic, record.GateReason)
			if !strings.Contains(record.Diagnostic, "example.invalid/widget") || !strings.Contains(record.Diagnostic, tc.want) || strings.Contains(record.Diagnostic, "private-canary") {
				t.Errorf("want package and %s in diagnostic", tc.want)
			}
		})
	}
}
