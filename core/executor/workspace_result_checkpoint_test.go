package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// checkpointForResult is the gate-only checkpoint a managed run saved for ws.
// It carries no result identity of its own: resume derives it from the record.
func checkpointForResult(ws *Workspace) *GateCheckpoint {
	return &GateCheckpoint{
		TaskID: ws.TaskID, WorkspacePath: ws.RootDir,
		LeaseToken: ws.ManagedIdentity.Lease.Token, LeaseGeneration: ws.ManagedIdentity.Lease.Generation,
	}
}

func requireCheckpointResultRecovery(t *testing.T, ref *WorkspaceResultRef, err error) {
	t.Helper()
	var recovery *WorkspaceResultRecoveryError
	if !errors.As(err, &recovery) || ref != nil {
		t.Fatalf("checkpoint result = %+v, %v; want WorkspaceResultRecoveryError and no reference", ref, err)
	}
}

// A resumed managed checkpoint names its committed result: the record's
// repository, branch and pinned base, and the branch head as the snapshot.
func TestCaptureCheckpointWorkspaceResultNamesCommittedBranch(t *testing.T) {
	_, ws := resultFixture(t)
	base := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
	managedCommit(t, ws.RootDir, "delivered")
	head := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")

	ref, err := CaptureCheckpointWorkspaceResult(context.Background(), checkpointForResult(ws))
	if err != nil {
		t.Fatal(err)
	}
	want := WorkspaceResultRef{RepositoryCommonDir: ws.ManagedIdentity.RepositoryCommonDir, Branch: ws.ManagedIdentity.Branch, BaseCommit: base, HeadCommit: head}
	if ref == nil || *ref != want {
		t.Fatalf("checkpoint result = %+v, want %+v", ref, want)
	}
	if branchHead := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", ws.ManagedIdentity.Branch); branchHead != head {
		t.Fatalf("branch head %s, want %s", branchHead, head)
	}
}

// The record is bound to the checkpoint's acquisition before it can name a
// result: a record for another grant, task or root is refused.
func TestCaptureCheckpointWorkspaceResultRefusesForeignRecord(t *testing.T) {
	for name, mutate := range map[string]func(*GateCheckpoint){
		"lease_token":      func(cp *GateCheckpoint) { cp.LeaseToken = "other-token" },
		"lease_generation": func(cp *GateCheckpoint) { cp.LeaseGeneration = "99" },
		"task":             func(cp *GateCheckpoint) { cp.TaskID = "other-task" },
		"root": func(cp *GateCheckpoint) {
			cp.WorkspacePath = filepath.Join(filepath.Dir(cp.WorkspacePath), "tree-other")
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, ws := resultFixture(t)
			managedCommit(t, ws.RootDir, "delivered")
			cp := checkpointForResult(ws)
			mutate(cp)
			ref, err := CaptureCheckpointWorkspaceResult(context.Background(), cp)
			requireCheckpointResultRecovery(t, ref, err)
		})
	}
}

// Without its allocation record a managed checkpoint has no result identity.
func TestCaptureCheckpointWorkspaceResultRefusesMissingRecord(t *testing.T) {
	for name, cp := range map[string]func(*Workspace) *GateCheckpoint{
		"record_removed": func(ws *Workspace) *GateCheckpoint {
			if err := os.Remove(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)); err != nil {
				t.Fatal(err)
			}
			return checkpointForResult(ws)
		},
		"relative_path": func(ws *Workspace) *GateCheckpoint {
			cp := checkpointForResult(ws)
			cp.WorkspacePath = "tree"
			return cp
		},
		"nil_checkpoint": func(*Workspace) *GateCheckpoint { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			_, ws := resultFixture(t)
			ref, err := CaptureCheckpointWorkspaceResult(context.Background(), cp(ws))
			requireCheckpointResultRecovery(t, ref, err)
		})
	}
}

// A result that is no longer reachable, or never committed, refuses completion.
func TestCaptureCheckpointWorkspaceResultRefusesUnreachableResult(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, ws *Workspace, base string){
		"branch_moved": func(t *testing.T, ws *Workspace, base string) {
			worktreeCharacterizationGit(t, ws.RootDir, "update-ref", ws.ManagedIdentity.Branch, base)
		},
		"branch_deleted": func(t *testing.T, ws *Workspace, _ string) {
			worktreeCharacterizationGit(t, ws.RootDir, "update-ref", "-d", ws.ManagedIdentity.Branch)
		},
		"head_not_descended": func(t *testing.T, ws *Workspace, base string) {
			worktreeCharacterizationGit(t, ws.RootDir, "checkout", "-q", "--orphan", "orphan-scratch")
			managedCommit(t, ws.RootDir, "orphan")
			orphan := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
			worktreeCharacterizationGit(t, ws.RootDir, "update-ref", ws.ManagedIdentity.Branch, orphan)
			worktreeCharacterizationGit(t, ws.RootDir, "symbolic-ref", "HEAD", ws.ManagedIdentity.Branch)
			worktreeCharacterizationGit(t, ws.RootDir, "update-ref", "-d", "refs/heads/orphan-scratch")
		},
		"dirty_tree": func(t *testing.T, ws *Workspace, _ string) {
			if err := os.WriteFile(filepath.Join(ws.RootDir, "uncommitted.txt"), []byte("lost"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, ws := resultFixture(t)
			base := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
			managedCommit(t, ws.RootDir, "delivered")
			damage(t, ws, base)
			ref, err := CaptureCheckpointWorkspaceResult(context.Background(), checkpointForResult(ws))
			requireCheckpointResultRecovery(t, ref, err)
		})
	}
}
