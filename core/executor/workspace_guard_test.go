package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceGuardReadiness(t *testing.T) {
	for _, fault := range []string{"valid", "missing_marker", "foreign_repo", "missing_record", "foreign_lease", "foreign_record", "not_ready", "wrong_root", "inspection", "detached", "unreadable_head", "registration", "nil", "blank"} {
		t.Run(fault, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			provider, repo, _ := managedWorktreeFixture(t)
			ws, err := provider.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "guard-fixture", RepoURL: repo})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = provider.Cleanup(context.Background(), ws) })
			lease := managedTestLease().Ref
			path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				// #nosec G703 -- Restore only this test-owned allocation record.
				_ = os.WriteFile(path, saved, 0600)
			})
			switch fault {
			case "missing_marker":
				if err := os.Remove(filepath.Join(ws.RootDir, ".git")); err != nil {
					t.Fatal(err)
				}
			case "foreign_repo":
				_, repo, _ := worktreeCharacterizationRepo(t)
				ws.RepoURL = repo
			case "missing_record":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "foreign_lease":
				lease.Generation = "other"
			case "foreign_record", "not_ready", "inspection":
				record, err := readWorktreeRecord(path)
				if err != nil {
					t.Fatal(err)
				}
				switch fault {
				case "foreign_record":
					record.TaskID = "other"
				case "not_ready":
					record.State = worktreeRecordAllocating
				case "inspection":
					record.RecoveryDisposition = WorktreeInspectionOnly
				}
				if err := writeWorktreeRecord(path, *record); err != nil {
					t.Fatal(err)
				}
			case "detached":
				worktreeCharacterizationGit(t, ws.RootDir, "checkout", "--detach")
			case "unreadable_head", "registration":
				gitdir := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--absolute-git-dir")
				name, contents := "HEAD", "ref: refs/heads/missing-fixture\n"
				if fault == "registration" {
					name, contents = "gitdir", filepath.Join(t.TempDir(), ".git")+"\n"
				}
				if err := os.WriteFile(filepath.Join(gitdir, name), []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
			case "wrong_root":
				ws.RootDir = ws.RepoURL
			case "nil":
				ws = nil
			case "blank":
				ws = &Workspace{RootDir: "  "}
			}
			err = ValidateWorkspaceReadiness(context.Background(), ws, lease, true)
			if (err == nil) != (fault == "valid") {
				t.Fatalf("%s readiness=%v", fault, err)
			}
		})
	}
}
func TestWorkspaceGuardNonmanagedRoots(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, mode := range []WorkspaceMode{ModeTmpdir, ModeContainer, ModeTarball, ModeGitClone, ModeWorktree} {
		if err := ValidateWorkspaceReadiness(context.Background(), &Workspace{Mode: mode, RootDir: "/virtual/engine-root"}, LeaseRef{}, false); err != nil {
			t.Fatalf("nonmanaged %s contract changed: %v", mode, err)
		}
	}
}
func TestWorkspaceGuardPublication(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	provider, repo, _ := managedWorktreeFixture(t)
	p := provider.(*managedWorktreeProvisioner)
	invalidated := false
	p.writeRecord = func(path string, record WorktreeRecord) error {
		if err := writeWorktreeRecord(path, record); err != nil {
			return err
		}
		if record.State == worktreeRecordReady && !invalidated {
			invalidated = true
			return os.Remove(filepath.Join(record.RootDir, ".git"))
		}
		return nil
	}
	ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "guard-fixture", RepoURL: repo})
	if err == nil || ws == nil {
		t.Fatalf("invalid ready publication must return partial material plus error: ws=%v err=%v", ws, err)
	}
}
func TestWorkspaceGuardFailureCause(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, refused := range []bool{false, true} {
		label := "accepted"
		if refused {
			label = "refused"
		}
		t.Run(label, func(t *testing.T) {
			cause := errors.New("allocation failed")
			reporter := &stubTaskSource{}
			refusal := errors.New("terminal refused")
			if refused {
				reporter.failErr = refusal
			}
			engine := &stubEngine{}
			r := NewRunnerRuntime(newTestLease(), &stubProvisioner{provisionErr: cause}, engine, &stubGateRunner{}, reporter)
			err := r.Run(context.Background())
			var workspace *WorkspaceProvisionError
			if !errors.As(err, &workspace) || !errors.Is(err, cause) || workspace.Reason() != EscalationReasonWorkspaceFailure || !strings.HasPrefix(reporter.failReason, workspace.Reason()+":") || engine.callCount != 0 || reporter.completed {
				t.Fatalf("provision failure lost class/cause or entered engine: %v reason=%s calls=%d", err, reporter.failReason, engine.callCount)
			}
			if refused {
				var terminal *TerminalReportError
				if !errors.As(err, &terminal) || !errors.Is(err, refusal) {
					t.Fatalf("lost refusal: %v", err)
				}
			} else {
				var handled *HandledRunError
				if !errors.As(err, &handled) {
					t.Fatalf("lost handled outcome: %v", err)
				}
			}
		})
	}
}
