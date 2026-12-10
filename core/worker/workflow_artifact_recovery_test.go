//go:build unix

package worker

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestFailedArtifactStageRetainsDeclaredOutputs(t *testing.T) {
	files := recoveryOutputFiles()
	f := runArtifactRecoveryFixture(t, true, files, errors.New("engine exited with code -1"), false)
	assertRecoveryNotSuccessful(t, f)
	for path, want := range files {
		got, err := os.ReadFile(filepath.Join(f.provider.workspace.RootDir, path))
		if err != nil || string(got) != want {
			t.Errorf("failed stage destroyed declared output %s: got=%q err=%v", path, got, err)
		}
	}
	if f.provider.cleanupCalls != 0 || slices.Contains(f.provider.dispositions, executor.WorktreeCleanupReady) {
		t.Errorf("failed stage authorized destructive cleanup: calls=%d dispositions=%v", f.provider.cleanupCalls, f.provider.dispositions)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(f.provider.workspace.RootDir), "record.json"))
	if err != nil {
		t.Errorf("failed stage lost durable workspace record: %v", err)
		return
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record.RecoveryDisposition != executor.WorktreeRecoveryUnsettled {
		t.Errorf("reopened record does not hold failed outputs: %+v", record)
	}
}

func TestFailedArtifactStageNamesRetainedOutputs(t *testing.T) {
	f := runArtifactRecoveryFixture(t, true, recoveryOutputFiles(), errors.New("engine exit sentinel"), false)
	assertRecoveryNotSuccessful(t, f)
	_, descriptor := requireRecoveryReason(t, f.backend.reasons[0])
	assertRecoveryDescriptor(t, f, descriptor)
}

func TestFailedStageWithoutDeclaredOutputsCleansWorkspace(t *testing.T) {
	// An ignored file cannot choose the runner's preservation surface.
	f := runArtifactRecoveryFixture(t, false, map[string]string{".weft/artifacts/undeclared.md": "unrelated ignored bytes"}, errors.New("engine exit sentinel"), false)
	assertRecoveryNotSuccessful(t, f)
	assertRecoveryWorkspaceCleaned(t, f)
}

func TestFailedArtifactStageWithAbsentOutputsCleansWorkspace(t *testing.T) {
	f := runArtifactRecoveryFixture(t, true, nil, errors.New("joined engine exit sentinel"), false)
	assertRecoveryNotSuccessful(t, f)
	assertRecoveryWorkspaceCleaned(t, f)
}

func assertRecoveryWorkspaceCleaned(t *testing.T, f artifactRecoveryRun) {
	t.Helper()
	if f.provider.cleanupCalls != 1 || !slices.Contains(f.provider.dispositions, executor.WorktreeCleanupReady) {
		t.Errorf("failure without declared output changed cleanup: calls=%d dispositions=%v", f.provider.cleanupCalls, f.provider.dispositions)
	}
	if _, err := os.Stat(f.provider.workspace.RootDir); !os.IsNotExist(err) {
		t.Errorf("failure without declared output retained workspace: %v", err)
	}
	if _, _, ok := splitRecoveryReason(f.backend.reasons[0]); ok {
		t.Errorf("failure without declared output fabricated recovery descriptor: %q", f.backend.reasons[0])
	}
}

func TestTimedOutArtifactStageRetainsUnpublishedOutputs(t *testing.T) {
	f := runArtifactRecoveryFixture(t, true, recoveryOutputFiles(), nil, true)
	if !errors.Is(f.err, executor.ErrExecutionTimeout) {
		t.Fatalf("timeout classification changed: %v", f.err)
	}
	assertRecoveryNotSuccessful(t, f)
	for path, want := range recoveryOutputFiles() {
		got, err := os.ReadFile(filepath.Join(f.provider.workspace.RootDir, path))
		if err != nil || string(got) != want {
			t.Errorf("timeout destroyed unpublished output %s: got=%q err=%v", path, got, err)
		}
	}
	_, descriptor := requireRecoveryReason(t, f.backend.reasons[0])
	assertRecoveryDescriptor(t, f, descriptor)
}

func TestFailedArtifactStageRetainsPartialEmptyOutputs(t *testing.T) {
	f := runArtifactRecoveryFixture(t, true, map[string]string{".weft/artifacts/alpha.md": ""}, errors.New("engine exit sentinel"), false)
	assertRecoveryNotSuccessful(t, f)
	if info, err := os.Stat(filepath.Join(f.provider.workspace.RootDir, ".weft/artifacts/alpha.md")); err != nil || info.Size() != 0 {
		t.Errorf("failed stage discarded an empty partial output: info=%v err=%v", info, err)
	}
}
