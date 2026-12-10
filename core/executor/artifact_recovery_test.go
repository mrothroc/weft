package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/process"
)

func TestArtifactRecoveryFrameRejectsMalformedSuffix(t *testing.T) {
	r := &ArtifactRecovery{Version: 1, RunID: "run", Stage: "compose", Visit: 1, WorkspaceID: "workspace", WorkspaceRoot: t.TempDir(), Disposition: WorktreeRecoveryUnsettled, Validation: "unvalidated", Outputs: []ArtifactRecoveryOutput{{Name: "result", Path: ".weft/artifacts/result.md", Observation: "present"}}}
	original := "original\n{}\nWEFT_ARTIFACT_RECOVERY_V1:2\n"
	framed, err := AppendArtifactRecovery(original, r)
	if err != nil {
		t.Fatal(err)
	}
	stripped, decoded, err := ParseArtifactRecovery(framed)
	if err != nil || stripped != original || decoded.RunID != r.RunID {
		t.Fatalf("frame lost original reason: %q %+v %v", stripped, decoded, err)
	}
	for _, bad := range []string{framed[:len(framed)-1], original + "\n{}\nWEFT_ARTIFACT_RECOVERY_V1:02\n", original + "\n{}\nWEFT_ARTIFACT_RECOVERY_V1:65537\n", original + "\n{}\nWEFT_ARTIFACT_RECOVERY_V1:1\n"} {
		if _, _, err := ParseArtifactRecovery(bad); err == nil {
			t.Errorf("accepted malformed frame: %q", bad)
		}
	}
}

func TestArtifactRecoveryMetadataDoesNotFollowOutputSymlink(t *testing.T) {
	if !ArtifactPlatformSupported {
		t.Skip("collector platform unsupported")
	}
	root := t.TempDir()
	out := process.OutputArtifact{Name: "result", Path: ".weft/artifacts/result.md"}
	files, err := PrepareArtifactFiles(root, []process.OutputArtifact{out})
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	if _, hold := files.RecoveryObservations(false); hold {
		t.Fatal("fresh absent outputs created a hold")
	}
	if _, hold := files.RecoveryObservations(true); !hold {
		t.Fatal("uncertain absence released recovery")
	}
	external := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(external, []byte("outside file"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(root, out.Path)); err != nil {
		t.Fatal(err)
	}
	observations, hold := files.RecoveryObservations(false)
	if !hold || observations[0].Observation != "unsafe" {
		t.Fatalf("unsafe output was not retained: %+v", observations)
	}
}

func TestArtifactRecoveryNotificationFailureRetains(t *testing.T) {
	f := newRunnerContractFixture(t)
	ws, err := f.prov.Provision(t.Context(), ProvisionOptsFromLease(f.lease))
	if err != nil {
		t.Fatal(err)
	}
	ws.ID = "workspace"
	var reason string
	source := &MockTaskSource{FailFn: func(_ context.Context, _, message string) error { reason = message; return nil }}
	finalizer := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: f.lease, Source: source, Provisioner: f.prov})
	finalizer.SetWorkspace(ws)
	if err := finalizer.SetArtifactRecovery(&ArtifactRecovery{Version: 1, RunID: "run", Stage: "compose", Visit: 1, WorkspaceID: ws.ID, WorkspaceRoot: ws.RootDir, Disposition: WorktreeRecoveryUnsettled, Validation: "unvalidated", Outputs: []ArtifactRecoveryOutput{{Name: "result", Path: ".weft/artifacts/result.md", Observation: "present"}}}); err != nil {
		t.Fatal(err)
	}
	prepared, err := finalizer.Prepare(t.Context(), Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete}, NotificationFailure: &TerminalNotificationFailure{ReasonPrefix: "PROGRESS_REPORT_"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := finalizer.FinishRun(prepared, &ProgressReportError{Outcome: ProgressReportRefused, Err: errors.New("entry refused")}); err == nil {
		t.Fatal("notification refusal returned success")
	}
	if _, _, err := ParseArtifactRecovery(reason); err != nil {
		t.Errorf("notification Fail lost artifact descriptor: %q", reason)
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Errorf("notification Fail destroyed retained output: %v", err)
	}
}
