package gateevidence_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/transition"
	"wefthq.dev/weft/internal/testutil/workspacefixture"
	"wefthq.dev/weft/plugins/weft-local/internal/docregions"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

func TestWeftWorkflowDocsCurrentBlocksStaleSelfDocumentation(t *testing.T) {
	sourceRoot := findRepositoryRoot(t)
	root := t.TempDir()
	copySelfHostingDocsInputs(t, sourceRoot, root)
	initializeCommittedRepository(t, root)

	target := filepath.Join(root, "internal", "mcp", "docs", "gate-authoring.md")
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.Replace(string(data),
		"| `verification` | deterministic | Run repository build/test verification. |",
		"| `verification` | deterministic | stale |", 1)
	if stale == string(data) {
		t.Fatal("self-hosting fixture could not stale the generated gate row")
	}
	if err := os.WriteFile(target, []byte(stale), 0o644); err != nil { // #nosec G703 -- target is a fixed path below t.TempDir.
		t.Fatal(err)
	}

	definition, err := coreprocess.Load(context.Background(), root, "")
	if err != nil {
		t.Fatalf("load Weft project workflow: %v", err)
	}
	bound := transition.BoundGates(definition, "in_progress", "verified")
	if !containsGate(bound, gatecatalog.DocsCurrent) {
		t.Fatalf("Weft workflow does not bind %q on in_progress -> verified: %v", gatecatalog.DocsCurrent, bound)
	}

	registry := gateRegistry(t, root)
	gates := make(map[string]transition.GateFunc, len(bound))
	for _, name := range bound {
		if name == gatecatalog.DocsCurrent {
			gates[name] = registry[name].Check
			continue
		}
		gates[name] = func(context.Context, gate.StageOutput) (gate.GateResult, error) {
			return gate.GateResult{Passed: true}, nil
		}
	}
	result, err := transition.Run(context.Background(), definition, "in_progress", "verified", gate.StageOutput{}, gates)
	if err != nil {
		t.Fatalf("run Weft transition: %v", err)
	}
	if result.Accepted {
		t.Fatal("in_progress -> verified passed with stale generated documentation")
	}
	var found bool
	for _, violation := range result.Violations {
		if violation.Type == "stale_region" && violation.Severity == "HIGH" {
			found = true
		}
	}
	if !found {
		t.Fatalf("transition violations = %+v, want stale_region/HIGH", result.Violations)
	}
}

// copySelfHostingDocsInputs follows the registry and Go dependency graph so new
// targets and local-module imports automatically become part of the fixture.
func copySelfHostingDocsInputs(t *testing.T, sourceRoot, root string) {
	t.Helper()
	if err := workspacefixture.Copy(sourceRoot, root); err != nil {
		t.Fatal(err)
	}
	files := map[string]bool{
		docregions.RegistryPath: true, ".weft/process.yaml": true,
	}
	inputs, err := docregions.RegistryInputs(sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	packages := make(map[string]bool)
	for _, input := range inputs {
		files[input.Target] = true
		// Fail loudly if the registry gains a command shape this Go fixture
		// cannot reproduce, rather than silently omitting its source files.
		if len(input.Command) < 3 || input.Command[0] != "go" || input.Command[1] != "run" || !strings.HasPrefix(input.Command[2], "./") {
			t.Fatalf("unsupported fixture generator command: %v", input.Command)
		}
		packages[input.Command[2]] = true
	}
	if len(packages) == 0 {
		t.Fatal("self-hosting fixture has no generator packages")
	}
	args := []string{"list", "-deps", "-json"}
	var paths []string
	for path := range packages {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	cmd := exec.Command("go", append(args, paths...)...)
	cmd.Dir = sourceRoot
	cmd.Env = append(cmd.Environ(), "GOWORK="+filepath.Join(sourceRoot, "go.work"))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list generator dependencies: %v\n%s", err, stderr.String())
	}
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg struct {
			Dir        string
			EmbedFiles []string
			Module     *struct{ Dir string }
		}
		if err := decoder.Decode(&pkg); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("decode go list: %v", err)
		}
		// The workspace copy already contains the nested modules.
		if pkg.Module == nil || pkg.Module.Dir != sourceRoot {
			continue
		}
		dir := pkg.Dir
		rel, err := filepath.Rel(sourceRoot, dir)
		if err != nil {
			t.Fatal(err)
		}
		if !filepath.IsLocal(rel) {
			continue
		}
		// Embedded assets are compiler inputs too (for example, workflow YAML).
		for _, asset := range pkg.EmbedFiles {
			files[filepath.Join(rel, asset)] = true
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go") {
				files[filepath.Join(rel, entry.Name())] = true
			}
		}
	}
	paths = nil
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		copyRepositoryFile(t, sourceRoot, root, path)
	}
}

func findRepositoryRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not find repository root")
		}
		dir = parent
	}
}

func copyRepositoryFile(t *testing.T, sourceRoot, targetRoot, path string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(sourceRoot, filepath.FromSlash(path)))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	target := filepath.Join(targetRoot, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, data, 0o644); err != nil { // #nosec G703 -- path is a validated registry target or repository-local dependency below t.TempDir.
		t.Fatalf("write %s: %v", path, err)
	}
}

func initializeCommittedRepository(t *testing.T, root string) {
	t.Helper()
	for _, args := range [][]string{{"init"}, {"add", "."}, {"commit", "-m", "self-hosting fixture"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
}

func containsGate(gates []string, want string) bool {
	for _, name := range gates {
		if name == want {
			return true
		}
	}
	return false
}
