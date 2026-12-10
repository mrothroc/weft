//go:build unix

package runcomposition_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	hostprocess "wefthq.dev/weft/internal/process"
)

func TestAdhocStockOptionalArtifactsWithoutHook(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "sdlc-contract", "workflows", "software-engineering.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	f := nativeComposition(t, string(raw))
	// Stock gate bodies belong to the workflow provider, not a tier-1 project
	// file. Preserve all bytes while selecting the provider's named definition.
	nativeCompositionGit(t, f.root, "rm", ".weft/process.yaml")
	nativeCompositionGit(t, f.root, "commit", "-qm", "provider-owned stock workflow")
	f.deps.ProcessResolver, err = hostprocess.NewProcessResolver(t.Context(), f.root, hostprocess.NewProcessProviderFromMap(map[string][]byte{"software-engineering": raw}))
	if err != nil {
		t.Fatal(err)
	}
	out, err := dispatch.NewService(f.deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "ordinary implementation", Executor: "native", Workflow: "software-engineering"}})
	if err != nil {
		t.Fatalf("optional stock artifacts blocked taskless implementation: %v", err)
	}
	if outcome, _ := dispatch.ClassifyOutcome(out, err); outcome != "completed" || out.Queue != nil || out.Observation == nil || out.Observation.Terminal.Kind != executor.TerminalReportComplete {
		t.Fatalf("taskless run did not complete: %+v", out)
	}
	f.argv(t, "codex", 1) // Same-run positive control: the native engine ran.
	entered := map[string]bool{}
	for _, receipt := range out.Observation.Events {
		if receipt.Event == nil || receipt.Event.Kind != "state_ack" {
			continue
		}
		var state struct{ State string }
		if err = json.Unmarshal(receipt.Event.Payload, &state); err != nil {
			t.Fatal(err)
		}
		entered[state.State] = true
	}
	for _, name := range []string{"todo", "claimed", "in_progress"} {
		if !entered[name] {
			t.Fatalf("stock start path skipped %s: %v", name, entered)
		}
	}
	record := f.record(t, out.RunID)
	implemented := false
	for _, visit := range record.StageVisits {
		if visit.Stage == "needs_design" || visit.Stage == "design_ready" {
			t.Fatalf("optional artifact stage visited: %+v", visit)
		}
		implemented = implemented || visit.Stage == "in_progress"
	}
	if !implemented || f.gates.calls == 0 {
		t.Fatalf("stock work/gates were skipped: visits=%+v gates=%d", record.StageVisits, f.gates.calls)
	}
}
