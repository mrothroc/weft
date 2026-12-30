//go:build weft_repo_lint && unix

package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/internal/executor/cliexec"
)

func TestLintSelection(t *testing.T) {
	t.Chdir(t.TempDir())
	writeFixture(t, "go.work", "go 1.27\nuse (\n .\n ./core\n ./sdlc-contract\n)\n", 0600)
	for _, tc := range []struct {
		in, want string
		base     bool
	}{
		{". ./core/pkg", ". ./core/pkg", false}, {"./...", "./... ./core/... ./sdlc-contract/...", false},
		{"wefthq.dev/weft/pkg", "wefthq.dev/weft/pkg", true},
		{"./pkg wefthq.dev/weft/pkg", "", false}, {"-fix", "", false}, {"./../other", "", false}, {"./... ./pkg", "", false},
	} {
		args := append([]string{"-timeout=14m0s", "-count=1", "-v"}, strings.Fields(tc.in)...)
		before := slices.Clone(args)
		got, base, err := lintPackages(args)
		if !slices.Equal(before, args) || (err != nil) != (tc.want == "") || strings.Join(got, " ") != tc.want || base != tc.base {
			t.Errorf("%s: %q base=%v err=%v", tc.in, got, base, err)
		}
	}
}

func TestLintRequiresCompletedChecks(t *testing.T) {
	var b strings.Builder
	for _, name := range checks {
		if checkEvents(strings.NewReader(b.String()), io.Discard) == nil {
			t.Fatalf("missing %s accepted", name)
		}
		fmt.Fprintf(&b, "{\"Action\":\"pass\",\"Test\":%q}\n", name)
	}
	if err := checkEvents(strings.NewReader(b.String()), io.Discard); err != nil {
		t.Fatal(err)
	}
	const clean = `{"Issues":[],"Report":{"Linters":[{"Name":"errcheck","Enabled":true},{"Name":"gosec","Enabled":true}]}}`
	for _, tc := range []struct {
		data string
		rc   int
		ok   bool
	}{
		{clean, 0, true}, {clean, 42, false}, {clean, 2, false}, {clean + "stats", 0, false},
		{strings.Replace(clean, "[]", "[{}]", 1), 42, true}, {strings.Replace(clean, "[]", "[{}]", 1), 0, false},
		{strings.ReplaceAll(clean, "gosec", "unused"), 0, false}, {strings.ReplaceAll(clean, "errcheck", "unused"), 0, false},
	} {
		if _, err := decodeReport([]byte(tc.data), tc.rc); (err == nil) != tc.ok {
			t.Errorf("report %q exit %d: %v", tc.data, tc.rc, err)
		}
	}
}

func TestLintPreservesDisabledHooks(t *testing.T) {
	root := t.TempDir()
	gitfixture.Init(t, root, gitfixture.InitOptions{})
	git := func(args ...string) string { return gitfixture.Run(t, root, args...) }
	git("config", "core.hooksPath", os.DevNull)
	git("commit", "--allow-empty", "-qm", "base")
	base := git("rev-parse", "HEAD")
	const branch = "weft/lease/test"
	git("switch", "-c", branch, base)
	t.Chdir(root)
	engine := func(args ...string) string {
		r := cliexec.Run(t.Context(), cliexec.Invocation{AdapterKind: "codex", Binary: "git", Dir: root, Args: args, EnvAllowlist: []string{"PATH", "TMPDIR"}})
		if r.Err != nil {
			t.Fatalf("engine git %v: %v %s", args, r.Err, r.Stderr)
		}
		return strings.TrimSpace(r.Stdout)
	}
	if engine("config", "--get", "core.hooksPath") != os.DevNull {
		t.Fatal("engine lost source hook setting")
	}
	engine("commit", "--allow-empty", "-qm", "first")
	engine("commit", "--allow-empty", "-qm", "second")
	head := git("rev-parse", "HEAD")
	if rev, land, err := lintRevision(branch, head); err != nil || land || rev != base {
		t.Fatalf("multi-commit base %s, %v", rev, err)
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	// Observe only. Do not supply the override on behalf of the runner.
	writeFixture(t, filepath.Join(bin, "git"), `#!/bin/sh
case " $* " in
  *" log --topo-order "*)
    case " $* " in *" -c core.hooksPath=/dev/null "*) echo snapshot > "`+bin+`/observed";; *) exit 53;; esac ;;
esac
exec "`+real+`" "$@"
`, 0700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	writeFixture(t, "dirty.go", "package fixture\n", 0600)
	ref := executor.WorkspaceResultRef{RepositoryCommonDir: filepath.Join(root, ".git"), BaseCommit: base, HeadCommit: head, Branch: "refs/heads/" + branch}
	if _, err := executor.FindUncommittedSnapshot(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	if fixtureData(t, filepath.Join(bin, "observed")) != "snapshot\n" || git("config", "--get", "core.hooksPath") != os.DevNull {
		t.Fatal("snapshot guard missing")
	}
	git("config", "--unset", "core.hooksPath")
	if got := engine("config", "--default=unset", "--get", "core.hooksPath"); got != "unset" {
		t.Fatalf("unexpected default %q", got)
	}
	if got, err := gitRead("config", "--get", "core.hooksPath"); err != nil || got != os.DevNull {
		t.Fatalf("lint hooksPath=%q %v", got, err)
	}
}

func lengthFixture(t *testing.T) string {
	t.Helper()
	source := repoRoot(t)
	root := t.TempDir()
	gitfixture.Init(t, root, gitfixture.InitOptions{})
	t.Chdir(root)
	for _, name := range []string{"lint-file-length", "file-length-config.sh", "file-length-allowlist.txt"} {
		file := filepath.Join("internal/scripts", name)
		writeFixture(t, file, fixtureData(t, filepath.Join(source, file)), 0700)
	}
	// Isolate the length phase from the cost of a real analyzer invocation.
	bin := t.TempDir()
	var script strings.Builder
	script.WriteString("#!/bin/sh\nset -eu\ntest \"$GIT_TERMINAL_PROMPT\" = 0\nif read -r line; then exit 9; fi\n")
	for _, name := range checks {
		fmt.Fprintf(&script, "echo '{\"Action\":\"pass\",\"Test\":\"%s\"}'\n", name)
	}
	writeFixture(t, filepath.Join(bin, "go"), script.String(), 0700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return root
}

func TestRepositoryLintPrecheckRecord(t *testing.T) {
	lengthFixture(t)
	args := []string{"-timeout=14m0s", "-count=1", "-v", "./other"}
	run := func(fail bool) string {
		t.Helper()
		var stderr strings.Builder
		if err := runRepositoryLint(args, &stderr); (err != nil) != fail {
			t.Fatalf("want failure=%t, got %v", fail, err)
		}
		return stderr.String()
	}
	const prefix = "WEFT_GO_TEST_PRECHECK/"
	if strings.Contains(run(false), prefix) {
		t.Fatal("reported clean lint")
	}
	for _, name := range []string{"a.go", "b.go"} {
		writeFixture(t, name, "package fixture\n"+strings.Repeat("// padding\n", 1000), 0600)
	}
	got := run(true)
	const want = `WEFT_GO_TEST_PRECHECK/v1 lint ["OVER_CAP: a.go (1001 lines, cap 1000)","OVER_CAP: b.go (1001 lines, cap 1000)"]`
	if strings.Count(got, prefix) != 1 || !strings.Contains(got, "\n"+want+"\n") {
		t.Fatal(got)
	}
	if err := os.Remove("internal/scripts/lint-file-length"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(run(true), prefix) {
		t.Fatal("misreported launch failure")
	}
}

func TestLintWholeTreeLength(t *testing.T) {
	root := lengthFixture(t)
	args := []string{"-timeout=14m0s", "-count=1", "-v", "./other"}
	for _, tc := range []struct {
		file string
		cap  int
	}{{"sample.go", 1000}, {"sample_test.go", 1500}} {
		writeFixture(t, tc.file, strings.Repeat("// padding\n", tc.cap+1), 0600)
		if err := repositoryLint(args); err == nil {
			t.Fatalf("missed untracked %s", tc.file)
		}
		gitfixture.Run(t, root, "add", tc.file)
		if err := repositoryLint(args); err == nil {
			t.Fatalf("missed tracked %s", tc.file)
		}
		writeFixture(t, tc.file, strings.Repeat("// padding\n", tc.cap), 0600)
		if err := repositoryLint(args); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLintVerifiedInstall(t *testing.T) {
	source := repoRoot(t)
	root := t.TempDir()
	t.Chdir(root)
	for _, name := range []string{resolver, "internal/scripts/golangci-config-verify"} {
		writeFixture(t, name, fixtureData(t, filepath.Join(source, name)), 0700)
	}
	writeFixture(t, "Makefile", "print-golangci-lint-version:\n\t@echo v2.0.0\n", 0600)
	writeFixture(t, "go.mod", "module example.invalid\ngo 1.27.0\n", 0600)
	writeFixture(t, "internal/scripts/golangci-lint.sum", "v2.0.0 h1:fixture\n", 0600)
	cache, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", cache)
	out, err := exec.Command(resolver, "dir", "v2.0.0").Output()
	if err != nil {
		t.Fatal(err)
	}
	keyed := strings.TrimSpace(string(out))
	build := filepath.Join(filepath.Dir(keyed), "bin.fixture")
	bin := filepath.Join(build, "golangci-lint")
	script := `#!/bin/sh
case "$*" in
 --version) echo "golangci-lint has version 2.0.0 built with go1.27.3";;
 "config verify") test ! -e invalid;;
 *) exit 1;;
esac
`
	writeFixture(t, bin, script, 0700)
	if err := os.Symlink(filepath.Base(build), keyed); err != nil {
		t.Fatal(err)
	}
	path := keyed + ":" + os.Getenv("PATH")
	t.Setenv("PATH", path)
	expect := func(landing, ok bool) {
		t.Helper()
		got, err := resolveLinter(root, landing)
		if (err == nil) != ok || ok && got != bin {
			t.Fatalf("landing=%t want success=%t, got %q %v", landing, ok, got, err)
		}
	}
	expect(false, false) // Present on PATH without a receipt.
	receipt := fmt.Sprintf("module_sum=h1:fixture\nbinary_sha256=%x\ngo_version=go1.27.3\n", sha256.Sum256([]byte(script)))
	writeFixture(t, bin+".receipt", receipt, 0600)
	expect(false, true)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	expect(false, false)
	expect(true, true)
	t.Setenv("PATH", keyed+":"+path)
	expect(true, false)
	t.Setenv("PATH", path)
	writeFixture(t, "invalid", "", 0600)
	expect(true, false)
	if err := os.Remove("invalid"); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, bin, script+"\n", 0700)
	expect(true, false)
}
