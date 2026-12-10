//go:build darwin || linux

package executor

import (
	"errors"
	"os/exec"
	"testing"
)

func assertSnapshotSourceUnchanged(t *testing.T) {
	t.Helper()
	read := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	head, status := read("rev-parse", "HEAD"), read("status", "--porcelain")
	t.Cleanup(func() {
		if read("rev-parse", "HEAD") != head || read("status", "--porcelain") != status {
			t.Error("source checkout changed during fixture")
		}
	})
}

func TestUncommittedSnapshotCannotBecomeManagedResult(t *testing.T) {
	for _, route := range []string{"gate", "acceptance", "continuation"} {
		t.Run(route, func(t *testing.T) {
			assertSnapshotSourceUnchanged(t)
			_, ws := resultFixture(t)
			managedCommit(t, ws.RootDir, "ordinary")
			ordinary := *resultCapture(t, ws)
			lease := managedTestLease().Ref
			check := func(ref WorkspaceResultRef) error {
				switch route {
				case "gate":
					_, err := CaptureWorkspaceGateSnapshot(t.Context(), ws, lease, true)
					return err
				case "acceptance":
					_, err := CaptureWorkspaceResult(t.Context(), ws, lease)
					return err
				default:
					return ValidateManagedStartResult(t.Context(), ws.RepoURL, &ref)
				}
			}
			if err := check(ordinary); err != nil {
				t.Fatalf("ordinary committed control refused: %v", err)
			}
			worktreeCharacterizationGit(t, ws.RootDir, "commit", "-q", "--allow-empty", "-m", "fixture snapshot", "-m", "Weft-Result-Kind: uncommitted_snapshot/v1")
			managedCommit(t, ws.RootDir, "descendant")
			snapshot := ordinary
			snapshot.HeadCommit = worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
			var refusal *WorkspaceResultRecoveryError
			if err := check(snapshot); !errors.As(err, &refusal) {
				t.Fatalf("marked ancestor admitted to %s: %v", route, err)
			}
		})
	}
}

func TestFindUncommittedSnapshot(t *testing.T) {
	assertSnapshotSourceUnchanged(t)
	_, ws := resultFixture(t)
	managedCommit(t, ws.RootDir, "ordinary")
	ref := *resultCapture(t, ws)
	if oid, err := FindUncommittedSnapshot(t.Context(), ref); err != nil || oid != "" {
		t.Fatalf("ordinary ref = %q, %v", oid, err)
	}
	worktreeCharacterizationGit(t, ws.RootDir, "commit", "-q", "--allow-empty", "-m", "marked", "-m", "Weft-Result-Kind: uncommitted_snapshot/v1")
	marked := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
	managedCommit(t, ws.RootDir, "after")
	ref.HeadCommit = worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
	if oid, err := FindUncommittedSnapshot(t.Context(), ref); err != nil || oid != marked {
		t.Fatalf("marked ancestor = %q, %v, want %s", oid, err, marked)
	}
	ref.Branch += "-missing"
	if oid, err := FindUncommittedSnapshot(t.Context(), ref); err == nil || oid != "" {
		t.Fatalf("unreadable ref = %q, %v", oid, err)
	}
}
