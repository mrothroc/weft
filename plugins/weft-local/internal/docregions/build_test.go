package docregions

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/docregions/docregionstest"
)

func TestLocalGoPackageEligibility(t *testing.T) {
	for _, tc := range []struct {
		command []string
		want    string
	}{
		{[]string{"go", "run", "./tools/gen", "body"}, "./tools/gen"},
		{[]string{"go", "run", "./tools/./gen", "-runtime-flag"}, "./tools/gen"},
		{[]string{"go", "run", "-tags=example", "./tools/gen"}, ""},
		{[]string{"go", "run", "./gen.go"}, ""},
		{[]string{"go", "run", "./../gen"}, ""},
		{[]string{"go", "run", "./tools/..."}, ""},
		{[]string{"go", "run", "example.invalid/gen@latest"}, ""},
		{[]string{"/usr/bin/go", "run", "./gen"}, ""},
		{[]string{"sh", "gen.sh"}, ""},
	} {
		if got := localGoPackage(tc.command); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.command, got, tc.want)
		}
	}
}

const goGeneratorSource = `package main
import ("fmt"; "os")
const body = "BODY"
func main() {
 f, err := os.OpenFile("calls", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
 if err != nil { panic(err) }; if _, err = fmt.Fprintln(f, os.Args[1]); err != nil { panic(err) }; if err = f.Close(); err != nil { panic(err) }
 fmt.Println(body)
}
`

func goBuildFixture(t *testing.T) string {
	t.Helper()
	root := newGitRepo(t)
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	shim := "#!/bin/sh\nif [ \"$1\" = build ]; then printf '%s\\n' \"$3\" >> " + quote(filepath.Join(root, "builds")) + "; fi\nexec " + quote(realGo) + " \"$@\"\n"
	docregionstest.WriteGenerator(t, root, "bin/go", shim)
	t.Setenv("PATH", filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	writeFile(t, root, "go.mod", "module fixture\n\ngo 1.24.0\n", 0600)
	writeFile(t, root, "tools/gen/main.go", goGeneratorSource, 0600)
	for _, id := range []string{"a", "b"} {
		writeFile(t, root, "docs/"+id+".md", regionText(id, "BODY"), 0600)
		gitAdd(t, root, "docs/"+id+".md")
	}
	writeRegistry(t, root, `version: 1
generators:
  a: {command: [go, run, ./tools/gen, same-command], target: docs/a.md, timeout: 30s}
  b: {command: [go, run, ./tools/gen, same-command], target: docs/b.md, timeout: 30s}
`)
	return root
}

func assertBuildsAndCalls(t *testing.T, root string, builds, calls int) {
	t.Helper()
	paths := strings.Fields(readFile(t, root, "builds"))
	if len(paths) != builds {
		t.Fatalf("build count = %d, want %d: %v", len(paths), builds, paths)
	}
	for _, path := range paths {
		if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
			t.Fatalf("build directory not cleaned: %s: %v", path, err)
		}
	}
	if got := strings.Count(readFile(t, root, "calls"), "\n"); got != calls {
		t.Fatalf("executions = %d, want %d", got, calls)
	}
}

func TestBuildOnceStillExecutesEachEntryTwiceAndRebuildsForSync(t *testing.T) {
	root := goBuildFixture(t)
	opts := Options{Paranoid: true, BuildGoGenerators: true}
	report := Verify(context.Background(), root, opts)
	if report.ExitCode != ExitCurrent {
		t.Fatalf("verify: %+v", report)
	}
	assertBuildsAndCalls(t, root, 1, 4)
	// Sync is a new observation: it must build from changed source, not reuse
	// either the executable or output of the preceding paranoid verification.
	writeFile(t, root, "tools/gen/main.go", strings.Replace(goGeneratorSource, `const body = "BODY"`, `const body = "NEW"`, 1), 0600)
	report = Sync(context.Background(), root, Options{BuildGoGenerators: true})
	if report.ExitCode != ExitCurrent || len(report.Changed) != 2 {
		t.Fatalf("sync: %+v", report)
	}
	assertBuildsAndCalls(t, root, 2, 6)
	for _, id := range []string{"a", "b"} {
		if got := readFile(t, root, "docs/"+id+".md"); got != regionText(id, "NEW") {
			t.Fatalf("stale output reused for %s: %s", id, got)
		}
	}
}

func TestPreparedGeneratorStillDetectsNondeterminismAndValidatesEachTarget(t *testing.T) {
	root := goBuildFixture(t)
	// Shared command, different newline requirements: validate both targets.
	writeFile(t, root, "docs/b.md", strings.ReplaceAll(regionText("b", "BODY"), "\n", "\r\n"), 0600)
	report := Verify(context.Background(), root, Options{Paranoid: true, BuildGoGenerators: true})
	if report.ExitCode != ExitOperational || !hasFinding(report.Findings, "generator_newline_mismatch") {
		t.Fatalf("newline mutation: %+v", report)
	}
	assertBuildsAndCalls(t, root, 1, 3)
	writeFile(t, root, "docs/b.md", regionText("b", "BODY"), 0600)
	// Deterministic alternation ensures a single execution is current, while
	// independent consecutive executions must disagree for BOTH entries.
	source := strings.Replace(goGeneratorSource, "fmt.Println(body)", `if _, err := os.Stat("toggle"); os.IsNotExist(err) { if err := os.WriteFile("toggle",nil,0600); err != nil { panic(err) }; fmt.Println(body) } else { if err := os.Remove("toggle"); err != nil { panic(err) }; fmt.Println("DIFFERENT") }`, 1)
	writeFile(t, root, "tools/gen/main.go", source, 0600)
	report = Verify(context.Background(), root, Options{Paranoid: true, BuildGoGenerators: true})
	if report.ExitCode != ExitPolicy || len(report.Findings) != 2 {
		t.Fatalf("nondeterminism: %+v", report)
	}
	for _, finding := range report.Findings {
		if finding.Code != "nondeterministic_generator" {
			t.Fatalf("unexpected finding: %+v", finding)
		}
	}
	assertBuildsAndCalls(t, root, 2, 7)
	for _, id := range []string{"a", "b"} {
		if got := readFile(t, root, "docs/"+id+".md"); got != regionText(id, "BODY") {
			t.Fatal("verify wrote to a document")
		}
	}
}

func TestBuildFailureDoesNotSuppressIndependentVerification(t *testing.T) {
	root := goBuildFixture(t)
	writeFile(t, root, "tools/gen/main.go", "not Go source", 0600)
	shell := writeExecutable(t, root, "good.sh", "#!/bin/sh\nprintf 'fresh\\n'\n")
	writeFile(t, root, "docs/good.md", regionText("good", "old"), 0600)
	gitAdd(t, root, "docs/good.md")
	registry := readFile(t, root, RegistryPath) + fmt.Sprintf("  good: {command: [%q], target: docs/good.md, timeout: 5s}\n", shell)
	writeRegistry(t, root, registry)
	report := Verify(context.Background(), root, Options{Paranoid: true, BuildGoGenerators: true})
	if report.ExitCode != ExitOperational || len(report.Findings) != 3 {
		t.Fatalf("build refusal: %+v", report)
	}
	if !hasFinding(report.Findings, "generator_build_failed") || !hasFinding(report.Findings, "stale_region") {
		t.Fatalf("independent findings lost: %+v", report)
	}
	paths := strings.Fields(readFile(t, root, "builds"))
	if len(paths) != 1 {
		t.Fatalf("failed package built %d times, want 1", len(paths))
	}
	if _, err := os.Stat(filepath.Dir(paths[0])); !os.IsNotExist(err) {
		t.Fatalf("failed build not cleaned: %v", err)
	}
}

// verify-generated regenerates its private snapshot through this Sync path.
func TestSyncPreparedGeneratorTimeoutCoversOnlyRun(t *testing.T) {
	for _, tc := range []struct {
		name, buildDelay, runArg string
		wantExit                 int
	}{
		{name: "slow_build", buildDelay: "sleep 1", runArg: "fast", wantExit: ExitCurrent},
		{name: "slow_run", buildDelay: ":", runArg: "slow", wantExit: ExitOperational},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := goBuildFixture(t)
			writeFile(t, root, "docs/c.md", regionText("c", "BODY"), 0600)
			gitAdd(t, root, "docs/c.md")
			writeRegistry(t, root, fmt.Sprintf(`version: 1
generators:
  a: {command: [go, run, ./tools/gen, %s], target: docs/a.md, timeout: 500ms}
  b: {command: [go, run, ./tools/./gen, fast], target: docs/b.md, timeout: 500ms}
  c: {command: [go, run, ./tools/other, fast], target: docs/c.md, timeout: 500ms}
`, tc.runArg))
			docregionstest.WriteGenerator(t, root, "bin/go", `#!/bin/sh
set -eu
[ "$1" = build ] && [ "$2" = -o ] || exit 1
printf 'build %s\n' "$4" >> trace
`+tc.buildDelay+`
cat > "$3" <<'GENERATOR'
#!/bin/sh
printf 'run %s\n' "$1" >> trace
if [ "$1" = slow ]; then exec sleep 5; fi
printf 'BODY\n'
GENERATOR
chmod +x "$3"
`)
			report := Sync(context.Background(), root, Options{BuildGoGenerators: true})
			if report.ExitCode != tc.wantExit {
				t.Fatalf("sync exit = %d, want %d: %+v", report.ExitCode, tc.wantExit, report.Findings)
			}
			trace := readFile(t, root, "trace")
			if tc.wantExit == ExitOperational {
				if len(report.Findings) != 1 || report.Findings[0].Code != "generator_timeout" || report.Findings[0].ID != "a" {
					t.Fatalf("want a run timeout for a: %+v", report.Findings)
				}
				t.Log(report.Findings[0].Description)
				if !strings.HasSuffix(trace, "run slow\n") {
					t.Fatalf("generator never reached its run: %q", trace)
				}
				return
			}
			wantTrace := "build ./tools/gen\nbuild ./tools/other\nrun fast\nrun fast\nrun fast\n"
			if trace != wantTrace {
				t.Fatalf("build/run order = %q, want %q", trace, wantTrace)
			}
		})
	}
}

func TestGeneratorBuildHonorsOperationContext(t *testing.T) {
	for _, mode := range []string{"deadline", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			root := goBuildFixture(t)
			// Block in a real child process until the timeout/cancellation reaps it.
			docregionstest.WriteGenerator(t, root, "bin/go", "#!/bin/sh\ntouch build-started\nexec tail -f /dev/null\n")
			budget := time.Second
			if mode == "cancel" {
				budget = 5 * time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), budget)
			defer cancel()
			done := make(chan Report, 1)
			go func() { done <- Verify(ctx, root, Options{Paranoid: true, BuildGoGenerators: true}) }()
			if mode == "cancel" {
				for {
					if _, err := os.Stat(filepath.Join(root, "build-started")); err == nil {
						break
					}
					select {
					case report := <-done:
						t.Fatalf("build never started: %+v", report)
					case <-time.After(5 * time.Millisecond):
					}
				}
				cancel()
			}
			report := <-done
			wantErr := context.DeadlineExceeded
			if mode == "cancel" {
				wantErr = context.Canceled
			}
			if _, err := os.Stat(filepath.Join(root, "build-started")); err != nil {
				t.Fatalf("build never started: %v, report: %+v", err, report)
			}
			if report.ExitCode != ExitOperational || hasFinding(report.Findings, "generator_timeout") {
				t.Fatalf("want an operational build failure: %+v", report)
			}
			for _, finding := range report.Findings {
				if finding.ID == "a" && finding.Code == "generator_build_failed" && strings.Contains(finding.Description, wantErr.Error()) {
					return
				}
			}
			t.Fatalf("want a build failure mentioning %v: %+v", wantErr, report)
		})
	}
}
