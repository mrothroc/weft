//go:build unix

package dispatch_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// nonProjectAdhocFixture is a git repository with no .weft marker: the source is
// a repository but not a weft project, so run state must leave it untouched.
func nonProjectAdhocFixture(t *testing.T) (string, dispatch.Deps) {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	fixtureGitInit(t, root)
	fixtureGit(t, root, "config", "user.name", "Fixture")
	fixtureGit(t, root, "config", "user.email", "fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "source.txt"), []byte("initial\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "result.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "add", ".")
	fixtureGit(t, root, "commit", "-qm", "initial")

	engine := &adhocEngine{t: t}
	gates := &contentGate{}
	a := &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), Capabilities: runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, LeaseTiming: &dispatch.AdhocLeaseTiming{TTL: leaseTTL(), RenewalCadence: leaseCadence()}}
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	return root, dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Adhoc: a}
}

// TestNonProjectAdhocFixtureStartsNoBackgroundMaintenance proves the fixture
// disables Git's background maintenance. Recent Git spawns
// `git maintenance run --auto --quiet --detach` after `git commit`; that
// detached process creates and removes `.git/objects/maintenance.lock` while
// snapshotDir walks and then reads `.git`, which is the recorded flake.
func TestNonProjectAdhocFixtureStartsNoBackgroundMaintenance(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "git-trace2.json")
	t.Setenv("GIT_TRACE2_EVENT", trace)

	root, _ := nonProjectAdhocFixture(t)

	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatalf("read fixture Git trace: %v", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.Contains(line, `"maintenance"`) {
			continue
		}
		var event struct {
			Event string   `json:"event"`
			Argv  []string `json:"argv"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}
		if event.Event == "child_start" && len(event.Argv) > 1 && event.Argv[1] == "maintenance" {
			t.Fatalf("fixture started background Git maintenance: %v", event.Argv)
		}
	}
	// Commands the code under test runs later in this repository cannot carry a
	// `-c` flag, so the repository config is what suppresses maintenance there.
	if got := fixtureGit(t, root, "config", "--get", "maintenance.auto"); got != "false" {
		t.Errorf("fixture maintenance.auto = %q, want false", got)
	}
	if got := fixtureGit(t, root, "config", "--get", "gc.auto"); got != "0" {
		t.Errorf("fixture gc.auto = %q, want 0", got)
	}
}

func snapshotDir(t *testing.T, root string, skip func(rel string) bool) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if skip != nil && skip(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(path) // #nosec G122 -- reads files beneath this test's own t.TempDir.
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func changedPaths(before, after map[string]string) []string {
	var changed []string
	for path, digest := range after {
		if before[path] != digest {
			changed = append(changed, path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			changed = append(changed, path)
		}
	}
	sort.Strings(changed)
	return changed
}

// assertGitChangesAttributable fails on any .git change that is not the
// retained lease result. The exclusion list is intentionally narrow and each
// entry is named with the code that retains it.
func assertGitChangesAttributable(t *testing.T, source string, before, after map[string]string) {
	t.Helper()
	for _, rel := range changedPaths(before, after) {
		switch {
		// Retained result ref and its reflog (core/executor managed worktree
		// commit, workspace_snapshot_git.go).
		case strings.HasPrefix(rel, "refs/heads/weft/lease/"):
		case strings.HasPrefix(rel, "logs/refs/heads/weft/lease/"):
		// A packed retained ref is written by git into packed-refs.
		case rel == "packed-refs":
		// Managed worktree administration is created and removed by the
		// provisioner (core/executor/workspace_worktree_managed.go).
		case strings.HasPrefix(rel, "worktrees/"):
		// Content-addressed objects created only by the retained commit.
		case strings.HasPrefix(rel, "objects/") && rel != "objects/info/packs":
		// Workspace record/worktree lock files opened in the common directory
		// (core/executor/workspace_worktree_lock.go).
		case rel == "weft-worktree.lock":
		case strings.HasPrefix(rel, "weft-record-") && strings.HasSuffix(rel, ".lock"):
		default:
			t.Fatalf("unattributable .git change under %s: %s", source, rel)
		}
	}
}

func leaseTTL() time.Duration     { return time.Minute }
func leaseCadence() time.Duration { return 10 * time.Second }

func TestAdhocNonProjectSourceKeepsRunStateUnderRuntimeRoot(t *testing.T) {
	root, deps := nonProjectAdhocFixture(t)
	beforeWork := snapshotDir(t, root, func(rel string) bool {
		return rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator))
	})
	beforeGit := snapshotDir(t, filepath.Join(root, ".git"), nil)

	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if out.Result == nil || out.Result.RefName == "" {
		t.Fatalf("missing retained result: %+v", out)
	}

	afterWork := snapshotDir(t, root, func(rel string) bool {
		return rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator))
	})
	if !reflect.DeepEqual(beforeWork, afterWork) {
		t.Fatalf("source working tree changed:\nbefore=%v\nafter=%v", beforeWork, afterWork)
	}
	if _, err := os.Stat(filepath.Join(root, ".weft")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("non-project source gained .weft run state: %v", err)
	}
	afterGit := snapshotDir(t, filepath.Join(root, ".git"), nil)
	assertGitChangesAttributable(t, root, beforeGit, afterGit)

	layout, err := deps.Adhoc.RuntimeInputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(filepath.ToSlash(root)))
	storeRoot := layout.AdhocStateRoot(hex.EncodeToString(sum[:]))
	for _, path := range []string{
		filepath.Join(storeRoot, ".weft", "daemon.db"),
		filepath.Join(storeRoot, "source"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("expected run state under runtime root at %s: %v", path, err)
		}
	}
}

func TestAdhocWorktreeUsesProjectStore(t *testing.T) {
	main := t.TempDir()
	main, err := filepath.EvalSymlinks(main)
	if err != nil {
		t.Fatal(err)
	}
	fixtureGitInit(t, main)
	fixtureGit(t, main, "config", "user.name", "Fixture")
	fixtureGit(t, main, "config", "user.email", "fixture@example.invalid")
	if err := os.MkdirAll(filepath.Join(main, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, ".weft", "project-root"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, "source.txt"), []byte("initial\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, "result.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Real projects ignore .weft, so a linked worktree does not inherit it.
	if err := os.WriteFile(filepath.Join(main, ".gitignore"), []byte("/.weft/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, main, "add", ".")
	fixtureGit(t, main, "commit", "-qm", "initial")
	linked := filepath.Join(t.TempDir(), "linked")
	fixtureGit(t, main, "worktree", "add", "--detach", linked, "HEAD")

	engine := &adhocEngine{t: t}
	gates := &contentGate{}
	a := &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), Capabilities: runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, LeaseTiming: &dispatch.AdhocLeaseTiming{TTL: leaseTTL(), RenewalCadence: leaseCadence()}}
	resolver, err := process.NewProcessResolver(t.Context(), main, nil)
	if err != nil {
		t.Fatal(err)
	}
	deps := dispatch.Deps{ProjectRoot: linked, ProcessResolver: resolver, Adhoc: a}
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if out.Result == nil || out.Result.RefName == "" {
		t.Fatalf("missing retained result: %+v", out)
	}
	if _, err := os.Stat(filepath.Join(main, ".weft", "daemon.db")); err != nil {
		t.Fatalf("expected project run state at %s: %v", filepath.Join(main, ".weft", "daemon.db"), err)
	}
	if _, err := os.Stat(filepath.Join(linked, ".weft")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("linked worktree gained .weft run state: %v", err)
	}
	// The retained ref lives in the shared common directory of the linked worktree.
	common := fixtureGit(t, main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if _, err := os.Stat(filepath.Join(common, "refs", "heads", strings.TrimPrefix(out.Result.RefName, "refs/heads/"))); err != nil {
		t.Fatalf("retained ref %q not in shared common dir %s: %v", out.Result.RefName, common, err)
	}
}
