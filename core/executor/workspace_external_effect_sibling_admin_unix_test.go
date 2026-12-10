//go:build unix

package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// siblingAdminFixture is a source repository with one settled sibling worktree
// and a git wrapper that records each fsck exit, so a test can order its steps
// on the scan's own progress instead of on elapsed time.
type siblingAdminFixture struct {
	source, common, sibling, logDir, logName string
	snapshot                                 *effectSnapshot
}

func newSiblingAdminFixture(t *testing.T) *siblingAdminFixture {
	t.Helper()
	source := baselineSource(t)
	baselineGit(t, source, "worktree", "add", "-q", "-b", "weft/lease/settled", "--", filepath.Join(t.TempDir(), "settled"), "HEAD")
	common, err := filepath.EvalSymlinks(filepath.Join(source, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, logDir, logName := t.TempDir(), t.TempDir(), "fsck.log"
	log := filepath.Join(logDir, logName)
	script := "#!/bin/sh\n'" + git + "' \"$@\"\nrc=$?\ncase \" $* \" in *\" fsck \"*) echo \"fsck $rc\" >> '" + log + "' ;; esac\nexit $rc\n"
	baselineWrite(t, filepath.Join(bin, "git"), []byte(script), 0700)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	snapshot, err := newEffectSnapshot(context.Background(), source, effectOptions(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snapshot.close)
	return &siblingAdminFixture{source: source, common: common, sibling: filepath.Join(common, "worktrees", "arriving"), logDir: logDir, logName: logName, snapshot: snapshot}
}

func (f *siblingAdminFixture) inventory(ctx context.Context) error {
	_, _, _, err := (&effectGraphReader{snapshot: f.snapshot, expectedRoot: f.source, expectedCommon: f.common}).inventory(ctx, f.source)
	return err
}

func (f *siblingAdminFixture) fsckExits(t *testing.T) []string {
	t.Helper()
	logs, err := os.OpenRoot(f.logDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = logs.Close() }() // Root close is cleanup; the log read is checked below.
	data, err := logs.ReadFile(f.logName)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Fields(strings.ReplaceAll(string(data), "fsck ", ""))
}

// The administrative states Git passes through while it creates or removes a
// sibling worktree. Each is written here exactly as Git leaves it mid-step.
var siblingAdminStates = []struct {
	name  string
	write func(t *testing.T, f *siblingAdminFixture)
}{
	{"gitdir before HEAD", func(t *testing.T, f *siblingAdminFixture) {
		baselineWrite(t, filepath.Join(f.sibling, "gitdir"), []byte(filepath.Join(f.source, "arriving", ".git")+"\n"), 0600)
		baselineWrite(t, filepath.Join(f.sibling, "commondir"), []byte("../..\n"), 0600)
	}},
	{"commondir created before its content", func(t *testing.T, f *siblingAdminFixture) {
		baselineWrite(t, filepath.Join(f.sibling, "gitdir"), []byte(filepath.Join(f.source, "arriving", ".git")+"\n"), 0600)
		baselineWrite(t, filepath.Join(f.sibling, "commondir"), nil, 0600)
	}},
	{"index created before its content", func(t *testing.T, f *siblingAdminFixture) {
		baselineWrite(t, filepath.Join(f.sibling, "gitdir"), []byte(filepath.Join(f.source, "arriving", ".git")+"\n"), 0600)
		baselineWrite(t, filepath.Join(f.sibling, "commondir"), []byte("../..\n"), 0600)
		baselineWrite(t, filepath.Join(f.sibling, "HEAD"), []byte("ref: refs/heads/weft/lease/settled\n"), 0600)
		baselineWrite(t, filepath.Join(f.sibling, "index"), nil, 0600)
	}},
}

// A baseline that overlaps weft's own worktree allocation or removal must wait
// for it rather than report the half-written sibling as an unreadable baseline.
func TestEffectInventoryWaitsForWeftWorktreeAdministration(t *testing.T) {
	for _, state := range siblingAdminStates {
		t.Run(state.name, func(t *testing.T) {
			f := newSiblingAdminFixture(t)
			if err := f.inventory(t.Context()); err != nil {
				t.Fatalf("quiescent control: %v", err)
			}
			before := len(f.fsckExits(t))
			// The test holds the lock weft's allocator and remover hold.
			release, err := lockWorktreeCommonDirectory(t.Context(), f.common)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if err := os.Mkdir(f.sibling, 0700); err != nil {
				t.Fatal(err)
			}
			state.write(t, f)
			done := make(chan error, 1)
			go func() { done <- f.inventory(t.Context()) }()
			// Hang watchdog only: progress is the scan's own first fsck exit.
			watchdog := time.After(60 * time.Second)
			var result error
			finished := false
			for len(f.fsckExits(t)) == before && !finished {
				select {
				case result = <-done:
					finished = true
				case <-watchdog:
					t.Fatal("hang watchdog: no integrity check ran")
				case <-time.After(5 * time.Millisecond):
				}
			}
			exits := f.fsckExits(t)
			if len(exits) == before {
				t.Fatalf("inventory returned before any integrity check: %v", result)
			}
			first := exits[before]
			if first == "0" {
				// This Git does not read the state; nothing to wait for.
				if !finished {
					result = <-done
				}
				if result != nil {
					t.Fatalf("inventory failed although integrity passed: %v", result)
				}
				t.Skipf("%s is not observed by this Git's fsck", state.name)
			}
			if finished {
				t.Fatalf("inventory refused weft's own in-flight worktree administration without waiting for its allocator (fsck exit %s): %v", first, result)
			}
			// The allocator finishes its step and releases the lock.
			if err := os.RemoveAll(f.sibling); err != nil {
				t.Fatal(err)
			}
			release()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("inventory refused weft's own in-flight worktree administration (first fsck exit %s): %v", first, err)
				}
			case <-watchdog:
				t.Fatal("hang watchdog: inventory did not finish after the allocator released")
			}
		})
	}
}

// Fail-closed controls. A writer outside weft's lock gets no tolerance, and an
// allocator that never finishes costs the baseline its existing budget, no more.
func TestEffectInventoryStillRefusesUnsettledWorktreeAdministration(t *testing.T) {
	for _, state := range siblingAdminStates[1:] { // observed by every supported Git
		t.Run("foreign writer/"+state.name, func(t *testing.T) {
			f := newSiblingAdminFixture(t)
			if err := os.Mkdir(f.sibling, 0700); err != nil {
				t.Fatal(err)
			}
			state.write(t, f)
			if err := f.inventory(t.Context()); err == nil {
				t.Fatal("inventory accepted a half-written sibling that no weft allocator owns")
			}
			if exits := f.fsckExits(t); len(exits) != 2 || exits[0] == "0" || exits[1] == "0" {
				t.Fatalf("want one unlocked and one locked integrity check, both refused; got exits %v", exits)
			}
		})
	}
	t.Run("allocator never releases", func(t *testing.T) {
		f := newSiblingAdminFixture(t)
		release, err := lockWorktreeCommonDirectory(t.Context(), f.common)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if err := os.Mkdir(f.sibling, 0700); err != nil {
			t.Fatal(err)
		}
		siblingAdminStates[1].write(t, f)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := f.inventory(ctx); err == nil {
			t.Fatal("inventory accepted a sibling whose allocator never finished")
		}
		if exits := f.fsckExits(t); len(exits) != 1 {
			t.Fatalf("integrity must not run again without the lock; got exits %v", exits)
		}
	})
}
