package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/docregions/docregionstest"
)

// fixture builds a throwaway git repository whose only Markdown file holds one
// generated region, with the given generator script and registry body.
func fixture(t *testing.T, generator, registry, regionBody string) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"docs", "tools", ".weft"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	doc := "# Doc\n\n<!-- weft:generated id=one -->\n" + regionBody + "\n<!-- /weft:generated id=one -->\n"
	if err := os.WriteFile(filepath.Join(root, "docs/a.md"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	docregionstest.WriteGenerator(t, root, "tools/gen.sh", generator)
	if err := os.WriteFile(filepath.Join(root, ".weft/doc-generators.yaml"), []byte(registry), 0o644); err != nil {
		t.Fatal(err)
	}
	git := exec.Command("git", "init", "-q")
	git.Dir = root
	if output, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, output)
	}
	git = exec.Command("git", "add", "--", "docs/a.md")
	git.Dir = root
	if output, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, output)
	}
	return root
}

const pinnedRegistry = `version: 1
generators:
  one: {command: [tools/gen.sh], description: fixture, target: docs/a.md, timeout: 5s}
`

// deterministic emits the region body both runs.
const deterministic = "#!/bin/sh\nprintf '%s\\n' 'BODY'\n"

// nondeterministic alternates bodies through a state file, so a single pass is
// always current while two consecutive runs differ.
const nondeterministic = `#!/bin/sh
state="$(dirname "$0")/.gen-state"
if [ -f "$state" ]; then rm -f "$state"; printf '%s\n' 'SECOND'; else : > "$state"; printf '%s\n' 'BODY'; fi
`

func runIn(t *testing.T, root string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, root, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func report(t *testing.T, stdout string) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
		t.Fatalf("stdout is not a report: %v\n%s", err, stdout)
	}
	return decoded
}

func hasCode(t *testing.T, stdout, code string) bool {
	t.Helper()
	findings, _ := report(t, stdout)["findings"].([]any)
	for _, raw := range findings {
		finding, _ := raw.(map[string]any)
		if finding["code"] == code {
			return true
		}
	}
	return false
}

// --paranoid must reach docregions.Options{Paranoid: true}. This is the test that
// fails if the flag is accepted but dropped on the way to the library: the
// generator below is current on any single run, so only an honoured --paranoid
// can detect it.
func TestRun_ParanoidIsHonouredOnNondeterministicGenerator(t *testing.T) {
	root := fixture(t, nondeterministic, pinnedRegistry, "BODY")
	if code, stdout, stderr := runIn(t, root, "verify"); code != 0 {
		t.Fatalf("single-pass verify = %d, want 0 (current on one run): %s%s", code, stdout, stderr)
	}
	code, stdout, stderr := runIn(t, root, "verify", "--paranoid")
	if code != 1 {
		t.Fatalf("verify --paranoid = %d, want 1: %s%s", code, stdout, stderr)
	}
	if !hasCode(t, stdout, "nondeterministic_generator") {
		t.Fatalf("verify --paranoid did not report nondeterministic_generator: %s", stdout)
	}
}

func TestRun_ParanoidAcceptsDeterministicGenerator(t *testing.T) {
	root := fixture(t, deterministic, pinnedRegistry, "BODY")
	code, stdout, stderr := runIn(t, root, "verify", "--paranoid")
	if code != 0 {
		t.Fatalf("verify --paranoid on a deterministic generator = %d, want 0: %s%s", code, stdout, stderr)
	}
	if len(report(t, stdout)["findings"].([]any)) != 0 {
		t.Fatalf("deterministic fixture produced findings: %s", stdout)
	}
}

func TestRun_BuildGoGeneratorsReachesParanoidVerification(t *testing.T) {
	root := fixture(t, deterministic, strings.Replace(pinnedRegistry, "[tools/gen.sh]", "[go, run, ./tools/gen]", 1), "BODY")
	if err := os.MkdirAll(filepath.Join(root, "tools/gen"), 0700); err != nil {
		t.Fatal(err)
	}
	source := `package main
import ("fmt"; "os")
func main() {
 p, err := os.Executable(); if err != nil { panic(err) }
 f, err := os.OpenFile("executions", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); if err != nil { panic(err) }
 if _, err = fmt.Fprintln(f,p); err != nil { panic(err) }; if err = f.Close(); err != nil { panic(err) }
 fmt.Println("BODY")
}
`
	for path, body := range map[string]string{"go.mod": "module fixture\n\ngo 1.24.0\n", "tools/gen/main.go": source} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	code, stdout, stderr := runIn(t, root, "verify", "--paranoid", "--build-go-generators")
	if code != 0 {
		t.Fatalf("prepared verify: %d %s%s", code, stdout, stderr)
	}
	data, err := os.ReadFile(filepath.Join(root, "executions"))
	if err != nil {
		t.Fatal(err)
	}
	paths := strings.Fields(string(data))
	if len(paths) != 2 || paths[0] != paths[1] {
		t.Fatalf("flag dropped, executable not reused or paranoid pass skipped: %v", paths)
	}
	if _, err := os.Stat(filepath.Dir(paths[0])); !os.IsNotExist(err) { // #nosec G703 -- the fixture reports its own temporary executable; this read-only stat checks cleanup.
		t.Fatalf("executable not cleaned: %v", err)
	}
}

// An empty registry must fail closed on the paranoid path: a double-run over
// zero generators certifies nothing. Single-pass deliberately stays permissive
// because it backs the compiled docs_current transition gate, which runs in
// projects where declaring no generators is legitimate.
func TestRun_EmptyRegistryIsRefusedOnlyUnderParanoid(t *testing.T) {
	root := fixture(t, deterministic, "version: 1\ngenerators: {}\n", "BODY")
	empty := "# Doc\n\nno generated regions\n"
	if err := os.WriteFile(filepath.Join(root, "docs/a.md"), []byte(empty), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runIn(t, root, "verify"); code != 0 {
		t.Fatalf("single-pass verify on an empty registry = %d, want 0: %s%s", code, stdout, stderr)
	}
	code, stdout, stderr := runIn(t, root, "verify", "--paranoid")
	if code != 1 {
		t.Fatalf("verify --paranoid on an empty registry = %d, want 1: %s%s", code, stdout, stderr)
	}
	if !hasCode(t, stdout, "empty_generator_registry") {
		t.Fatalf("empty paranoid registry did not report empty_generator_registry: %s", stdout)
	}
}

func TestParseArgs_AcceptsOnlyKnownVerbsAndFlags(t *testing.T) {
	accepted := []struct {
		args         []string
		wantVerb     string
		wantParanoid bool
		wantBuildGo  bool
	}{
		{[]string{"sync"}, "sync", false, false},
		{[]string{"verify"}, "verify", false, false},
		{[]string{"verify", "--paranoid"}, "verify", true, false},
		{[]string{"sync", "--build-go-generators"}, "sync", false, true},
		{[]string{"verify", "--paranoid", "--build-go-generators"}, "verify", true, true},
	}
	for _, tc := range accepted {
		verb, opts, err := parseArgs(tc.args)
		if err != nil {
			t.Fatalf("parseArgs(%q) = %v", tc.args, err)
		}
		if verb != tc.wantVerb || opts.Paranoid != tc.wantParanoid || opts.BuildGoGenerators != tc.wantBuildGo {
			t.Fatalf("parseArgs(%q) = %q/%v, want %q/%v", tc.args, verb, opts.Paranoid, tc.wantVerb, tc.wantParanoid)
		}
	}
	rejected := [][]string{{}, {"list"}, {"verify", "--bogus"}, {"sync", "--paranoid"}, {"verify", "--paranoid", "--paranoid"}, {"sync", "--build-go-generators", "--build-go-generators"}}
	for _, args := range rejected {
		if _, _, err := parseArgs(args); err == nil {
			t.Fatalf("parseArgs(%q) accepted an unsupported invocation", args)
		}
	}
}

func TestRun_RejectsUnsupportedInvocationWithUsageAndExitTwo(t *testing.T) {
	for _, args := range [][]string{{"list"}, {"verify", "--bogus"}, {"sync", "--paranoid"}} {
		code, stdout, stderr := runIn(t, t.TempDir(), args...)
		if code != 2 {
			t.Fatalf("run(%q) = %d, want 2", args, code)
		}
		if stdout != "" {
			t.Fatalf("run(%q) wrote a report on a usage error: %s", args, stdout)
		}
		if !strings.Contains(stderr, "usage: docregions") {
			t.Fatalf("run(%q) stderr = %q, want the usage line", args, stderr)
		}
	}
}

func TestListTargetsIsReadOnlyAndDoesNotRunGenerators(t *testing.T) {
	registry := strings.Replace(pinnedRegistry, "[tools/gen.sh]", "[does-not-exist]", 1) + "  two: {command: [does-not-exist], target: docs/z.md, timeout: 5s}\n  three: {command: [does-not-exist], target: docs/a.md, timeout: 5s}\n"
	root := fixture(t, deterministic, registry, "stale on purpose")
	before, err := os.ReadFile(filepath.Join(root, "docs/a.md"))
	if err != nil {
		t.Fatal(err)
	}
	rc, out, diagnostic := runIn(t, root, "list-targets")
	if rc != 0 {
		t.Fatalf("list-targets rc=%d stdout=%s stderr=%s", rc, out, diagnostic)
	}
	var targets []string
	if err := json.Unmarshal([]byte(out), &targets); err != nil {
		t.Fatal(err)
	}
	if strings.Join(targets, ",") != "docs/a.md,docs/z.md" {
		t.Fatalf("targets=%v", targets)
	}
	after, err := os.ReadFile(filepath.Join(root, "docs/a.md"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("listing rewrote a document")
	}
}

func TestListTargetsRefusesInvalidOrEmptyRegistry(t *testing.T) {
	for _, registry := range []string{"version: 1\ngenerators: {}\n", "version: 1\nunknown: true\n", "version: 1\ngenerators: {}\n---\nversion: 1\n"} {
		root := fixture(t, deterministic, registry, "BODY")
		rc, out, diagnostic := runIn(t, root, "list-targets")
		if rc != 2 || out != "" || diagnostic == "" {
			t.Fatalf("rc=%d stdout=%q stderr=%q", rc, out, diagnostic)
		}
	}
	for _, flag := range []string{"--paranoid", "--build-go-generators"} {
		root := fixture(t, deterministic, pinnedRegistry, "BODY")
		if rc, _, _ := runIn(t, root, "list-targets", flag); rc != 2 {
			t.Fatalf("list-targets accepted %s", flag)
		}
	}
}
