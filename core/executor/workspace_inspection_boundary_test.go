package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func assertInspectionLockAvailable(t *testing.T, ws *Workspace, boundary string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	unlock, err := lockWorktreeCommonDirectory(ctx, ws.ManagedIdentity.RepositoryCommonDir)
	if err != nil {
		t.Fatalf("inspection lock held at %s: %v", boundary, err)
	}
	unlock()
}

func TestManagedWorkspaceInspectionReleasesLockAtBoundaries(t *testing.T) {
	p, ws := resultFixture(t)
	ref := ws.ManagedIdentity.Lease
	if err := ValidateWorkspaceReadiness(t.Context(), ws, ref, true); err != nil {
		t.Fatal(err)
	}
	assertInspectionLockAvailable(t, ws, "readiness return")
	engine := NewExecutorEngine(func(ctx context.Context, _ TaskLease, dir string) (<-chan AdapterEvent, error) {
		if _, err := ResolveManagedWorkspaceGit(ctx, dir); err != nil {
			return nil, err
		}
		assertInspectionLockAvailable(t, ws, "engine invocation")
		ch := make(chan AdapterEvent, 1)
		ch <- AdapterEvent{Type: "complete"}
		close(ch)
		return ch, nil
	})
	lease := TaskLease{TaskID: ws.TaskID, Run: RunBinding{RunID: ws.RunID}, LeaseToken: ref.Token, LeaseGeneration: ref.Generation}
	if _, err := engine.Execute(t.Context(), lease, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := CaptureWorkspaceGateSnapshot(t.Context(), ws, ref, true); err != nil {
		t.Fatal(err)
	}
	assertInspectionLockAvailable(t, ws, "gate notification")
	source := &MockTaskSource{EscalateFn: func(context.Context, string, EscalationEvent) error {
		assertInspectionLockAvailable(t, ws, "event delivery")
		return nil
	}}
	f := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: lease, Source: source, Provisioner: p, PrepareState: func(context.Context, Finalization) error {
		assertInspectionLockAvailable(t, ws, "state notification")
		return nil
	}})
	f.SetWorkspace(ws)
	if err := f.Finalize(t.Context(), Finalization{Payload: TerminalPayload{Kind: TerminalReportEscalate}}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceResultEvidenceIgnoresOldCapture(t *testing.T) {
	_, ws := resultFixture(t)
	ref := ws.ManagedIdentity.Lease
	old := resultCapture(t, ws)
	managedCommit(t, ws.RootDir, "later")
	if err := os.WriteFile(filepath.Join(ws.RootDir, "dirty"), []byte("unfinished"), 0600); err != nil {
		t.Fatal(err)
	}
	evidence, err := captureWorkspaceResultEvidence(t.Context(), ws, ref, resultForNonSuccess)
	if err != nil || evidence.candidateValidated || !evidence.candidateObserved || !evidence.candidateDirty || evidence.candidate.HeadCommit == old.HeadCommit {
		t.Fatalf("stale or certified observation: %+v %v", evidence, err)
	}
	if *ws.ManagedIdentity.result != *old {
		t.Fatal("observation changed success cache")
	}
	if _, err := CaptureWorkspaceResult(t.Context(), ws, ref); err == nil {
		t.Fatal("dirty completion accepted")
	}
	copy := *ws
	copy.ManagedIdentity = nil
	if err := ValidateWorkspaceReadiness(t.Context(), &copy, ref, true); err != nil {
		t.Fatal("readiness acquired delivery-identity requirement", err)
	}
}

func TestManagedWorkspaceInspectionLockProbeDiscriminates(t *testing.T) {
	_, ws := resultFixture(t)
	unlock, err := lockWorktreeCommonDirectory(t.Context(), ws.ManagedIdentity.RepositoryCommonDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err = lockWorktreeCommonDirectory(ctx, ws.ManagedIdentity.RepositoryCommonDir)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("probe cannot detect held lock: %v", err)
	}
}
