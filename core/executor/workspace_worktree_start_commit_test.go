package executor

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestManagedWorktreeCertifiedStartCommit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	_, repo, tmp := worktreeCharacterizationRepo(t)
	predecessor := worktreeCharacterizationGit(t, repo, "rev-parse", "HEAD")
	managedCommit(t, repo, "later-source")
	source := worktreeCharacterizationGit(t, repo, "rev-parse", "HEAD")
	for _, start := range []string{predecessor, "HEAD", "--bad", strings.Repeat("0", 40)} {
		t.Run(start, func(t *testing.T) {
			cfg := ManagedWorktreeConfig{BaseDir: filepath.Join(tmp, "start-"+start), SourceRoot: repo}
			field := reflect.ValueOf(&cfg).Elem().FieldByName("StartCommit")
			if !field.IsValid() {
				t.Fatal("checked StartCommit is unavailable")
			}
			field.SetString(start)
			factory, err := NewManagedWorktreeProvisioner(cfg)
			if err != nil {
				if start == predecessor {
					t.Fatal(err)
				}
				return
			}
			scoped, err := factory.(LeaseWorkspaceProvisioner).ScopeManagedLease(managedTestLease().Ref, time.Second, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			ws, err := scoped.Provision(t.Context(), ProvisionOpts{RunID: "successor", TaskID: "item", Lease: managedTestLease().Ref, RepoURL: repo})
			if start != predecessor {
				if err == nil || ws != nil {
					t.Fatalf("invalid start allocated: %+v %v", ws, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD"); got != predecessor || ws.ManagedIdentity.BaseCommit != predecessor {
				t.Fatalf("start=%s base=%s want=%s", got, ws.ManagedIdentity.BaseCommit, predecessor)
			}
			if _, err = os.Stat(filepath.Join(ws.RootDir, "later-source")); !os.IsNotExist(err) {
				t.Fatal("copied later source content", err)
			}
			if got := worktreeCharacterizationGit(t, repo, "rev-parse", "HEAD"); got != source {
				t.Fatal("source checkout moved", got)
			}
			if err = scoped.Cleanup(t.Context(), ws); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestManagedWorktreeStartResultCertificate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, fault := range []string{"valid", "moved", "missing", "foreign-repository", "malformed", "different-head"} {
		t.Run(fault, func(t *testing.T) {
			p, ws := resultFixture(t)
			managedCommit(t, ws.RootDir, "delivered")
			result := resultCapture(t, ws)
			source := ws.RepoURL
			if err := p.Cleanup(t.Context(), ws); err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "moved":
				worktreeCharacterizationGit(t, source, "update-ref", result.Branch, result.BaseCommit)
			case "missing":
				worktreeCharacterizationGit(t, source, "update-ref", "-d", result.Branch)
			case "foreign-repository":
				_, source, _ = worktreeCharacterizationRepo(t)
			case "malformed":
				result.Branch = "HEAD"
			}
			start := result.HeadCommit
			if fault == "different-head" {
				start = result.BaseCommit
			}
			factory, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: filepath.Join(t.TempDir(), "workspaces"), SourceRoot: source, StartCommit: start, StartResult: result})
			if err != nil {
				if fault == "valid" {
					t.Fatal(err)
				}
				return
			}
			scoped, err := factory.(LeaseWorkspaceProvisioner).ScopeManagedLease(managedTestLease().Ref, time.Second, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			successor, err := scoped.Provision(t.Context(), ProvisionOpts{RunID: "successor", TaskID: "item", Lease: managedTestLease().Ref, RepoURL: source})
			if fault != "valid" {
				if err == nil || successor != nil {
					t.Fatalf("invalid result allocated a workspace: %+v %v", successor, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if successor.ManagedIdentity.BaseCommit != result.HeadCommit {
				t.Fatal("lost result commit")
			}
			if err = scoped.Cleanup(t.Context(), successor); err != nil {
				t.Fatal(err)
			}
		})
	}
}
