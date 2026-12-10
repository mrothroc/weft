package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Match the platform build constraint: non-Unix provisioners deliberately
// refuse cross-process serialization rather than running without a lock.
func requireUnixWorktreeLock(t *testing.T) {
	t.Helper()
	switch runtime.GOOS {
	case "aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios", "linux", "netbsd", "openbsd", "solaris":
		return
	default:
		t.Skipf("cross-process worktree serialization is unsupported on %s", runtime.GOOS)
	}
}

// The Git shim instruments actual metadata commands, then forwards unchanged
// arguments to real Git. It does not simulate Git results or repository state.
func TestMain(m *testing.M) {
	if os.Getenv("WEFT_TEST_REAL_GIT") != "" && strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "git" {
		os.Exit(worktreeTestGit())
	}
	os.Exit(m.Run())
}

func worktreeTestGit() int {
	args := os.Args[1:]
	metadata := false
	for i, arg := range args {
		if arg == "worktree" && i+1 < len(args) && (args[i+1] == "add" || args[i+1] == "remove") {
			metadata = true
		}
	}
	if metadata {
		marker := filepath.Join(os.Getenv("WEFT_TEST_SYNC"), "critical-section")
		f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600) //nolint:gosec // G703: parent supplies only its t.TempDir fixture path.
		if err != nil {
			fmt.Fprintln(os.Stderr, "overlapping Git metadata critical sections:", err)
			return 97
		}
		_ = f.Close()
		defer func() {
			_ = os.Remove(marker) //nolint:gosec // G703: marker is inside the parent's t.TempDir fixture.
		}()
		if os.Getenv("WEFT_TEST_ROLE") == "holder" && slices.Contains(args, "add") {
			if err := os.WriteFile(filepath.Join(os.Getenv("WEFT_TEST_SYNC"), "held"), nil, 0600); err != nil { //nolint:gosec // G703: parent supplies only its t.TempDir fixture path.
				fmt.Fprintln(os.Stderr, err)
				return 98
			}
			deadline := time.Now().Add(20 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(os.Getenv("WEFT_TEST_SYNC"), "release")); err == nil { //nolint:gosec // G703: parent supplies only its t.TempDir fixture path.
					break
				}
				if time.Now().After(deadline) {
					fmt.Fprintln(os.Stderr, "holder release timed out")
					return 98
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
	cmd := exec.Command(os.Getenv("WEFT_TEST_REAL_GIT"), args...) //nolint:gosec // G702: test parent resolves real Git with LookPath; argv is forwarded without a shell.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 99
	}
	return 0
}

func TestWorktreeProcessHelper(t *testing.T) {
	role := os.Getenv("WEFT_TEST_ROLE")
	if role == "" {
		return
	}
	requireUnixWorktreeLock(t)
	p, err := NewProvisioner(ModeWorktree)
	if err != nil {
		t.Fatal(err)
	}
	opts := ProvisionOpts{RunID: "fixture-run", TaskID: role, RepoURL: os.Getenv("WEFT_TEST_REPO")}
	if role == "waiter" {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		ws, err := p.Provision(ctx, opts)
		if ws != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("cancelled lock waiter = (%v, %v), want deadline error and no workspace", ws, err)
		}
		if err := os.WriteFile(filepath.Join(os.Getenv("WEFT_TEST_SYNC"), "cancelled"), nil, 0600); err != nil { //nolint:gosec // G703: parent supplies only its t.TempDir fixture path.
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ws, err := p.Provision(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Cleanup(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ws.RootDir); !os.IsNotExist(err) {
		t.Fatalf("cleanup root stat = %v", err)
	}
}

func TestWorktreeProcessSerialization(t *testing.T) {
	_, repo, tmp := worktreeCharacterizationRepo(t)
	alias := filepath.Join(tmp, "detached-alias")
	worktreeCharacterizationGit(t, repo, "worktree", "add", "--detach", alias)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shimDir := t.TempDir()
	shim := filepath.Join(shimDir, "git")
	if strings.HasSuffix(binary, ".exe") {
		shim += ".exe"
	}
	if err := os.Link(binary, shim); err != nil {
		data, err := os.ReadFile(binary)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(shim, data, 0700); err != nil { //nolint:gosec // G703: executable copy belongs to this test's t.TempDir.
			t.Fatal(err)
		}
	}
	syncDir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := func(role, root string) (*exec.Cmd, <-chan error, *strings.Builder) {
		cmd := exec.CommandContext(ctx, binary, "-test.run=^TestWorktreeProcessHelper$", "-test.v")
		cmd.Env = append(os.Environ(), "PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"WEFT_TEST_REAL_GIT="+realGit, "WEFT_TEST_SYNC="+syncDir, "WEFT_TEST_ROLE="+role, "WEFT_TEST_REPO="+root)
		out := new(strings.Builder)
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		return cmd, done, out
	}
	_, holderDone, holderOut := start("holder", repo)
	await := func(name string, done <-chan error, out *strings.Builder) {
		t.Helper()
		for {
			if _, err := os.Stat(filepath.Join(syncDir, name)); err == nil {
				return
			}
			select {
			case err := <-done:
				t.Fatalf("process exited before %s: %v\n%s", name, err, out.String())
			case <-ctx.Done():
				t.Fatalf("waiting for %s: %v", name, ctx.Err())
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	await("held", holderDone, holderOut)
	_, waiterDone, waiterOut := start("waiter", alias)
	await("cancelled", waiterDone, waiterOut)
	if err := os.WriteFile(filepath.Join(syncDir, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, process := range []struct {
		name string
		done <-chan error
		out  *strings.Builder
	}{
		{"holder", holderDone, holderOut}, {"waiter", waiterDone, waiterOut},
	} {
		if err := <-process.done; err != nil {
			t.Fatalf("%s process: %v\n%s", process.name, err, process.out.String())
		}
	}
	paths, listing := worktreeCharacterizationListing(t, repo)
	if len(paths) != 2 {
		t.Fatalf("unexpected leftover registrations:\n%s", listing)
	}
}

func TestWorktreeCleanupRepairsMissingRoot(t *testing.T) {
	p, repo, tmp := worktreeCharacterizationRepo(t)
	ctx := context.Background()
	ws, err := p.Provision(ctx, ProvisionOpts{RunID: "fixture-run", TaskID: "missing", RepoURL: repo})
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(ws.RootDir)
	if err != nil {
		t.Fatal(err)
	}
	manual := filepath.Join(tmp, "manual")
	worktreeCharacterizationGit(t, repo, "worktree", "add", "--detach", manual)
	if err := os.RemoveAll(ws.RootDir); err != nil {
		t.Fatal(err)
	}
	// Preserve another missing registration to prove cleanup is targeted.
	if err := os.RemoveAll(manual); err != nil {
		t.Fatal(err)
	}
	worktreeCharacterizationGit(t, repo, "worktree", "lock", "--reason", "repair", ws.RootDir)
	if err := p.Cleanup(ctx, ws); err == nil {
		t.Fatal("missing-root locked registration cleanup returned nil")
	}
	worktreeCharacterizationGit(t, repo, "worktree", "unlock", ws.RootDir)
	if err := p.Cleanup(ctx, ws); err != nil {
		t.Fatal(err)
	}
	paths, listing := worktreeCharacterizationListing(t, repo)
	if slices.Contains(paths, filepath.ToSlash(root)) {
		t.Fatalf("missing-root registration remains:\n%s", listing)
	}
	if len(paths) != 2 {
		t.Fatalf("cleanup removed unrelated registration:\n%s", listing)
	}
	if err := p.Cleanup(ctx, ws); err != nil {
		t.Fatalf("idempotent cleanup: %v", err)
	}
}

func TestWorktreeLockCancelledWaiter(t *testing.T) {
	_, repo, tmp := worktreeCharacterizationRepo(t)
	attached := filepath.Join(tmp, "attached")
	detached := filepath.Join(tmp, "detached")
	worktreeCharacterizationGit(t, repo, "worktree", "add", "-b", "attached", attached)
	worktreeCharacterizationGit(t, repo, "worktree", "add", "--detach", detached)
	unlock, err := lockWorktreeRepository(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	for _, alias := range []string{repo, attached, detached} {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		release, err := lockWorktreeRepository(ctx, alias)
		cancel()
		if release != nil {
			release()
			t.Fatalf("alias %q acquired held lock", alias)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("alias %q: %v, want deadline error", alias, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if release, err := lockWorktreeRepository(ctx, repo); release != nil || !errors.Is(err, context.Canceled) {
		if release != nil {
			release()
		}
		t.Fatalf("pre-cancelled waiter: %v, want cancellation", err)
	}
}
