package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func scanFixture(t *testing.T, files map[string]string) []finding {
	t.Helper()
	root := t.TempDir()
	var names []string
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	findings, _, err := scan(root, names)
	if err != nil {
		t.Fatal(err)
	}
	return findings
}

func TestFlagsFixedCommitGitCalls(t *testing.T) {
	findings := scanFixture(t, map[string]string{
		"a/archive_test.go": `package a
import "os/exec"
func archive() { _ = exec.Command("git", "-C", "root", "archive", "0934e0bbd") }`,
		"b/const_test.go": `package b
func run(args ...string) {}
func probe() { run("git", "rev-parse", "--verify", pinned+"^{commit}") }`,
		"b/const_decl_test.go": `package b
const pinned = "c8af46cd773ebf7164342dcfa05a3ac2eaff29c6"`,
		"test/e2e/helper.go": `package e2e
func fixtureGit(args ...string) string { return "" }
func show() { _ = fixtureGit("show", "abcdef1234:file.txt") }`,
	})
	if len(findings) != 3 {
		t.Fatalf("want 3 findings, got %d: %+v", len(findings), findings)
	}
	for _, want := range []string{"git archive", "git rev-parse", "git show"} {
		found := false
		for _, f := range findings {
			found = found || strings.Contains(f.text, want)
		}
		if !found {
			t.Errorf("no finding for %s in %+v", want, findings)
		}
	}
}

func TestFlagsHistoryConditionedSkip(t *testing.T) {
	findings := scanFixture(t, map[string]string{
		"p/skip_test.go": `package p
import "testing"
func a(t *testing.T) { t.Skipf("pre-4455 revision %s unavailable in local Git history", "x") }
func b(t *testing.T) { t.Skip("Git history unavailable in the source checkout") }
func c(t *testing.T) { t.Skip("git not available") }`,
	})
	if len(findings) != 2 {
		t.Fatalf("want the two history skips, got %+v", findings)
	}
}

func TestFlagsBundledArtifactSkips(t *testing.T) {
	findings := scanFixture(t, map[string]string{
		"p/skip_test.go": `package p
import "testing"
func a(t *testing.T) { t.Skip("payload unavailable; run MAKE " + "BUILD") }
func b(t *testing.T) { t.Skipf("%s is missing; run %s", "plugin.yaml", "make build") }`,
		"internal/testutil/fixture/helper.go": `package fixture
import "testing"
const remedy = "run STAGE-BUNDLED-PACKAGE"
func require(tb testing.TB) { tb.Skipf("missing payload: " + remedy) }`,
	})
	if len(findings) != 3 {
		t.Fatalf("want three bundled prerequisite skips, got %+v", findings)
	}
	for _, f := range findings {
		if !strings.Contains(f.text, "bundled build prerequisite") {
			t.Errorf("unexpected finding: %+v", f)
		}
	}
}

func TestIgnoresUnrelatedSkipsAndBuildFailures(t *testing.T) {
	findings := scanFixture(t, map[string]string{
		"p/check_test.go": `package p
import "testing"
func f(t *testing.T) {
	t.Skip("git is unavailable")
	t.SkipNow()
	t.Fatal("missing bundled plugin; run make build")
}`,
		"p/testdata/offender_test.go": `package p
import "testing"
func f(t *testing.T) { t.Skip("run make build") }`,
	})
	if len(findings) != 0 {
		t.Fatalf("want no findings, got %+v", findings)
	}
}

func TestIgnoresRuntimeCommitsAndOutOfScopeFiles(t *testing.T) {
	findings := scanFixture(t, map[string]string{
		"q/fixture_test.go": `package q
func fixtureGit(args ...string) string { return "" }
func f(head string) { _ = fixtureGit("show", head+":result.txt"); _ = fixtureGit("cat-file", "-e", head) }
func g() { runTool("show", "0934e0bbd") }
func runTool(args ...string) {}`,
		"q/testdata/old_test.go": `package q
import "os/exec"
func h() { _ = exec.Command("git", "archive", "0934e0bbd") }`,
		"internal/prod/prod.go": `package prod
import "os/exec"
func i() { _ = exec.Command("git", "archive", "0934e0bbd") }`,
	})
	if len(findings) != 0 {
		t.Fatalf("want no findings, got %+v", findings)
	}
}

func TestScopeCoversTestSupportDirectories(t *testing.T) {
	for path, want := range map[string]bool{
		"internal/cli/x_test.go":         true,
		"test/e2e/internal/e2eutil/a.go": true,
		"internal/testutil/e2ehost/b.go": true,
		"core/testutil/gitfixture/c.go":  true,
		"internal/cli/testdata/old/d.go": false,
		"internal/cli/worker.go":         false,
		"vendor/example.com/m/m_test.go": false,
	} {
		if got := inScope(path); got != want {
			t.Errorf("inScope(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestResolvesConstantsBuiltFromConstants(t *testing.T) {
	findings := scanFixture(t, map[string]string{
		"c/derived_test.go": `package c
const pinned = "c8af46cd773ebf7164342dcfa05a3ac2eaff29c6"
const pinnedCommit = pinned + "^{commit}"
func run(args ...string) {}
func probe() { run("git", "rev-parse", "--verify", pinnedCommit) }`,
	})
	if len(findings) != 1 || !strings.Contains(findings[0].text, "git rev-parse") {
		t.Fatalf("want the derived constant flagged, got %+v", findings)
	}
}

func TestResolvesConstantsInAnyDeclarationOrder(t *testing.T) {
	findings := scanFixture(t, map[string]string{
		"d/a_test.go": `package d
const pinnedCommit = pinned + "^{commit}"
const laterCommit = later + "^{commit}"
func run(args ...string) {}
func probe() { run("git", "rev-parse", "--verify", pinnedCommit) }
func show() { run("git", "show", laterCommit) }`,
		"d/a_more_test.go": `package d
const pinned = "c8af46cd773ebf7164342dcfa05a3ac2eaff29c6"`,
		"d/z_test.go": `package d
const later = "0934e0bbd"`,
	})
	if len(findings) != 2 {
		t.Fatalf("want both forward-referencing constants flagged, got %+v", findings)
	}
}

func TestFlagsRevisionExpressionsOverAFixedCommit(t *testing.T) {
	findings := scanFixture(t, map[string]string{
		"e/rev_test.go": `package e
func run(args ...string) {}
func probe() {
	run("git", "log", "0934e0bbd..HEAD")
	run("git", "log", "HEAD...c8af46cd773e")
	run("git", "show", "0934e0bbd~1")
	run("git", "show", "0934e0bbd^")
	run("git", "rev-list", "^0934e0bbd", "HEAD")
	run("git", "show", "C8AF46CD773EBF71")
	run("git", "show", "0934e0bbd~2:go.mod")
}`,
	})
	if len(findings) != 7 {
		t.Fatalf("want every revision expression over a fixed commit flagged, got %d: %+v", len(findings), findings)
	}
}

func TestFlagsCommitConsumingSubcommands(t *testing.T) {
	findings := scanFixture(t, map[string]string{
		"f/sub_test.go": `package f
func run(args ...string) {}
func probe() {
	run("git", "reset", "--hard", "0934e0bbd")
	run("git", "switch", "--detach", "0934e0bbd")
	run("git", "cherry-pick", "0934e0bbd")
	run("git", "rebase", "--onto", "0934e0bbd", "HEAD~1")
	run("git", "branch", "old", "0934e0bbd")
	run("git", "tag", "old", "0934e0bbd")
	run("git", "update-ref", "refs/heads/old", "0934e0bbd")
}`,
	})
	if len(findings) != 7 {
		t.Fatalf("want every commit-consuming subcommand flagged, got %d: %+v", len(findings), findings)
	}
}

func TestFlagsGitExecutableGivenByPath(t *testing.T) {
	findings := scanFixture(t, map[string]string{
		"g/path_test.go": `package g
import "os/exec"
func probe() {
	_ = exec.Command("/usr/bin/git", "show", "0934e0bbd")
	_ = exec.Command("./bin/git", "archive", "0934e0bbd")
}`,
	})
	if len(findings) != 2 {
		t.Fatalf("want git given by path flagged, got %d: %+v", len(findings), findings)
	}
}

func TestIgnoresNonCommitRevisionWords(t *testing.T) {
	findings := scanFixture(t, map[string]string{
		"h/neg_test.go": `package h
func run(args ...string) {}
func probe() {
	run("git", "log", "main..HEAD")
	run("git", "show", "HEAD~1")
	run("git", "branch", "feature")
	run("git", "tag", "v1.2.3")
	run("git", "reset", "--hard", "HEAD")
	run("/usr/bin/digit", "show", "0934e0bbd")
}`,
	})
	if len(findings) != 0 {
		t.Fatalf("want no findings for runtime-resolved revisions and non-git tools, got %+v", findings)
	}
}

// A constant is visible only in the scope that declares it. A function-local
// constant must not lend its value to a same-named identifier elsewhere in the
// package, while package-level and same-scope constants still resolve.
func TestResolvesConstantsByScope(t *testing.T) {
	findings := scanFixture(t, map[string]string{
		"a/local_const_test.go": `package a
func run(args ...string) {}
func baseline() {
	const (
		oid = "abababababababababababababababababababab"
	)
	_ = oid
}`,
		"a/loop_var_test.go": `package a
func probe(old, newID string) {
	for _, oid := range []string{old, newID} {
		run("git", "-C", "root", "cat-file", "-e", oid)
	}
}`,
		"b/package_const_test.go": `package b
const pinned = "c8af46cd773ebf7164342dcfa05a3ac2eaff29c6"
func run(args ...string) {}
func probe() { run("git", "cat-file", "-e", pinned) }`,
		"c/same_scope_test.go": `package c
func run(args ...string) {}
func probe() {
	const oid = "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
	run("git", "cat-file", "-e", oid)
}`,
		"d/shadow_test.go": `package d
const oid = "efefefefefefefefefefefefefefefefefefefef"
func run(args ...string) {}
func probe(dynamic string) {
	oid := dynamic
	run("git", "cat-file", "-e", oid)
}`,
	})
	got := map[string]bool{}
	for _, f := range findings {
		got[f.path] = true
	}
	want := map[string]bool{"b/package_const_test.go": true, "c/same_scope_test.go": true}
	if len(got) != len(want) {
		t.Fatalf("want findings only in %v, got %+v", want, findings)
	}
	for path := range want {
		if !got[path] {
			t.Errorf("missing finding in %s: %+v", path, findings)
		}
	}
}
