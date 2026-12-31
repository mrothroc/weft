package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func TestWorkspaceGateSnapshotPrivateCheckout(t *testing.T) {
	_, source, base := managedWorktreeFixture(t)
	p, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{SourceRoot: source, BaseDir: base, Lease: managedTestLease(), PrivateStore: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	ws, err := p.Provision(ctx, ProvisionOpts{RunID: "private", Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Cleanup(ctx, ws) }()
	snapshot, err := CaptureWorkspaceGateSnapshot(ctx, ws, managedTestLease().Ref, true)
	if err != nil {
		t.Fatal(err)
	}
	common := func(root string) string {
		return worktreeCharacterizationGit(t, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	}
	if snapshot.CheckoutCommonDir != common(ws.RootDir) || snapshot.ResultRef.RepositoryCommonDir != common(source) {
		t.Fatalf("private checkout and retained result: %+v", snapshot)
	}
}

func TestWorkspaceGateSnapshotPinnedDirtyAndTerminal(t *testing.T) {
	_, ws := resultFixture(t)
	base := ws.ManagedIdentity.BaseCommit
	managedCommit(t, ws.RootDir, "delivered")
	snapshot, err := CaptureWorkspaceGateSnapshot(t.Context(), ws, managedTestLease().Ref, true)
	if err != nil || !snapshot.Managed || snapshot.Dirty || snapshot.ResultRef.BaseCommit != base || snapshot.ResultRef.HeadCommit == base {
		t.Fatalf("committed snapshot: %+v %v", snapshot, err)
	}
	if ws.ManagedIdentity.result != nil {
		t.Fatal("gate snapshot cached a terminal delivery")
	}
	if err := os.WriteFile(filepath.Join(ws.RootDir, "untracked"), []byte("dirty"), 0600); err != nil {
		t.Fatal(err)
	} // #nosec G703 -- test-owned workspace.
	dirty, err := CaptureWorkspaceGateSnapshot(t.Context(), ws, managedTestLease().Ref, true)
	if err != nil || !dirty.Dirty || dirty.ResultRef != snapshot.ResultRef {
		t.Fatalf("dirty snapshot: %+v %v", dirty, err)
	}
	if _, err := CaptureWorkspaceResult(t.Context(), ws, managedTestLease().Ref); err == nil {
		t.Fatal("gate capture relaxed strict terminal capture")
	}
}
func TestWorkspaceGateSnapshotMissingIdentity(t *testing.T) {
	// Missing identity is a pre-Git boundary; a repository cannot affect this result.
	ws := &Workspace{RootDir: t.TempDir()}
	for _, workspace := range []*Workspace{nil, ws} {
		if _, err := CaptureWorkspaceGateSnapshot(t.Context(), workspace, managedTestLease().Ref, true); err == nil {
			t.Fatal("known managed capture silently disappeared")
		}
	}
	if snapshot, err := CaptureWorkspaceGateSnapshot(t.Context(), nil, LeaseRef{}, false); err != nil || snapshot != nil {
		t.Fatal("non-managed capture changed")
	}
}
func TestGateCaptureDeadlineIsNotProviderRetry(t *testing.T) {
	for _, afterTimeout := range []bool{false, true} {
		t.Run(map[bool]string{false: "first_call", true: "after_retry"}[afterTimeout], func(t *testing.T) {
			recovery := &WorkspaceResultRecoveryError{Err: context.DeadlineExceeded}
			errs := []error{recovery}
			results := []gate.RunResult{{}}
			if afterTimeout {
				errs = append([]error{context.DeadlineExceeded}, errs...)
				results = append(results, gate.RunResult{})
			}
			runner := &sequenceGateRunner{errs: errs, results: results}
			r := NewRunnerRuntime(TaskLease{}, nil, nil, runner, &optionRecordingTaskSource{})
			waits := 0
			r.retryWaitFunc = func(context.Context, time.Duration) error { waits++; return nil }
			_, err := r.retryGate(t.Context(), gate.StageOutput{})
			var typed *WorkspaceResultRecoveryError
			want := 1
			if afterTimeout {
				want = 2
			}
			if !errors.As(err, &typed) || runner.callIdx != want || waits != want-1 {
				t.Fatalf("capture entered provider retry: err=%v calls=%d waits=%d", err, runner.callIdx, waits)
			}
		})
	}
}

func TestWorkspaceGateSnapshotEarlyPathsNeverInvokeGit(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "git-called")
	if err := os.WriteFile(filepath.Join(root, "git"), []byte("#!/bin/sh\nprintf called > \"$WEFT_TEST_GIT_MARKER\"\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root)
	t.Setenv("WEFT_TEST_GIT_MARKER", marker)
	for _, ws := range []*Workspace{nil, {RootDir: root}, {RootDir: root, ManagedIdentity: &ManagedWorkspaceIdentity{}}} {
		if snapshot, err := CaptureWorkspaceGateSnapshot(t.Context(), ws, LeaseRef{}, false); err != nil || snapshot != nil {
			t.Fatalf("standalone path did work: %+v %v", snapshot, err)
		}
	}
	for _, ws := range []*Workspace{nil, {RootDir: root}} {
		_, err := CaptureWorkspaceGateSnapshot(t.Context(), ws, LeaseRef{}, true)
		var recovery *WorkspaceResultRecoveryError
		if !errors.As(err, &recovery) {
			t.Fatalf("missing identity did not recover: %v", err)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("early capture invoked Git: %v", err)
	}
}
