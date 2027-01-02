//go:build unix

package dispatch_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestAdhocRedispatchResumesAtDesignReviewAfterCrash(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "codex")
	executortest.WriteFakeEngine(t, bin, adhoctest.ReviewEngine)
	fixture := adhoctest.NewReviewRecovery(t, bin)
	deps := fixture.Deps
	ctx := execproc.WithProcessIdentityProbe(t.Context(), adhoctest.SnapshotDrainProbe{})
	in := taskInput()
	in.Executor = "native"
	first, err := dispatch.NewService(deps).Dispatch(ctx, in)
	if err == nil || first.Observation == nil || !first.Observation.Terminal.Confirmed || fixture.Crash == nil || fixture.Crash.Crash.Stage != "design_ready" || string(fixture.Body) != "stored-plan\n" {
		t.Fatalf("first dispatch %v recovery %+v", err, fixture.Crash)
	}
	second, err := dispatch.NewService(deps).Dispatch(ctx, in)
	if err == nil || !strings.Contains(err.Error(), executor.RepeatedStageCrash) || second.RunID == first.RunID {
		t.Fatalf("redispatch: %v", err)
	}
	prompt, err := os.ReadFile(bin + ".3.prompt")
	if err != nil || !strings.Contains(string(prompt), "stored-plan") {
		t.Fatalf("review did not receive stored plan: %v", err)
	}
	state := adhoctest.ReadRunState(t, deps.ProjectRoot, second.RunID)
	if state.ImportedFrom != first.RunID || len(state.StageVisits) != 1 || state.StageVisits[0].Stage != "design_ready" {
		t.Fatal("unexpected recovered stages")
	}
	if term := state.StageVisits[0].Termination; term == nil || term.EngineExit != executor.RepeatedStageCrash {
		t.Fatalf("missing typed repeat diagnosis: %+v", term)
	}
}
