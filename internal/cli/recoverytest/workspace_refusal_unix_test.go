//go:build darwin || linux

package recoverytest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
)

func TestAdhocRefusalAfterWork(t *testing.T) {
	// Persist the first visit so delivery is observed before beta is refused.
	workflow := strings.Replace(adhoctest.BaselineWorkflow, "executor_action: transform", "executor_action: transform, execution: {}", 1)
	deps, _, policy := adhoctest.Ranged(t, workflow, &adhoctest.BaselineGates{})
	deps.Adhoc.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
	deps.BootConfig.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}
	policy.RefuseState = "beta"
	ctx := execproc.WithProcessIdentityProbe(t.Context(), adhoctest.SnapshotDrainProbe{})
	out, err := dispatch.NewService(deps).Dispatch(ctx, dispatch.DispatchInput{
		Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"},
	})
	var refusal *executor.ProgressReportError
	if name, code := dispatch.ClassifyOutcome(out, err); name != "refused" || code != 2 || !errors.As(err, &refusal) || !strings.Contains(err.Error(), "fixture refused beta") {
		t.Fatalf("after alpha: %s/%d calls=%v err=%v", name, code, policy.Calls, err)
	}
	source := policy.Root
	layout, err := deps.Adhoc.RuntimeInputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	terminal, err := dispatch.ReadRunOutcome(layout, source, source, out.RunID, func(*os.File) (bool, error) { t.Fatal("settled run unexpectedly busy"); return false, nil })
	if err != nil || terminal == nil || terminal.Outcome != "refused" || terminal.Kind != executor.TerminalReportFail || terminal.Provider != "confirmed" || terminal.Diagnostic == nil || terminal.Diagnostic.Message != "fixture refused beta" {
		t.Fatalf("stored refusal=%+v err=%v", terminal, err)
	}
	if visits := adhoctest.ReadRunState(t, source, out.RunID).StageVisits; len(visits) != 1 || visits[0].Status != "complete" {
		t.Fatalf("expected one completed visit: %+v", visits)
	}

	branch := adhoctest.Git(t, source, "for-each-ref", "--format=%(refname:short)", "refs/heads/weft/lease")
	if !strings.HasPrefix(branch, "weft/lease/") {
		t.Fatalf("missing result branch: %q", branch)
	}
	head := adhoctest.Git(t, source, "rev-parse", branch)
	if got := adhoctest.Git(t, source, "show", branch+":result.txt"); got != "fixture stage" {
		t.Fatalf("first stage output=%q", got)
	}
	row := settledWorkspaceListRow(t, source, strings.TrimPrefix(branch, "weft/lease/"))
	if row.RunID != out.RunID || row.Disposition != executor.WorktreeInspectionOnly || row.DiscardRefusal != "" {
		t.Fatalf("retained workspace: %+v", row)
	}
	if _, err := os.Stat(row.Root); err != nil {
		t.Fatal(err)
	}
	discard := func(digest string) (string, error) {
		return callRecoveryCommand(t, recoveryCommand(t, "recovery-discard"), row.WorkspaceID, "--root", source, "--expected-record", digest, "--reason", "finished inspection")
	}
	scratch := filepath.Join(row.Root, "notes")
	if err := os.WriteFile(scratch, []byte("unsaved"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := discard(strings.Repeat("0", 64)); err == nil {
		t.Fatal("discard with stale digest succeeded")
	}
	if data, err := os.ReadFile(scratch); err != nil || string(data) != "unsaved" {
		t.Fatalf("lost uncommitted work: %q %v", data, err)
	}
	if err := os.Remove(scratch); err != nil {
		t.Fatal(err)
	}
	if result, err := discard(row.RecordDigest); err != nil {
		t.Fatalf("discard: %v %s", err, result)
	}
	if _, err := os.Stat(row.Root); !os.IsNotExist(err) || adhoctest.Git(t, source, "rev-parse", branch) != head {
		t.Fatalf("expected tree removed and branch preserved: %v", err)
	}
}
