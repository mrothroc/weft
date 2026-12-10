//go:build linux || darwin

package executor

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"wefthq.dev/weft/core/process"
)

func TestTmpdirPreexistingDirNotCovered(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp, err := os.MkdirTemp(t.TempDir(), "private-")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	t.Setenv("WEFT_RUNTIME_DIR", tmp)
	ctx := t.Context()
	ref := LeaseRef{Token: "artifact-test-token", Generation: "1"}
	p := NewTmpdirProvisioner()
	ws, err := p.Provision(ctx, ProvisionOpts{TaskID: "preexisting-dir", RunID: "artifact-run", Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	// Create a parent after provisioning but before Prepare. Only the nested
	// artifact directory belongs to this attempt.
	if err := os.Mkdir(filepath.Join(ws.RootDir, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	const relativeOutput = ".weft/artifacts/output.md"
	outputs := []process.OutputArtifact{{Name: "output", Path: relativeOutput}}
	files, err := PrepareArtifactFiles(ws.RootDir, outputs)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	created := files.CreatedDirectories()
	if !slices.Equal(created, []string{".weft/artifacts"}) {
		t.Errorf("Prepare must record only its created directory, got %q", created)
	}
	path := filepath.Join(ws.RootDir, relativeOutput)
	const content = "stored artifact\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	collected, err := files.Collect()
	if err != nil {
		t.Fatal(err)
	}
	request := ArtifactRequest{
		Version: 1, Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "fixture"},
		Binding: ArtifactBinding{RunID: "artifact-run", Attempt: 1, Generation: ref.Generation,
			TaskRef: ws.TaskID, Actor: "executor", WorkflowDigest: "fixture", Stage: "compose", Visit: 1},
		Outputs: outputs, Files: collected,
	}
	SealArtifactRequest(&request)
	ack := ArtifactAck{
		Version: 1, Phase: request.Phase, Binding: request.Binding,
		OperationKey: request.OperationKey, InputDigest: request.InputDigest,
		StoredRef: "stored", Revision: "revision", Receipt: "receipt", Review: "pending",
		LifecycleAcknowledged: true, LifecycleSatisfied: true,
	}
	if err := ValidateArtifactAck(request, ack); err != nil {
		t.Fatal(err)
	}
	ws.RecordStoredArtifacts(collected, created)
	var result RunResult
	var recovery *WorkspaceResultRecoveryError
	if err := CaptureCompletionWorkspaceResult(ctx, ws, ref, &result); !errors.As(err, &recovery) || !errors.Is(recovery, ErrTmpdirWorkspaceResultUncovered) {
		t.Errorf("stored output cannot cover the pre-existing directory: got %v", err)
	}
	if err := p.Cleanup(ctx, ws); !errors.As(err, &recovery) {
		t.Errorf("teardown did not retain the uncovered directory: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != content {
		t.Errorf("retention did not preserve the stored file: content=%q err=%v", data, err)
	}
}
