package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"wefthq.dev/weft/core/testutil/gitfixture"
)

func worktreeCharacterizationGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	return gitfixture.Run(t, root, args...)
}

func worktreeCharacterizationListing(t *testing.T, repo string) ([]string, string) {
	t.Helper()
	listing := strings.ReplaceAll(worktreeCharacterizationGit(t, repo, "worktree", "list", "--porcelain"), "\r\n", "\n")
	var paths []string
	for _, line := range strings.Split(listing, "\n") {
		if path, ok := strings.CutPrefix(line, "worktree "); ok {
			paths = append(paths, filepath.ToSlash(path))
		}
	}
	return paths, listing
}

func worktreeCharacterizationRepo(t *testing.T) (Provisioner, string, string) {
	t.Helper()
	requireUnixWorktreeLock(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git not available: %v", err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("LC_ALL", "C")
	repo := t.TempDir()
	gitfixture.Init(t, repo, gitfixture.InitOptions{Config: [][2]string{{"user.name", "Test"}, {"user.email", "test@example.invalid"}}})
	worktreeCharacterizationGit(t, repo, "branch", "source")
	worktreeCharacterizationGit(t, repo, "symbolic-ref", "HEAD", "refs/heads/source")
	worktreeCharacterizationGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
		"-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "source head")
	// All provisioned roots, including leftovers under test, belong to t.TempDir.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	p, err := NewProvisioner(ModeWorktree)
	if err != nil {
		t.Fatal(err)
	}
	return p, repo, tmp
}

// Characterizes current behaviour: branches are task-derived or caller-named,
// start at source HEAD, and survive cleanup, preventing reuse of the same name.
func TestWorktreeCharacterizationBranchBaseAndReuse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		branch string
		want   string
	}{
		{name: "default", want: "weft-ws-characterization"},
		{name: "explicit", branch: "custom-output", want: "custom-output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, repo, tmp := worktreeCharacterizationRepo(t)
			if _, ok := p.(TeardownVerifier); !ok {
				t.Fatal("worktree provisioner does not implement TeardownVerifier")
			}
			ctx := context.Background()
			opts := ProvisionOpts{RunID: "fixture-run", TaskID: "characterization", RepoURL: repo, Branch: tc.branch}
			base := worktreeCharacterizationGit(t, repo, "rev-parse", "HEAD")
			if main := worktreeCharacterizationGit(t, repo, "rev-parse", "main"); main == base {
				t.Fatal("precondition: source HEAD must differ from main")
			}
			ws, err := p.Provision(ctx, opts)
			if err != nil {
				t.Fatal(err)
			}
			if filepath.Dir(ws.RootDir) != tmp || !strings.HasPrefix(filepath.Base(ws.RootDir), "weft-wt-characterization-") {
				t.Fatalf("RootDir = %q, want weft-wt-characterization-* under %q", ws.RootDir, tmp)
			}
			if got := worktreeCharacterizationGit(t, ws.RootDir, "branch", "--show-current"); got != tc.want {
				t.Fatalf("branch = %q, want %q", got, tc.want)
			}
			if got := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD"); got != base {
				t.Fatalf("worktree HEAD = %q, want source HEAD %q", got, base)
			}
			root, err := filepath.EvalSymlinks(ws.RootDir)
			if err != nil {
				t.Fatal(err)
			}
			registration := filepath.ToSlash(root)
			if paths, got := worktreeCharacterizationListing(t, repo); !slices.Contains(paths, registration) {
				t.Fatalf("new worktree registration missing:\n%s", got)
			}
			for _, phase := range []string{"while directory exists", "after cleanup"} {
				if phase == "after cleanup" {
					if err := p.Cleanup(ctx, ws); err != nil {
						t.Fatal(err)
					}
					if _, err := os.Stat(ws.RootDir); !os.IsNotExist(err) {
						t.Fatalf("root after cleanup: want not-exist, got %v", err)
					}
					if paths, got := worktreeCharacterizationListing(t, repo); slices.Contains(paths, registration) {
						t.Fatalf("normal cleanup left registration:\n%s", got)
					}
					if got := worktreeCharacterizationGit(t, repo, "rev-parse", "refs/heads/"+tc.want); got != base {
						t.Fatalf("branch after cleanup = %q, want %q", got, base)
					}
				}
				duplicate, err := p.Provision(ctx, opts)
				if duplicate != nil || err == nil {
					t.Fatalf("%s: duplicate Provision = (%v, %v), want nil workspace and error", phase, duplicate, err)
				}
				if !strings.Contains(err.Error(), "git worktree add:") || !strings.Contains(err.Error(), "a branch named '"+tc.want+"' already exists") {
					t.Fatalf("%s: unexpected branch collision error: %v", phase, err)
				}
			}
		})
	}
}

// Pins checked cleanup: a Git refusal preserves disk and registration so an
// operator can release the lock and retry without losing workspace evidence.
func TestWorktreeCleanupReturnsGitRemoveError(t *testing.T) {
	p, repo, _ := worktreeCharacterizationRepo(t)
	ctx := context.Background()
	ws, err := p.Provision(ctx, ProvisionOpts{RunID: "fixture-run", TaskID: "locked", RepoURL: repo})
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(ws.RootDir)
	if err != nil {
		t.Fatal(err)
	}
	worktreeCharacterizationGit(t, repo, "worktree", "lock", "--reason", "characterization", ws.RootDir)
	out, err := exec.Command("git", "-C", repo, "worktree", "remove", "--force", "--", ws.RootDir).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "locked working tree") {
		t.Fatalf("precondition: single-force git removal = %v, output=%s; want locked-tree refusal", err, out)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		err := p.Cleanup(ctx, ws)
		if err == nil || !strings.Contains(err.Error(), "git worktree remove:") {
			t.Fatalf("Cleanup attempt %d = %v, want Git removal error", attempt, err)
		}
		if _, err := os.Stat(ws.RootDir); err != nil {
			t.Fatalf("Cleanup attempt %d lost preserved root: %v", attempt, err)
		}
		paths, listing := worktreeCharacterizationListing(t, repo)
		if !slices.Contains(paths, filepath.ToSlash(root)) || !strings.Contains(listing, "locked characterization") {
			t.Fatalf("Cleanup attempt %d: want retained locked registration, got:\n%s", attempt, listing)
		}
	}
	worktreeCharacterizationGit(t, repo, "worktree", "unlock", ws.RootDir)
	if err := p.Cleanup(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ws.RootDir); !os.IsNotExist(err) {
		t.Fatalf("root after retry: %v", err)
	}
	if paths, listing := worktreeCharacterizationListing(t, repo); slices.Contains(paths, filepath.ToSlash(root)) {
		t.Fatalf("retry left registration:\n%s", listing)
	}
}
