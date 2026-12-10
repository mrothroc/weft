package worker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// managedResumeFixture is a managed worker restarting with a gate-only
// checkpoint whose gates all passed, over a real managed worktree and record.
type managedResumeFixture struct {
	wl      *WorkerLoop
	backend *resumeMockBackend
	store   *resumeMockCheckpointStore
	cp      executor.GateCheckpoint
	ws      *executor.Workspace
	base    string
}

func newManagedResumeFixture(t *testing.T) managedResumeFixture {
	t.Helper()
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}
	gateRunner := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate runner must not run: every checkpoint gate already passed")
		return nil, nil
	}}
	wl := newWorkerLoopForResume(backend, gateRunner, store)
	provider := materializeContractProvider(t)
	wl.provisioner = provider

	cp := validCheckpoint(t)
	ref := executor.LeaseRef{Token: cp.LeaseToken, Generation: cp.LeaseGeneration}
	scoped, err := provider.ScopeManagedLease(ref, time.Minute, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	ws, err := scoped.Provision(context.Background(), executor.ProvisionOpts{RunID: "resume-run", Lease: ref, TaskID: cp.TaskID})
	if err != nil {
		t.Fatal(err)
	}
	cp.WorkspacePath = ws.RootDir
	cp.PassedGates = []gate.GateResult{{Passed: true, GateName: "verification"}, {Passed: true, GateName: "code_review"}}
	return managedResumeFixture{wl: wl, backend: backend, store: store, cp: cp, ws: ws, base: resumeGit(t, ws.RootDir, "rev-parse", "HEAD")}
}

func resumeGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func resumeCommit(t *testing.T, root, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0o600); err != nil {
		t.Fatal(err)
	}
	resumeGit(t, root, "add", "--", name)
	resumeGit(t, root, "commit", "-q", "-m", name)
	return resumeGit(t, root, "rev-parse", "HEAD")
}

// A managed gate-only resume completes with the named, validated result: the
// record's repository and lease branch, the pinned base and the branch head.
func TestWorkerLoop_ResumeManagedCompletionNamesWorkspaceResult(t *testing.T) {
	f := newManagedResumeFixture(t)
	head := resumeCommit(t, f.ws.RootDir, "delivered")
	f.store.add(f.cp)

	if err := f.wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.backend.completeCalls) != 1 {
		t.Fatalf("complete calls = %d, want 1; escalations=%+v", len(f.backend.completeCalls), f.backend.escalateCalls)
	}
	want := executor.WorkspaceResultRef{
		RepositoryCommonDir: f.ws.ManagedIdentity.RepositoryCommonDir, Branch: f.ws.ManagedIdentity.Branch,
		BaseCommit: f.base, HeadCommit: head,
	}
	got := f.backend.lastCompleteResult.WorkspaceResultRef
	if got == nil || *got != want {
		t.Fatalf("completed result reference = %+v, want %+v", got, want)
	}
	if branchHead := resumeGit(t, f.ws.RootDir, "rev-parse", want.Branch); branchHead != head {
		t.Fatalf("lease branch head %s, want %s", branchHead, head)
	}
	if f.store.count() != 0 {
		t.Fatal("accepted completion must clear its checkpoint")
	}
}

// A managed resume whose result is unreachable or uncommitted refuses
// completion: nothing is reported or escalated and the checkpoint is retained
// for inspection.
func TestWorkerLoop_ResumeManagedUnreachableResultRetained(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, f managedResumeFixture){
		"branch_moved": func(t *testing.T, f managedResumeFixture) {
			resumeGit(t, f.ws.RootDir, "update-ref", f.ws.ManagedIdentity.Branch, f.base)
		},
		"branch_deleted": func(t *testing.T, f managedResumeFixture) {
			resumeGit(t, f.ws.RootDir, "update-ref", "-d", f.ws.ManagedIdentity.Branch)
		},
		"dirty_tree": func(t *testing.T, f managedResumeFixture) {
			if err := os.WriteFile(filepath.Join(f.ws.RootDir, "uncommitted.txt"), []byte("lost"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newManagedResumeFixture(t)
			resumeCommit(t, f.ws.RootDir, "delivered")
			damage(t, f)
			f.store.add(f.cp)

			cp := f.cp
			err := f.wl.processCheckpoint(context.Background(), &cp)
			var recovery *executor.WorkspaceResultRecoveryError
			if !errors.As(err, &recovery) {
				t.Fatalf("processCheckpoint error = %v, want WorkspaceResultRecoveryError", err)
			}
			if len(f.backend.completeCalls) != 0 || len(f.backend.escalateCalls) != 0 || len(f.backend.failCalls) != 0 {
				t.Fatalf("unreachable result reported: complete=%d escalate=%+v fail=%v", len(f.backend.completeCalls), f.backend.escalateCalls, f.backend.failCalls)
			}
			if f.store.count() != 1 {
				t.Fatal("checkpoint with an unreachable result must be retained for inspection")
			}
		})
	}
}

// A managed worker resuming a checkpoint whose allocation record is gone
// fails closed: it is retained and nothing is reported.
func TestWorkerLoop_ResumeManagedMissingRecordRetained(t *testing.T) {
	f := newManagedResumeFixture(t)
	resumeCommit(t, f.ws.RootDir, "delivered")
	if err := os.Remove(filepath.Join(filepath.Dir(f.ws.RootDir), "record.json")); err != nil {
		t.Fatal(err)
	}
	f.store.add(f.cp)

	if err := f.wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.backend.completeCalls) != 0 || len(f.backend.escalateCalls) != 0 || f.store.count() != 1 {
		t.Fatalf("missing record: complete=%d escalations=%+v retained=%d", len(f.backend.completeCalls), f.backend.escalateCalls, f.store.count())
	}
}

// A nonmanaged worker keeps its contract: no result reference is required,
// and a gate-only resume completes without one.
func TestWorkerLoop_ResumeNonmanagedCompletesWithoutResultRef(t *testing.T) {
	store := newResumeMockCheckpointStore()
	backend := &resumeMockBackend{}
	gateRunner := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate runner must not run: every checkpoint gate already passed")
		return nil, nil
	}}
	wl := newWorkerLoopForResume(backend, gateRunner, store)
	cp := validCheckpoint(t)
	cp.PassedGates = []gate.GateResult{{Passed: true, GateName: "verification"}, {Passed: true, GateName: "code_review"}}
	store.add(cp)

	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(backend.completeCalls) != 1 || backend.lastCompleteResult.WorkspaceResultRef != nil {
		t.Fatalf("nonmanaged resume: complete=%d ref=%+v, want one completion without a reference", len(backend.completeCalls), backend.lastCompleteResult.WorkspaceResultRef)
	}
}
