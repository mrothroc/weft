package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests pin the skill scan SCOPE: scanRootsGlob derives the bundled-skill
// directories from the tree instead of restating them, so a new
// plugins/<name>/skills directory is covered without editing a list — and a
// glob that resolves to nothing is refused rather than silently scanned as zero.
//
// See docs/architecture/guard-scope-inventory.md: a guard's enumeration is a
// separate failure mode from its predicate, and only a coverage test ("a newly
// added in-scope item is seen") proves the enumeration rather than the firing.

// gitInitFixture makes root a git repo and stages every file already written,
// so trackedMarkdown's `git ls-files` sees them.
func gitInitFixture(t *testing.T, root string) {
	t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		// Drop inherited GIT_* so the fixture's repo is used, not an enclosing one.
		var env []string
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "GIT_WORK_TREE=") || strings.HasPrefix(kv, "GIT_INDEX_FILE=") {
				continue
			}
			env = append(env, kv)
		}
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("add", "-A")
}

func writeFixtureFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// TestDiscoverScanRoots_NewPluginSkillsDirIsScanned is the COVERAGE arm: a new
// plugins/<name>/skills directory must be discovered AND its unregistered topic
// reference must be caught. A hand-maintained list here would stay green while
// never reading the new plugin's skills.
func TestDiscoverScanRoots_NewPluginSkillsDirIsScanned(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "plugins/newcomer/skills/new.md",
		"Run `weft docs topic=definitely-not-registered` first.\n")
	gitInitFixture(t, root)

	roots, err := discoverScanRoots(root)
	if err != nil {
		t.Fatalf("discoverScanRoots = %v, want nil", err)
	}
	if len(roots) != 1 || roots[0] != "plugins/newcomer/skills" {
		t.Fatalf("discoverScanRoots = %v, want [plugins/newcomer/skills]", roots)
	}

	violations, filesScanned, gotRoots, err := scanSkillTopics(root, registeredTopics())
	if err != nil {
		t.Fatalf("scanSkillTopics = %v, want nil", err)
	}
	if filesScanned != 1 {
		t.Fatalf("filesScanned = %d, want 1 (the new plugin's skill)", filesScanned)
	}
	if len(gotRoots) != 1 || gotRoots[0] != "plugins/newcomer/skills" {
		t.Fatalf("scanSkillTopics roots = %v, want [plugins/newcomer/skills]", gotRoots)
	}
	if len(violations) != 1 || !strings.Contains(violations[0].file, "plugins/newcomer/skills/new.md") {
		t.Fatalf("violations = %+v, want the unregistered topic in plugins/newcomer/skills/new.md", violations)
	}
}

// TestDiscoverScanRoots_FailsClosedOnEmptyScope proves a glob that matches no
// skills directory is refused (exit 2 from run) rather than yielding a scope of
// zero whose scan would report OK.
func TestDiscoverScanRoots_FailsClosedOnEmptyScope(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "plugins/lonely/README.md", "no skills here\n")

	_, err := discoverScanRoots(root)
	if err == nil {
		t.Fatal("discoverScanRoots(no skills dirs) = nil, want an error")
	}
	if !strings.Contains(err.Error(), "matches no directory") {
		t.Fatalf("empty-scope error does not name the cause: %v", err)
	}
	if got := run(root); got != 2 {
		t.Fatalf("run(empty scope) = %d, want 2", got)
	}
}

// TestDiscoverScanRoots_SkipsNonDirectoryMatches proves a path that matches the
// glob but is not a directory (a file named "skills") does not enter the scope.
func TestDiscoverScanRoots_SkipsNonDirectoryMatches(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "plugins/odd/skills", "not a directory\n")
	if _, err := discoverScanRoots(root); err == nil {
		t.Fatal("discoverScanRoots(file named skills) = nil, want an empty-scope error")
	}

	writeFixtureFile(t, root, "plugins/real/skills/real.md", "Run `weft docs topic=x` first.\n")
	roots, err := discoverScanRoots(root)
	if err != nil {
		t.Fatalf("discoverScanRoots = %v, want nil", err)
	}
	if len(roots) != 1 || roots[0] != "plugins/real/skills" {
		t.Fatalf("roots = %v, want only the real skills dir", roots)
	}
}
