package weftlocal_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// git runs a git command in dir and fails the test on error. Used to build the
// real repositories and linked worktrees the worktree-acceptance tests exercise
// — the behavior under test (git-common-dir matching) can only be proven
// against genuine git plumbing, not a synthetic directory layout.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	// Hermetic identity + no signing/hooks so the commit succeeds regardless of
	// the developer's global git config or CI environment.
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s (in %s): %v\n%s", strings.Join(args, " "), dir, err, out)
	}
}

// initGitRepo initializes a git repository at dir with one committed file and
// returns dir. The repo has a real .git directory, so its git-common-dir is
// <dir>/.git — the anchor a linked worktree shares.
func initGitRepo(t *testing.T, dir string) string {
	t.Helper()
	git(t, dir, "init", "-q")
	// A committed HEAD is a precondition for `git worktree add`.
	if err := os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("seed\n"), 0o600); err != nil {
		t.Fatalf("write seed: %v", err)
	}
	git(t, dir, "add", "seed.txt")
	git(t, dir, "commit", "-q", "-m", "seed")
	return dir
}

// addWorktree creates a linked git worktree of repoDir at wtPath (which must not
// yet exist) and returns wtPath. The worktree lives OUTSIDE repoDir but shares
// repoDir's git-common-dir — the exact shape a parallel agent works in.
func addWorktree(t *testing.T, repoDir, wtPath string) string {
	t.Helper()
	git(t, repoDir, "worktree", "add", "-q", wtPath)
	return wtPath
}

// TestCodeReview_WorktreeOfAllowlistedRepoAccepted is the verbatim acceptance
// criterion: an agent working in a git worktree of an allowlisted repository can
// run code review with root=<worktree> WITHOUT the operator adding that worktree
// path to the allowlist by hand.
//
// The project root is a real git repo (the only allowlist entry — no
// review_roots). The worktree lives outside it and is NOT lexically within the
// allowlist, so it is admitted solely because it shares the project root's
// git-common-dir (proving "same repo"). Reads are confined to the worktree.
func TestCodeReview_WorktreeOfAllowlistedRepoAccepted(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	mainCheckout := initGitRepo(t, t.TempDir()) // allowlisted (project root)
	// The worktree path must not pre-exist; place it under a fresh temp dir.
	worktree := addWorktree(t, mainCheckout, filepath.Join(t.TempDir(), "wt"))

	// A clean, finding-free file (plus its companion test) that exists ONLY in
	// the worktree — confining to mainCheckout would reject it.
	branchFile := filepath.Join(worktree, "review.go")
	if err := os.WriteFile(branchFile, []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write worktree file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "review_test.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write companion: %v", err)
	}

	// project root = allowlisted repo; NO review_roots. Acceptance of the
	// worktree therefore depends entirely on the git-common-dir match.
	p := newCodeReviewPlugin(t, mainCheckout, nil)

	res, err := codeReview(t, p, map[string]any{
		"root":       worktree,
		"code_files": branchFile + "," + filepath.Join(worktree, "review_test.go"),
		"guidance":   "review the worktree of an allowlisted repo",
	})
	if err != nil {
		t.Fatalf("code review from a worktree of the allowlisted repo was rejected "+
			"(the worktree shares the project root's git-common-dir and must be admitted): %v", err)
	}
	var resp codeReviewResp
	if err := json.Unmarshal(res, &resp); err != nil {
		t.Fatalf("unmarshal: %v\nraw: %s", err, res)
	}
	if resp.Status == "" {
		t.Fatalf("expected a review status, got empty; raw: %s", res)
	}
	if len(resp.Findings) != 0 {
		t.Fatalf("clean worktree file produced findings (wrong tree read?): %+v", resp.Findings)
	}
}

// TestCodeReview_WorktreeConfinesToWorktreeNotWholeRepo proves admitting the
// worktree does NOT widen reads to the whole repository: a code_files entry that
// lives in the main checkout (a sibling of the worktree, under the same repo)
// but OUTSIDE the worktree root is still rejected. The confinement anchor is the
// worktree, not the shared repo.
func TestCodeReview_WorktreeConfinesToWorktreeNotWholeRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	mainCheckout := initGitRepo(t, t.TempDir())
	worktree := addWorktree(t, mainCheckout, filepath.Join(t.TempDir(), "wt"))

	inWorktree := filepath.Join(worktree, "review.go")
	if err := os.WriteFile(inWorktree, []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write in-worktree file: %v", err)
	}
	// A file under the main checkout (same repo, outside the worktree tree).
	inMain := filepath.Join(mainCheckout, "other.go")
	if err := os.WriteFile(inMain, []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write in-main file: %v", err)
	}

	p := newCodeReviewPlugin(t, mainCheckout, nil)

	_, err := codeReview(t, p, map[string]any{
		"root":       worktree,
		"code_files": inWorktree + "," + inMain,
		"guidance":   "a file outside the worktree (but in the shared repo) must be rejected",
	})
	if err == nil {
		t.Fatal("a code_files entry outside the worktree root was accepted; admitting a worktree " +
			"must confine reads to the worktree, not the whole shared repository")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "escapes the review root") {
		t.Fatalf("rejection should be the per-request confinement error 'escapes the review root', got: %v", err)
	}
}

// TestCodeReview_UnrelatedGitRepoRejected is the load-bearing mutation proof for
// the containment guarantee: a DIFFERENT git repository (not a worktree of any
// allowlisted repo) has a different git-common-dir, so it must still be rejected.
// A fix that admitted any git repo would have removed the control.
func TestCodeReview_UnrelatedGitRepoRejected(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	mainCheckout := initGitRepo(t, t.TempDir()) // allowlisted
	unrelated := initGitRepo(t, t.TempDir())    // a separate repo, NOT a worktree of mainCheckout

	f := filepath.Join(unrelated, "review.go")
	if err := os.WriteFile(f, []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	p := newCodeReviewPlugin(t, mainCheckout, nil)

	_, err := codeReview(t, p, map[string]any{
		"root":       unrelated,
		"code_files": f,
		"guidance":   "an unrelated git repo must be rejected",
	})
	if err == nil {
		t.Fatal("an unrelated git repository (different git-common-dir) was accepted; the worktree " +
			"admission must not admit arbitrary git repos")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "root") {
		t.Fatalf("rejection should mention the root parameter, got: %v", err)
	}
}

// TestCodeReview_NonRepoOutsidePathRejected is the second mutation proof: a path
// genuinely outside every allowlisted repo and NOT a git repository at all (the
// /tmp/whatever case) must still be refused. Proves the git-common-dir branch
// fails closed when git returns no repository.
func TestCodeReview_NonRepoOutsidePathRejected(t *testing.T) {
	mainCheckout := initGitRepo(t, t.TempDir()) // allowlisted git repo

	// A plain directory outside the allowlist that is not inside any git repo.
	// t.TempDir() roots are distinct and not git repositories.
	outside := t.TempDir()
	f := filepath.Join(outside, "review.go")
	if err := os.WriteFile(f, []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	p := newCodeReviewPlugin(t, mainCheckout, nil)

	_, err := codeReview(t, p, map[string]any{
		"root":       outside,
		"code_files": f,
		"guidance":   "a non-repo path outside every allowlisted repo must be rejected",
	})
	if err == nil {
		t.Fatal("a non-repo path outside the allowlist was accepted; the git-common-dir branch " +
			"must fail closed when the candidate is not in any allowlisted repository")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "root") {
		t.Fatalf("rejection should mention the root parameter, got: %v", err)
	}
}

// TestCodeReview_WorktreeRejectedWhenProjectRootNotARepo proves the admission is
// scoped to git repositories: when the allowlisted project root is NOT a git
// repo, it contributes no git-common-dir, so even a genuine worktree of some
// OTHER repo is not admitted through it. Guards against a future change that
// might match against a nil/empty cached common-dir.
func TestCodeReview_WorktreeRejectedWhenProjectRootNotARepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	if runtime.GOOS == "windows" {
		t.Skip("path semantics differ on Windows; POSIX temp layout assumed")
	}

	// Allowlisted project root is a plain (non-git) directory.
	nonRepoRoot := t.TempDir()

	// A real repo + worktree that have nothing to do with the allowlist.
	otherRepo := initGitRepo(t, t.TempDir())
	worktree := addWorktree(t, otherRepo, filepath.Join(t.TempDir(), "wt"))
	f := filepath.Join(worktree, "review.go")
	if err := os.WriteFile(f, []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	p := newCodeReviewPlugin(t, nonRepoRoot, nil)

	_, err := codeReview(t, p, map[string]any{
		"root":       worktree,
		"code_files": f,
		"guidance":   "a worktree of an unrelated repo is not admitted through a non-repo project root",
	})
	if err == nil {
		t.Fatal("a worktree of an unrelated repo was admitted through a non-git project root; " +
			"admission must require a shared git-common-dir with an allowlisted repository")
	}
}
