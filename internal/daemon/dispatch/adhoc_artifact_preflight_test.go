//go:build unix

package dispatch_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestTasklessArtifactHookPreflightStartAndCorridor(t *testing.T) {
	if !executor.ArtifactPlatformSupported {
		t.Skip("requires the artifact collector platform")
	}
	for _, start := range []string{"entry", "artifact"} {
		t.Run(start, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			root, _, gates, adhoc, deps := adhocFixture(t, true)
			raw := `process: {name: opaque}
initial: START
states:
 - {name: entry, executor_action: compose}
 - name: artifact
   executor_action: compose
   outputs: [{name: report, path: .weft/artifacts/report.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: entry, to: [artifact]}
 - {from: artifact, to: [done, entry]}
gate_bindings:
 - {transition: {from: artifact, to: done}, gate: fixture_content, auto: true}
gates: {fixture_content: {}}
`
			raw = strings.Replace(raw, "START", start, 1)
			if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, root, "add", ".weft/process.yaml")
			fixtureGit(t, root, "commit", "-qm", "preflight fixture")
			adhoc.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
			factories := 0
			factory := adhoc.EngineFactory
			adhoc.EngineFactory = func(name string) (executor.RuntimeEngine, error) { factories++; return factory(name) }
			out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
			var typed *executor.ArtifactError
			if !errors.As(err, &typed) || typed.Reason != "ARTIFACT_HOOK_UNAVAILABLE" {
				t.Fatalf("wrong refusal: %v", err)
			}
			if factories != 0 || len(gates.inputs) != 0 || out.Observation == nil || !out.Observation.RunStartedAt.IsZero() {
				t.Fatalf("preflight after effects: factories=%d gates=%d observation=%+v", factories, len(gates.inputs), out.Observation)
			}
			if !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportEscalate {
				t.Fatalf("not one confirmed escalation: %+v", out.Observation)
			}
			encoded, err := json.Marshal(out.Observation)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err = json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			if fields["GateRosterSource"] != "unobserved" {
				t.Fatalf("unresolved gate roster misreported: %s", encoded)
			}
			for _, receipt := range out.Observation.Events {
				if receipt.Event != nil && (receipt.Event.Kind == "state_ack" || receipt.Event.Kind == "gate_evaluation") {
					t.Fatalf("preflight reached state/gates: %+v", receipt.Event)
				}
			}
		})
	}
}
