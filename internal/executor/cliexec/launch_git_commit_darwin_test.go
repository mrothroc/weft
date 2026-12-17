package cliexec

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestEngineCommitStderrClean(t *testing.T) {
	// Fixture Git commands run outside the launch filter. Strip inherited repository
	// selectors and trace destinations before creating the first fixture.
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, value)
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, placement := range []string{"ordinary", "adhoc"} {
		t.Run(placement, func(t *testing.T) {
			t.Setenv("LC_ALL", "C")
			t.Setenv("GIT_DEFAULT_REF_FORMAT", "files")
			source := repositoryFixture(t)
			fixture, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("TMPDIR", fixture)
			for _, setting := range [][2]string{
				{"user.name", "Fixture"}, {"user.email", "fixture@example.invalid"},
				{"core.hooksPath", filepath.Join(fixture, "no-hooks")}, {"commit.gpgsign", "false"},
				{"maintenance.auto", "true"}, {"maintenance.pack-refs.enabled", "true"},
				{"maintenance.autoDetach", "false"},
			} {
				repositoryGit(t, source, "config", setting[0], setting[1])
			}
			repositoryGit(t, source, "-c", "maintenance.auto=false", "commit", "--allow-empty", "-qm", "seed")
			seed := repositoryGit(t, source, "rev-parse", "HEAD")
			const branch = "weft/lease/fixture"
			const leaseRef = "refs/heads/" + branch
			worktree := filepath.Join(fixture, "worktree")
			repositoryGit(t, source, "worktree", "add", "-qb", branch, worktree)
			for i := range 60 {
				repositoryGit(t, source, "update-ref", fmt.Sprintf("refs/heads/weft/lease/loose-%02d", i), seed)
			}
			if err := os.WriteFile(filepath.Join(worktree, "change"), []byte("staged change\n"), 0o600); err != nil { // #nosec G703 -- fixture worktree is rooted in t.TempDir.
				t.Fatal(err)
			}
			repositoryGit(t, worktree, "add", "change")
			stagedTree := repositoryGit(t, worktree, "write-tree")
			common := repositoryGit(t, worktree, "rev-parse", "--path-format=absolute", "--git-common-dir")
			gitdir := repositoryGit(t, worktree, "rev-parse", "--absolute-git-dir")

			tracePath := filepath.Join(fixture, "trace.json")
			tempRecord := filepath.Join(fixture, "engine-tmpdir")
			engine := filepath.Join(fixture, "engine")
			executortest.WriteFakeEngine(t, engine, `#!/bin/sh
set -eu
printf '%s' "$TMPDIR" > "$1"
export GIT_TRACE2_EVENT="$2"
exec git commit -m 'engine commit'
`)
			lockPath := filepath.Join(common, "packed-refs.lock")
			denyPackedRefsLock(t, common, lockPath)

			ctx := t.Context()
			if placement == "adhoc" {
				ctx = executor.WithLeaseBinding(ctx, executor.LeaseBinding{Run: executor.RunBinding{Placement: placement}})
				ctx = WithManagedLaunchGit(ctx, &executor.ManagedWorkspaceGit{
					RootDir: worktree, SourceRoot: filepath.Dir(common), CommonDir: common, GitDir: gitdir, Branch: leaseRef,
				})
			}
			result := Run(ctx, Invocation{Binary: engine, Dir: worktree, Args: []string{tempRecord, tracePath}})
			if result.Class != execproc.Success || result.Err != nil || result.ExitCode != 0 {
				t.Fatalf("engine commit failed (%v, exit %d): %v\n%s", result.Class, result.ExitCode, result.Err, result.Stderr)
			}
			checkEngineCommitStderr(t, result.Stderr, lockPath)
			checkEngineCommitTrace(t, tracePath)

			temp, err := os.ReadFile(tempRecord) // #nosec G304 -- path in t.TempDir.
			if err != nil {
				t.Fatal(err)
			}
			if scoped := strings.HasPrefix(string(temp), filepath.Join(fixture, "weft-engine-")); scoped != (placement == "adhoc") {
				t.Errorf("engine TMPDIR %q does not match launch placement %q", temp, placement)
			}
			head := repositoryGit(t, worktree, "rev-parse", "HEAD")
			if ref := repositoryGit(t, worktree, "rev-parse", leaseRef); head == seed || ref != head {
				t.Errorf("lease ref did not advance to the new HEAD: seed=%s HEAD=%s ref=%s", seed, head, ref)
			}
			if got := repositoryGit(t, worktree, "show", "-s", "--format=%P%n%T", head); got != seed+"\n"+stagedTree {
				t.Errorf("commit parent and tree = %q, want %q", got, seed+"\n"+stagedTree)
			}
		})
	}
}

func denyPackedRefsLock(t *testing.T, common, lockPath string) {
	t.Helper()
	var stat unix.Stat_t
	if err := unix.Stat(common, &stat); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Chflags(common, int(stat.Flags)); err != nil {
			t.Errorf("restore common directory flags: %v", err)
		}
	})
	if err := unix.Chflags(common, int(stat.Flags|unix.UF_IMMUTABLE)); err != nil {
		t.Fatalf("make common directory immutable: %v", err)
	}
	file, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 G703 -- fixture path from t.TempDir.
	if err == nil {
		_ = file.Close()
	}
	if !errors.Is(err, unix.EPERM) {
		t.Fatalf("create %s returned %v, want EPERM", lockPath, err)
	}
}

func checkEngineCommitStderr(t *testing.T, stderr, lockPath string) {
	t.Helper()
	// Known Git bug in post-commit AUTO_MERGE cleanup, fixed upstream in d8e4585822.
	// A backlog follow-up removes this allowance from TestEngineCommitStderrClean
	// once the installed Git includes the upstream fix.
	allowed := "error: Unable to create '" + lockPath + "': Operation not permitted"
	for line := range strings.SplitSeq(stderr, "\n") {
		if allowed != "" && line == allowed {
			t.Log(line)
			allowed = ""
			continue
		}
		if strings.Contains(line, "error:") || strings.Contains(line, "fatal:") || strings.Contains(line, "task 'pack-refs' failed") {
			t.Errorf("unexpected git commit stderr: %s", line)
		}
	}
}

func checkEngineCommitTrace(t *testing.T, tracePath string) {
	t.Helper()
	trace, err := os.Open(tracePath) // #nosec G304 -- path in t.TempDir.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = trace.Close() }()
	decoder := json.NewDecoder(trace)
	commitTraced := false
	for {
		var event struct {
			Event string   `json:"event"`
			Name  string   `json:"name"`
			Argv  []string `json:"argv"`
		}
		if err := decoder.Decode(&event); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("decode git Trace2 event: %v", err)
		}
		if event.Event == "cmd_name" && event.Name == "commit" {
			commitTraced = true
		}
		// With hooks and signing disabled, this fixture's commit has no child processes.
		if event.Event == "child_start" {
			t.Errorf("git commit started a child process: %q", event.Argv)
		}
	}
	if !commitTraced {
		t.Error("git commit missing from Trace2")
	}
}
