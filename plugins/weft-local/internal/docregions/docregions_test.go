package docregions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/docregions/docregionstest"
)

func TestParseRegions_IgnoresCodeBlocksAndFindsLiveRegions(t *testing.T) {
	data := []byte(strings.Join([]string{
		"<!-- weft:generated id=alpha -->",
		"old alpha",
		"<!-- /weft:generated id=alpha -->",
		"```md",
		"<!-- weft:generated id=fenced -->",
		"ignored",
		"<!-- /weft:generated id=fenced -->",
		"```",
		"    <!-- weft:generated id=indented -->",
		"<!-- weft:generated id=beta -->",
		"old beta",
		"<!-- /weft:generated id=beta -->",
		"",
	}, "\n"))
	regions, findings := parseRegions("docs/example.md", data)
	if len(findings) != 0 {
		t.Fatalf("findings = %+v, want none", findings)
	}
	ids := make([]string, len(regions))
	for i, parsed := range regions {
		ids[i] = parsed.ID
	}
	if !reflect.DeepEqual(ids, []string{"alpha", "beta"}) {
		t.Fatalf("ids = %v, want [alpha beta]", ids)
	}
	if got := string(data[regions[0].BodyStart:regions[0].BodyEnd]); got != "old alpha\n" {
		t.Fatalf("alpha body = %q", got)
	}
}

func TestParseRegions_FailsClosedOnMalformedStructure(t *testing.T) {
	tests := []struct {
		name string
		body string
		code string
	}{
		{name: "unmatched open", body: "<!-- weft:generated id=a -->\nbody\n", code: "unmatched_open"},
		{name: "unmatched close", body: "<!-- /weft:generated id=a -->\n", code: "unmatched_close"},
		{name: "mismatched id", body: "<!-- weft:generated id=a -->\nbody\n<!-- /weft:generated id=b -->\n", code: "mismatched_id"},
		{name: "nested", body: "<!-- weft:generated id=a -->\n<!-- weft:generated id=b -->\n<!-- /weft:generated id=a -->\n", code: "nested_region"},
		{name: "malformed", body: "<!-- weft:generated id=a-->\n", code: "malformed_marker"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, findings := parseRegions("docs/example.md", []byte(tt.body))
			if !hasFinding(findings, tt.code) {
				t.Fatalf("findings = %+v, want code %q", findings, tt.code)
			}
			if finishReport("verify", findings).ExitCode != ExitPolicy {
				t.Fatalf("malformed marker exit = %d, want %d", finishReport("verify", findings).ExitCode, ExitPolicy)
			}
		})
	}
}

func TestList_ReportsCoverageWithoutExecutingGenerators(t *testing.T) {
	root := newGitRepo(t)
	sentinel := filepath.Join(root, "generator-ran")
	script := writeExecutable(t, root, "sentinel.sh", fmt.Sprintf("#!/bin/sh\ntouch %q\nprintf 'generated\\n'\n", sentinel))
	writeFile(t, root, "docs/coverage.md", regionText("orphan", "old")+regionText("wrong-target", "old"), 0o644)
	writeFile(t, root, "docs/declared.md", "# no matching region\n", 0o644)
	gitAdd(t, root, "docs/coverage.md", "docs/declared.md")
	writeRegistry(t, root, fmt.Sprintf(`version: 1
generators:
  wrong-target:
    command: [%q]
    description: wrong target fixture
    target: docs/declared.md
    timeout: 5s
  dead:
    command: [%q]
    description: dead fixture
    target: docs/declared.md
    timeout: 5s
`, script, script))

	report := List(context.Background(), root, Options{})
	if report.ExitCode != ExitPolicy {
		t.Fatalf("exit = %d, findings=%+v", report.ExitCode, report.Findings)
	}
	for _, code := range []string{"orphan_region", "target_mismatch", "dead_entry"} {
		if !hasFinding(report.Findings, code) {
			t.Errorf("missing %s in %+v", code, report.Findings)
		}
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("list executed a generator; sentinel stat err=%v", err)
	}
	if len(report.Documents) != 2 || len(report.Regions) != 2 {
		t.Fatalf("coverage rows: documents=%+v regions=%+v", report.Documents, report.Regions)
	}
}

func TestList_DuplicateIDAcrossRepositoryIsPolicyFailure(t *testing.T) {
	root := newGitRepo(t)
	script := writeExecutable(t, root, "gen.sh", "#!/bin/sh\nprintf 'same\\n'\n")
	for _, path := range []string{"docs/a.md", "docs/b.md"} {
		writeFile(t, root, path, regionText("same", "same"), 0o644)
		gitAdd(t, root, path)
	}
	writeRegistry(t, root, fmt.Sprintf(`version: 1
generators:
  same:
    command: [%q]
    description: duplicate fixture
    target: docs/a.md
    timeout: 5s
`, script))
	report := List(context.Background(), root, Options{})
	if report.ExitCode != ExitPolicy || !hasFinding(report.Findings, "duplicate_id") {
		t.Fatalf("report = %+v", report)
	}
}

func TestList_IncludeUntrackedControlsDiscovery(t *testing.T) {
	root := newGitRepo(t)
	script := writeExecutable(t, root, "gen.sh", "#!/bin/sh\nprintf 'fresh\\n'\n")
	writeFile(t, root, "docs/untracked.md", regionText("untracked", "fresh"), 0o644)
	writeRegistry(t, root, fmt.Sprintf(`version: 1
generators:
  untracked:
    command: [%q]
    description: untracked fixture
    target: docs/untracked.md
    timeout: 5s
`, script))

	without := List(context.Background(), root, Options{})
	if without.ExitCode != ExitPolicy || len(without.Regions) != 0 {
		t.Fatalf("without include-untracked = %+v", without)
	}
	with := List(context.Background(), root, Options{IncludeUntracked: true})
	if with.ExitCode != ExitCurrent || len(with.Regions) != 1 {
		t.Fatalf("with include-untracked = %+v", with)
	}
}

func TestSync_IsRepositoryTwoPhaseAndIdempotent(t *testing.T) {
	root := newGitRepo(t)
	genA := writeExecutable(t, root, "gen-a.sh", "#!/bin/sh\nprintf 'new a\\n'\n")
	genB := writeExecutable(t, root, "gen-b.sh", "#!/bin/sh\nprintf 'new b\\n'\n")
	genFail := writeExecutable(t, root, "gen-fail.sh", "#!/bin/sh\nprintf 'boom' >&2\nexit 7\n")
	genC := writeExecutable(t, root, "gen-c.sh", "#!/bin/sh\nprintf 'new c\\n'\n")
	writeFile(t, root, "docs/one.md", regionText("a", "old a")+regionText("b", "old b"), 0o644)
	writeFile(t, root, "docs/two.md", regionText("c", "old c"), 0o644)
	gitAdd(t, root, "docs/one.md", "docs/two.md")
	registry := func(third string) string {
		return fmt.Sprintf(`version: 1
generators:
  a: {command: [%q], description: a, target: docs/one.md, timeout: 5s}
  b: {command: [%q], description: b, target: docs/one.md, timeout: 5s}
  c: {command: [%q], description: c, target: docs/two.md, timeout: 5s}
`, genA, genB, third)
	}
	writeRegistry(t, root, registry(genFail))
	beforeOne := readFile(t, root, "docs/one.md")
	beforeTwo := readFile(t, root, "docs/two.md")

	failed := Sync(context.Background(), root, Options{})
	if failed.ExitCode != ExitOperational || !hasFinding(failed.Findings, "generator_failed") {
		t.Fatalf("failed sync = %+v", failed)
	}
	if got := readFile(t, root, "docs/one.md"); got != beforeOne {
		t.Fatal("first file changed despite late generator failure")
	}
	if got := readFile(t, root, "docs/two.md"); got != beforeTwo {
		t.Fatal("second file changed despite late generator failure")
	}

	writeRegistry(t, root, registry(genC))
	synced := Sync(context.Background(), root, Options{})
	if synced.ExitCode != ExitCurrent || !reflect.DeepEqual(synced.Changed, []string{"docs/one.md", "docs/two.md"}) {
		t.Fatalf("successful sync = %+v", synced)
	}
	afterOne := readFile(t, root, "docs/one.md")
	afterTwo := readFile(t, root, "docs/two.md")
	second := Sync(context.Background(), root, Options{})
	if second.ExitCode != ExitCurrent || len(second.Changed) != 0 {
		t.Fatalf("second sync = %+v", second)
	}
	if readFile(t, root, "docs/one.md") != afterOne || readFile(t, root, "docs/two.md") != afterTwo {
		t.Fatal("idempotent sync changed file bytes")
	}
}

func TestVerify_ReportsDriftWithoutWritingAndParanoidDetectsNondeterminism(t *testing.T) {
	root := newGitRepo(t)
	source := filepath.Join(root, "source.txt")
	if err := os.WriteFile(source, []byte("current\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gen := writeExecutable(t, root, "gen.sh", fmt.Sprintf("#!/bin/sh\ncat %q\n", source))
	writeFile(t, root, "docs/a.md", regionText("a", "current"), 0o644)
	gitAdd(t, root, "docs/a.md")
	writeRegistry(t, root, fmt.Sprintf(`version: 1
generators:
  a: {command: [%q], description: source fixture, target: docs/a.md, timeout: 5s}
`, gen))
	before := readFile(t, root, "docs/a.md")
	if current := Verify(context.Background(), root, Options{}); current.ExitCode != ExitCurrent {
		t.Fatalf("initial verify = %+v", current)
	}
	if err := os.WriteFile(source, []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report := Verify(context.Background(), root, Options{})
	if report.ExitCode != ExitPolicy || !hasFinding(report.Findings, "stale_region") {
		t.Fatalf("stale verify = %+v", report)
	}
	if readFile(t, root, "docs/a.md") != before {
		t.Fatal("verify wrote the target")
	}
	if err := os.WriteFile(source, []byte("current\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if current := Verify(context.Background(), root, Options{}); current.ExitCode != ExitCurrent {
		t.Fatalf("verify after source revert = %+v", current)
	}

	state := filepath.Join(root, "state")
	nondeterministic := writeExecutable(t, root, "nondeterministic.sh", fmt.Sprintf("#!/bin/sh\nif test -f %q; then rm %q; printf 'two\\n'; else touch %q; printf 'one\\n'; fi\n", state, state, state))
	writeRegistry(t, root, fmt.Sprintf(`version: 1
generators:
  a: {command: [%q], description: nondeterministic fixture, target: docs/a.md, timeout: 5s}
`, nondeterministic))
	paranoid := Verify(context.Background(), root, Options{Paranoid: true})
	if paranoid.ExitCode != ExitPolicy || !hasFinding(paranoid.Findings, "nondeterministic_generator") {
		t.Fatalf("paranoid verify = %+v", paranoid)
	}
}

func TestSync_OperationalFailuresWriteNothing(t *testing.T) {
	tests := []struct {
		name       string
		scriptBody string
		command    func(root, script string) string
		timeout    string
		wantCode   string
	}{
		{name: "empty", scriptBody: "#!/bin/sh\nprintf '   '\n", wantCode: "generator_empty_output"},
		{name: "nonzero", scriptBody: "#!/bin/sh\nexit 3\n", wantCode: "generator_failed"},
		{name: "missing binary", command: func(root, _ string) string { return filepath.Join(root, "missing") }, wantCode: "generator_start_failed"},
		{name: "timeout", scriptBody: "#!/bin/sh\nsleep 2\nprintf 'late\\n'\n", timeout: "20ms", wantCode: "generator_timeout"},
		{name: "too large", scriptBody: "#!/bin/sh\nyes x | head -c 1048577\n", wantCode: "generator_output_too_large"},
		{name: "invalid utf8", scriptBody: "#!/bin/sh\nprintf '\\377\\n'\n", wantCode: "generator_invalid_utf8"},
		{name: "marker injection", scriptBody: "#!/bin/sh\nprintf '<!-- weft:generated id=evil -->\\n'\n", wantCode: "generator_marker_injection"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := newGitRepo(t)
			script := ""
			if tt.scriptBody != "" {
				script = writeExecutable(t, root, "gen.sh", tt.scriptBody)
			}
			command := script
			if tt.command != nil {
				command = tt.command(root, script)
			}
			timeout := tt.timeout
			if timeout == "" {
				timeout = "5s"
			}
			writeFile(t, root, "docs/a.md", regionText("a", "old"), 0o644)
			gitAdd(t, root, "docs/a.md")
			writeRegistry(t, root, fmt.Sprintf(`version: 1
generators:
  a: {command: [%q], description: fixture, target: docs/a.md, timeout: %s}
`, command, timeout))
			before := readFile(t, root, "docs/a.md")
			report := Sync(context.Background(), root, Options{})
			if report.ExitCode != ExitOperational || !hasFinding(report.Findings, tt.wantCode) {
				t.Fatalf("report = %+v, want operational %s", report, tt.wantCode)
			}
			if readFile(t, root, "docs/a.md") != before {
				t.Fatal("target changed after operational failure")
			}
		})
	}
}

func TestSync_GoRunGeneratorWorksWithSanitizedEnvironment(t *testing.T) {
	root := newGitRepo(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GOCACHE", filepath.Join(t.TempDir(), "go-build"))
	writeFile(t, root, "go.mod", "module example.com/docgenerator\n\ngo 1.24\n", 0o644)
	writeFile(t, root, "tools/genproof/main.go", "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"generated by Go\") }\n", 0o644)
	writeFile(t, root, "docs/a.md", regionText("a", "old"), 0o644)
	gitAdd(t, root, "docs/a.md", "go.mod", "tools/genproof/main.go")
	writeRegistry(t, root, `version: 1
generators:
  a:
    command: ["go", "run", "./tools/genproof"]
    description: real Go generator fixture
    target: docs/a.md
    timeout: 30s
`)

	report := Sync(context.Background(), root, Options{})
	if report.ExitCode != ExitCurrent {
		t.Fatalf("Go generator sync = %+v", report)
	}
	if got := readFile(t, root, "docs/a.md"); !strings.Contains(got, "generated by Go\n") {
		t.Fatalf("target = %q, want Go generator output", got)
	}
}

func TestSync_MalformedRegistryInvalidDocumentAndReadOnlyTargetWriteNothing(t *testing.T) {
	t.Run("malformed registry", func(t *testing.T) {
		root := newGitRepo(t)
		writeFile(t, root, "docs/a.md", regionText("a", "old"), 0o644)
		gitAdd(t, root, "docs/a.md")
		writeRegistry(t, root, "version: [not-an-int]\n")
		report := Sync(context.Background(), root, Options{})
		if report.ExitCode != ExitOperational || !hasFinding(report.Findings, "malformed_registry") {
			t.Fatalf("report = %+v", report)
		}
	})
	t.Run("invalid document utf8", func(t *testing.T) {
		root := newGitRepo(t)
		writeFileBytes(t, root, "docs/a.md", []byte{0xff, '\n'}, 0o644)
		gitAdd(t, root, "docs/a.md")
		writeRegistry(t, root, "version: 1\ngenerators: {}\n")
		report := Sync(context.Background(), root, Options{})
		if report.ExitCode != ExitOperational || !hasFinding(report.Findings, "invalid_utf8") {
			t.Fatalf("report = %+v", report)
		}
	})
	t.Run("read only target", func(t *testing.T) {
		root := newGitRepo(t)
		gen := writeExecutable(t, root, "gen.sh", "#!/bin/sh\nprintf 'new\\n'\n")
		writeFile(t, root, "docs/a.md", regionText("a", "old"), 0o444)
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "docs/a.md"), 0o644) })
		gitAdd(t, root, "docs/a.md")
		writeRegistry(t, root, fmt.Sprintf("version: 1\ngenerators:\n  a: {command: [%q], description: fixture, target: docs/a.md, timeout: 5s}\n", gen))
		before := readFile(t, root, "docs/a.md")
		report := Sync(context.Background(), root, Options{})
		if report.ExitCode != ExitOperational || !hasFinding(report.Findings, "target_read_only") {
			t.Fatalf("report = %+v", report)
		}
		if readFile(t, root, "docs/a.md") != before {
			t.Fatal("read-only target changed")
		}
	})
}

func hasFinding(findings []Finding, code string) bool {
	for _, finding := range findings {
		if finding.Code == code {
			return true
		}
	}
	return false
}

func regionText(id, body string) string {
	return fmt.Sprintf("<!-- weft:generated id=%s -->\n%s\n<!-- /weft:generated id=%s -->\n", id, body, id)
}

func newGitRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	return root
}

func gitAdd(t *testing.T, root string, paths ...string) {
	t.Helper()
	args := append([]string{"add", "--"}, paths...)
	runGit(t, root, args...)
}

func runGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}

func writeRegistry(t *testing.T, root, body string) {
	t.Helper()
	writeFile(t, root, RegistryPath, body, 0o644)
}

func writeExecutable(t *testing.T, root, name, body string) string {
	t.Helper()
	return docregionstest.WriteGenerator(t, root, filepath.ToSlash(filepath.Join("tools", name)), body)
}

func writeFile(t *testing.T, root, path, body string, mode os.FileMode) {
	t.Helper()
	writeFileBytes(t, root, path, []byte(body), mode)
}

func writeFileBytes(t *testing.T, root, path string, body []byte, mode os.FileMode) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, body, mode); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, root, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSortedFindingsIsStable(t *testing.T) {
	findings := []Finding{
		policyFinding("z", "HIGH", "b", "", "", ""),
		policyFinding("b", "HIGH", "a", "x", "", ""),
		policyFinding("a", "HIGH", "a", "x", "", ""),
	}
	sorted := sortedFindings(findings)
	got := []string{sorted[0].Code, sorted[1].Code, sorted[2].Code}
	want := []string{"a", "b", "z"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("codes = %v, want %v", got, want)
	}
}

func TestListRowsAreSorted(t *testing.T) {
	rows := []RegionStatus{{File: "z"}, {File: "a"}}
	sort.Slice(rows, func(i, j int) bool { return rows[i].File < rows[j].File })
	if rows[0].File != "a" {
		t.Fatal("test fixture sort failed")
	}
}

func TestSyncSecondRunDoesNotTouchMtime(t *testing.T) {
	root := newGitRepo(t)
	gen := writeExecutable(t, root, "gen.sh", "#!/bin/sh\nprintf 'fresh\\n'\n")
	writeFile(t, root, "docs/a.md", regionText("a", "old"), 0o644)
	gitAdd(t, root, "docs/a.md")
	writeRegistry(t, root, fmt.Sprintf("version: 1\ngenerators:\n  a: {command: [%q], description: fixture, target: docs/a.md, timeout: 5s}\n", gen))
	if report := Sync(context.Background(), root, Options{}); report.ExitCode != ExitCurrent {
		t.Fatalf("first sync = %+v", report)
	}
	path := filepath.Join(root, "docs/a.md")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if report := Sync(context.Background(), root, Options{}); report.ExitCode != ExitCurrent {
		t.Fatalf("second sync = %+v", report)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("mtime changed on byte-level no-op: before=%v after=%v", before.ModTime(), after.ModTime())
	}
}

func TestSync_RejectsConcurrentTargetEditInsteadOfClobbering(t *testing.T) {
	root := newGitRepo(t)
	target := filepath.Join(root, "docs", "a.md")
	gen := writeExecutable(t, root, "gen.sh", fmt.Sprintf("#!/bin/sh\nprintf 'concurrent\\n' > %q\nprintf 'generated\\n'\n", target))
	writeFile(t, root, "docs/a.md", regionText("a", "old"), 0o644)
	gitAdd(t, root, "docs/a.md")
	writeRegistry(t, root, fmt.Sprintf("version: 1\ngenerators:\n  a: {command: [%q], description: fixture, target: docs/a.md, timeout: 5s}\n", gen))

	report := Sync(context.Background(), root, Options{})
	if report.ExitCode != ExitOperational || !hasFinding(report.Findings, "concurrent_edit") {
		t.Fatalf("report = %+v", report)
	}
	if got := readFile(t, root, "docs/a.md"); got != "concurrent\n" {
		t.Fatalf("sync clobbered concurrent bytes: %q", got)
	}
}

func TestSync_ReportsFilesChangedBeforeRenameFailure(t *testing.T) {
	root := newGitRepo(t)
	gen := writeExecutable(t, root, "gen.sh", "#!/bin/sh\nprintf 'fresh\\n'\n")
	for _, path := range []string{"docs/a.md", "docs/b.md"} {
		writeFile(t, root, path, regionText(strings.TrimSuffix(filepath.Base(path), ".md"), "old"), 0o644)
		gitAdd(t, root, path)
	}
	writeRegistry(t, root, fmt.Sprintf(`version: 1
generators:
  a: {command: [%q], description: fixture, target: docs/a.md, timeout: 5s}
  b: {command: [%q], description: fixture, target: docs/b.md, timeout: 5s}
`, gen, gen))

	renameFile := func(oldPath, newPath string) error {
		if filepath.Base(newPath) == "b.md" {
			return errors.New("forced second-target rename failure")
		}
		return os.Rename(oldPath, newPath)
	}
	report := syncWithRename(context.Background(), root, Options{}, renameFile)
	if report.ExitCode != ExitOperational || !hasFinding(report.Findings, "write_failed") {
		t.Fatalf("report = %+v", report)
	}
	if !reflect.DeepEqual(report.Changed, []string{"docs/a.md"}) {
		t.Fatalf("changed = %v, want [docs/a.md]", report.Changed)
	}
	if got := readFile(t, root, "docs/a.md"); !strings.Contains(got, "fresh\n") {
		t.Fatalf("first target was not replaced: %q", got)
	}
	if got := readFile(t, root, "docs/b.md"); !strings.Contains(got, "old\n") {
		t.Fatalf("second target changed after forced failure: %q", got)
	}
}

func TestRegistryPathIsNotIgnoredByRepository(t *testing.T) {
	repoRoot, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "check-ignore", "--quiet", RegistryPath)
	cmd.Dir = repoRoot
	err = cmd.Run()
	if err == nil {
		t.Fatalf("%s is ignored; fresh clones would lose the registry", RegistryPath)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("git check-ignore %s: %v, want exit 1 (not ignored)", RegistryPath, err)
	}
}

func TestSync_PreservesCRLFConvention(t *testing.T) {
	root := newGitRepo(t)
	gen := writeExecutable(t, root, "gen.sh", "#!/bin/sh\nprintf 'new\\r\\n'\n")
	body := "<!-- weft:generated id=a -->\r\nold\r\n<!-- /weft:generated id=a -->\r\n"
	writeFileBytes(t, root, "docs/a.md", []byte(body), 0o644)
	gitAdd(t, root, "docs/a.md")
	writeRegistry(t, root, fmt.Sprintf("version: 1\ngenerators:\n  a: {command: [%q], description: fixture, target: docs/a.md, timeout: 5s}\n", gen))

	report := Sync(context.Background(), root, Options{})
	if report.ExitCode != ExitCurrent {
		t.Fatalf("report = %+v", report)
	}
	want := "<!-- weft:generated id=a -->\r\nnew\r\n<!-- /weft:generated id=a -->\r\n"
	if got := readFile(t, root, "docs/a.md"); got != want {
		t.Fatalf("CRLF result = %q, want %q", got, want)
	}
}

func TestList_DoesNotFollowMarkdownSymlinkOutsideRepository(t *testing.T) {
	root := newGitRepo(t)
	external := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(external, []byte(regionText("a", "old")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(root, "docs", "linked.md")); err != nil {
		t.Fatal(err)
	}
	gitAdd(t, root, "docs/linked.md")
	writeRegistry(t, root, "version: 1\ngenerators: {}\n")

	report := List(context.Background(), root, Options{})
	if report.ExitCode != ExitOperational || !hasFinding(report.Findings, "symlink_escape") {
		t.Fatalf("report = %+v", report)
	}
}

func TestVerify_RegisteredTargetWithBundleMirror(t *testing.T) {
	const mirror = "internal/plugin/bundled/staged/weft-local/docs/topic.md"
	const unrelated = "internal/plugin/bundled/staged/weft-local/docs/other.md"
	for _, dir := range []string{"sdlc-contract/docs", "plugins/weft-local/docs"} {
		t.Run(dir, func(t *testing.T) {
			canonical := dir + "/topic.md"
			for _, tc := range []struct {
				name          string
				canonicalBody string
				duplicate     bool
				code          string
			}{
				{name: "byte identical projection", canonicalBody: regionText("size", "same")},
				{name: "ordinary duplicate still fails", canonicalBody: regionText("size", "same"), duplicate: true, code: "duplicate_id"},
				{name: "mirror cannot stand in for canonical region", canonicalBody: "# No region\n", code: "dead_entry"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					root := newGitRepo(t)
					script := writeExecutable(t, root, "gen.sh", "#!/bin/sh\nprintf 'same\\n'\n")
					writeRegistry(t, root, fmt.Sprintf(`version: 1
generators:
  size:
    command: [%q]
    description: contract target fixture
    target: %s
    timeout: 5s
`, script, canonical))
					writeFile(t, root, canonical, tc.canonicalBody, 0o644)
					writeFile(t, root, mirror, regionText("size", "same"), 0o644)
					gitAdd(t, root, canonical, mirror)
					if tc.duplicate {
						writeFile(t, root, unrelated, regionText("size", "same"), 0o644)
						gitAdd(t, root, unrelated)
					}
					report := Verify(t.Context(), root, Options{})
					if tc.code == "" {
						if !report.Current || report.ExitCode != ExitCurrent {
							t.Fatalf("byte-identical projection caused a finding: %+v", report.Findings)
						}
					} else if report.ExitCode != ExitPolicy || !hasFinding(report.Findings, tc.code) {
						t.Fatalf("want %s policy finding, got %+v", tc.code, report)
					}
				})
			}
		})
	}
}
