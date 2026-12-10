package executor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Only the read responses under test are altered; other commands go to real Git.
func worktreeWarningGit(t *testing.T, mode, root string) {
	t.Helper()
	requireUnixWorktreeLock(t)
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("warning shim requires POSIX shell")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = --version ]; then printf 'git version 2.36.0\n'; exit 0; fi
if [ "$3" = "rev-parse" ] && [ "$WEFT_TEST_WARNING_MODE" = "common" ]; then
 printf '%s\n' 'warning: test Git stderr' >&2
fi
if [ "$3" = "worktree" ] && [ "$4" = "list" ] && [ "$WEFT_TEST_WARNING_MODE" = "list" ]; then
 printf '%s\n' 'warning: test Git stderr' >&2
 printf 'worktree %s\000\000' "$WEFT_TEST_WARNING_ROOT"
 exit 0
fi
if [ "$3" = "worktree" ] && [ "$4" = "list" ] && [ "$WEFT_TEST_WARNING_MODE" = "list-empty" ]; then
 printf '%s\n' 'warning: test Git stderr' >&2
 printf 'worktree \000\000worktree %s\000\000' "$WEFT_TEST_WARNING_ROOT"
 exit 0
fi
if [ "$WEFT_TEST_WARNING_MODE" = "wait" ] || { [ "$WEFT_TEST_WARNING_MODE" = "remove-wait" ] && [ "$3" = "worktree" ] && [ "$4" = "remove" ]; } || { [ "$WEFT_TEST_WARNING_MODE" = "add-wait" ] && [ "$3" = "worktree" ] && [ "$4" = "add" ]; }; then
 : > "$WEFT_TEST_WARNING_ROOT"
 exec sleep 20
fi
if [ "$WEFT_TEST_WARNING_MODE" = "fail" ]; then
 printf '%s\n' 'warning: test Git stderr' >&2
 exit 42
fi
exec "$WEFT_TEST_WARNING_REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_TEST_WARNING_REAL_GIT", realGit)
	t.Setenv("WEFT_TEST_WARNING_MODE", mode)
	t.Setenv("WEFT_TEST_WARNING_ROOT", root)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestWorktreeLockIgnoresGitStderrWarning(t *testing.T) {
	_, repo, _ := worktreeCharacterizationRepo(t)
	worktreeWarningGit(t, "common", "")
	unlock, err := lockWorktreeRepository(context.Background(), repo)
	if err != nil {
		t.Fatalf("valid common-dir stdout with stderr warning: %v", err)
	}
	unlock()
}

func TestWorktreeRegistrationIgnoresGitStderrWarning(t *testing.T) {
	p, repo, _ := worktreeCharacterizationRepo(t)
	ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", TaskID: "warning", RepoURL: repo})
	if err != nil {
		t.Fatal(err)
	}
	registered, err := worktreeRegistered(context.Background(), repo, ws.RootDir)
	if err != nil || !registered {
		t.Fatalf("precondition: real registration = (%v, %v)", registered, err)
	}
	worktreeWarningGit(t, "list", ws.RootDir)
	registered, err = worktreeRegistered(context.Background(), repo, ws.RootDir)
	if err != nil || !registered {
		t.Fatalf("valid porcelain stdout with stderr warning = (%v, %v), want registered", registered, err)
	}
}

func TestWorktreeReadErrorsKeepGitStderr(t *testing.T) {
	_, repo, _ := worktreeCharacterizationRepo(t)
	worktreeWarningGit(t, "fail", "")
	_, err := lockWorktreeRepository(context.Background(), repo)
	if err == nil || !strings.Contains(err.Error(), "warning: test Git stderr") || !strings.Contains(err.Error(), "exit status 42") {
		t.Fatalf("common-dir command failure lost stderr/exit status: %v", err)
	}
	_, err = worktreeRegistered(context.Background(), repo, repo)
	if err == nil || !strings.Contains(err.Error(), "warning: test Git stderr") || !strings.Contains(err.Error(), "exit status 42") {
		t.Fatalf("listing command failure lost stderr/exit status: %v", err)
	}
}

func TestWorktreeCleanupIgnoresUnreadableUnrelatedRegistration(t *testing.T) {
	p, repo, tmp := worktreeCharacterizationRepo(t)
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission restrictions")
	}
	ctx := context.Background()
	ws, err := p.Provision(ctx, ProvisionOpts{RunID: "fixture-run", TaskID: "readable", RepoURL: repo})
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(tmp, "aaa-unreadable")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(parent, "tree")
	worktreeCharacterizationGit(t, repo, "worktree", "add", "--detach", unrelated)
	worktreeCharacterizationGit(t, repo, "worktree", "lock", "--reason", "permission-test", unrelated)
	canonicalUnrelated, err := filepath.EvalSymlinks(unrelated)
	if err != nil {
		t.Fatal(err)
	}
	own, err := filepath.EvalSymlinks(ws.RootDir)
	if err != nil {
		t.Fatal(err)
	}
	paths, listing := worktreeCharacterizationListing(t, repo)
	unrelatedIndex := slices.Index(paths, filepath.ToSlash(canonicalUnrelated))
	ownIndex := slices.Index(paths, filepath.ToSlash(own))
	if unrelatedIndex < 0 || ownIndex <= unrelatedIndex {
		t.Fatalf("precondition: unrelated entry must precede ours:\n%s", listing)
	}
	t.Cleanup(func() {
		if err := os.Chmod(parent, 0700); err != nil {
			t.Errorf("restore parent permissions: %v", err)
		}
	})
	if err := os.Chmod(parent, 0000); err != nil {
		t.Fatal(err)
	}
	if _, err := canonicalWorktreePath(unrelated); err == nil {
		t.Skip("filesystem does not enforce unreadable parent permissions")
	}
	// Resolving the requested root still fails; only other entries are tolerated.
	if _, err := worktreeRegistered(ctx, repo, unrelated); err == nil {
		t.Fatal("unreadable requested root should remain an error")
	}
	if err := p.Cleanup(ctx, ws); err != nil {
		t.Fatalf("unrelated unreadable registration blocked cleanup: %v", err)
	}
	if _, err := os.Stat(ws.RootDir); !os.IsNotExist(err) {
		t.Fatalf("own root remains after cleanup: %v", err)
	}
	paths, listing = worktreeCharacterizationListing(t, repo)
	if !slices.Contains(paths, filepath.ToSlash(canonicalUnrelated)) {
		t.Fatalf("cleanup changed unrelated registration:\n%s", listing)
	}
}

func TestWorktreeCleanupValidatesRepoArgument(t *testing.T) {
	p, err := NewProvisioner(ModeWorktree)
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"-invalid", "project/../repo"} {
		t.Run(repo, func(t *testing.T) {
			err := p.Cleanup(context.Background(), &Workspace{RootDir: t.TempDir(), RepoURL: repo})
			want := validateGitArg("RepoURL", repo)
			if want == nil {
				t.Fatal("precondition: repo argument must fail validation")
			}
			if err == nil || err.Error() != want.Error() {
				t.Fatalf("Cleanup = %v, want argument validation error %v", err, want)
			}
		})
	}
}

func TestWorktreeRegistrationReportsCancellation(t *testing.T) {
	_, repo, _ := worktreeCharacterizationRepo(t)
	ready := filepath.Join(t.TempDir(), "ready")
	worktreeWarningGit(t, "wait", ready)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := worktreeRegistered(ctx, repo, repo); done <- err }()
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("listing exited before cancellation: %v", err)
		case <-ctx.Done():
			t.Fatal("listing never started")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("listing cancellation = %v, want context.Canceled", err)
	}
}

func TestWorktreeRegistrationSkipsEmptyPath(t *testing.T) {
	_, repo, _ := worktreeCharacterizationRepo(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	worktreeWarningGit(t, "list-empty", repo)
	registered, err := worktreeRegistered(context.Background(), repo, cwd)
	if err != nil || registered {
		t.Fatalf("empty path registered cwd = (%v, %v), want false", registered, err)
	}
	registered, err = worktreeRegistered(context.Background(), repo, repo)
	if err != nil || !registered {
		t.Fatalf("real path after empty entry = (%v, %v), want true", registered, err)
	}
}

func TestWorktreeRemoveReportsCancellation(t *testing.T) {
	p, repo, _ := worktreeCharacterizationRepo(t)
	ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", TaskID: "cancel-remove", RepoURL: repo})
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "remove-ready")
	worktreeWarningGit(t, "remove-wait", ready)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.Cleanup(ctx, ws) }()
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("Cleanup returned before remove: %v", err)
		case <-ctx.Done():
			t.Fatal("Git remove was not reached")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	err = <-done
	if _, statErr := os.Stat(ws.RootDir); statErr != nil {
		t.Errorf("cancelled remove lost root: %v", statErr)
	}
	t.Setenv("WEFT_TEST_WARNING_MODE", "")
	if cleanupErr := p.Cleanup(context.Background(), ws); cleanupErr != nil {
		t.Errorf("cleanup retry: %v", cleanupErr)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Cleanup = %v, want context.Canceled", err)
	}
}

func TestWorktreeLegacyAddReportsCancellation(t *testing.T) {
	p, repo, _ := worktreeCharacterizationRepo(t)
	ready := filepath.Join(t.TempDir(), "legacy-add-ready")
	worktreeWarningGit(t, "add-wait", ready)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type result struct {
		ws  *Workspace
		err error
	}
	done := make(chan result, 1)
	go func() {
		ws, err := p.Provision(ctx, ProvisionOpts{RunID: "fixture-run", TaskID: "legacy-cancel-add", RepoURL: repo})
		done <- result{ws, err}
	}()
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case got := <-done:
			t.Fatalf("Provision returned before add: %v", got.err)
		case <-ctx.Done():
			t.Fatal("Git add was not reached")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	got := <-done
	if got.ws != nil {
		t.Errorf("failed legacy add returned workspace: %+v", got.ws)
	}
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("Provision = %v, want context.Canceled", got.err)
	}
}
