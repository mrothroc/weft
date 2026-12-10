package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp/docs"
)

func TestDispatchRegionsMatchGenerator(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "run", ".")
	body, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run dispatch doc generator: %v\n%s", err, body)
	}
	body = bytes.TrimSpace(body)
	for _, needle := range []string{"weft tasks dispatch", `"name": "daemon"`, `"action": "enqueue"`, "--placement", "--prompt", "--executor", "--model", "--workflow", "--root", "task_id", "provider_options"} {
		if !bytes.Contains(body, []byte(needle)) {
			t.Errorf("dispatch generator omitted %q", needle)
		}
	}
	for _, target := range []struct{ id, path string }{
		{"dispatch-interface-reference", "plugins/weft-local/docs/multi-executor.md"},
		{"dispatch-task-lifecycle", "sdlc-contract/docs/task-lifecycle.md"},
		{"dispatch-supervision", "sdlc-contract/docs/agent-supervision.md"},
		{"dispatch-burndown-skill", "plugins/weft-sdlc/skills/agent-dispatch-burndown.md"},
	} {
		source, err := os.ReadFile(filepath.Join("..", "..", target.path))
		if err != nil {
			t.Fatal(err)
		}
		marker := " id=" + target.id + " -->"
		_, rest, exists := strings.Cut(string(source), "<!-- weft:generated"+marker)
		region, _, closed := strings.Cut(rest, "<!-- /weft:generated"+marker)
		if !exists || !closed || strings.TrimSpace(region) != string(body) {
			t.Errorf("%s: missing or stale dispatch region %s", target.path, target.id)
		}
		for _, surface := range []docs.Surface{docs.CLI, docs.MCP} {
			rendered, err := docs.Render(target.id, string(source), surface)
			if err != nil || !strings.Contains(rendered, string(body)) {
				t.Errorf("%s: dispatch region did not survive %s rendering: %v", target.path, surface, err)
			}
		}
	}
}

// Exercise the verifier that also backs the public doc-regions command. The
// overlay changes one declaration per build and leaves the served bytes alone.
func TestDispatchRegionVerificationRejectsRenamedInputs(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	fixture := t.TempDir()
	const id = "dispatch-interface-reference"
	const target = "reference.md"
	// #nosec G703 -- Read the fixed canonical topic under the source checkout.
	body, err := os.ReadFile(filepath.Join(repo, "plugins/weft-local/docs/multi-executor.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := filepath.Join(fixture, target)
	writeMutationFixture(t, doc, body)

	generator := filepath.Join(fixture, "generator")
	verifier := filepath.Join(fixture, "docregions")
	registry := fmt.Sprintf("version: 1\ngenerators:\n  %s:\n    command: [%q]\n    description: Dispatch reference\n    target: %s\n    timeout: 30s\n", id, generator, target)
	writeMutationFixture(t, filepath.Join(fixture, ".weft", "doc-generators.yaml"), []byte(registry))
	runMutationSetup(t, fixture, "git", "init", "--quiet", "--template=")
	runMutationSetup(t, fixture, "git", "add", "--", target)
	buildMutationTool(t, repo, verifier, "./plugins/weft-local/internal/tools/docregions")
	buildMutationTool(t, repo, generator, "./tools/gen-dispatch-doc-region")
	checkMutationVerification(t, fixture, verifier, id, target, 0)

	for _, tc := range []struct{ name, source, from, to string }{
		{"CLI flag", "internal/cli/tasks_dispatch.go", `cmd.Flags().String("model",`, `cmd.Flags().String("model-region-probe",`},
		{"MCP property", "internal/mcp/daemon_enqueue_schema.go", `enqueueString("model",`, `enqueueString("model_region_probe",`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := filepath.Join(repo, tc.source)
			// #nosec G703 -- Sources are fixed repository paths in the test table.
			original, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Count(original, []byte(tc.from)) != 1 {
				t.Fatalf("expected one declaration to rename in %s", tc.source)
			}
			overlayDir := t.TempDir()
			mutant := filepath.Join(overlayDir, filepath.Base(source))
			writeMutationFixture(t, mutant, bytes.Replace(original, []byte(tc.from), []byte(tc.to), 1))
			overlay, err := json.Marshal(struct{ Replace map[string]string }{map[string]string{source: mutant}})
			if err != nil {
				t.Fatal(err)
			}
			overlayPath := filepath.Join(overlayDir, "overlay.json")
			writeMutationFixture(t, overlayPath, overlay)
			buildMutationTool(t, repo, generator, "./tools/gen-dispatch-doc-region", "-overlay="+overlayPath)
			checkMutationVerification(t, fixture, verifier, id, target, 1)
			// #nosec G703 -- doc names the fixed Markdown file in t.TempDir.
			after, err := os.ReadFile(doc)
			if err != nil || !bytes.Equal(after, body) {
				t.Fatalf("verify changed the fixture document: %v", err)
			}
		})
	}
}

func writeMutationFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// #nosec G703 -- All fixture destinations are built under a test-owned temporary directory.
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func runMutationSetup(t *testing.T, dir, binary string, args ...string) {
	t.Helper()
	// #nosec G204 -- Callers choose the local tool and supply test fixture arguments.
	cmd := exec.CommandContext(t.Context(), binary, args...)
	cmd.Dir = dir
	env := slices.DeleteFunc(cmd.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GIT_") })
	cmd.Env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GOPROXY=off", "GOSUMDB=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", binary, args, err, output)
	}
}

func buildMutationTool(t *testing.T, repo, output, pkg string, options ...string) {
	t.Helper()
	args := append([]string{"build", "-mod=readonly", "-buildvcs=false", "-o", output}, options...)
	runMutationSetup(t, repo, "go", append(args, pkg)...)
}

func checkMutationVerification(t *testing.T, fixture, verifier, id, target string, wantExit int) {
	t.Helper()
	// #nosec G204 -- verifier is the repository command built into t.TempDir.
	cmd := exec.CommandContext(t.Context(), verifier, "verify")
	cmd.Dir = fixture
	cmd.Env = append(cmd.Environ(), "HOME="+fixture)
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	exit := 0
	if errors.As(err, &exitErr) {
		exit = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("run doc-region verify: %v", err)
	}
	if exit != wantExit {
		t.Fatalf("doc-region verify exit = %d, want %d\n%s", exit, wantExit, output)
	}

	var report struct {
		ExitCode int `json:"exit_code"`
		Current  bool
		Findings []struct{ Code, File, ID string }
	}
	if err := json.Unmarshal(output, &report); err != nil {
		t.Fatalf("decode verification report: %v\n%s", err, output)
	}
	if report.ExitCode != wantExit || report.Current != (wantExit == 0) {
		t.Fatalf("unexpected verification report: %s", output)
	}
	if wantExit == 0 {
		if len(report.Findings) != 0 {
			t.Fatalf("unexpected findings: %s", output)
		}
		return
	}
	if len(report.Findings) != 1 || report.Findings[0].Code != "stale_region" ||
		report.Findings[0].File != target || report.Findings[0].ID != id {
		t.Fatalf("want stale_region for %s in %s, got %s", id, target, output)
	}
	t.Logf("doc-region verify reported stale_region for %s", id)
}

func TestAdhocTroubleshootingRegionMatchesGenerator(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "run", ".", "adhoc-troubleshooting")
	output, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte("adhoc_reference_journal_rollback")) {
		t.Fatalf("troubleshooting generator: %v\n%s", err, output)
	}
	source, err := os.ReadFile("../../docs/architecture/runner-contract.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := bytes.Cut(source, []byte("<!-- weft:generated id=adhoc-troubleshooting -->"))
	region, _, closed := bytes.Cut(rest, []byte("<!-- /weft:generated id=adhoc-troubleshooting -->"))
	if !ok || !closed || !bytes.Equal(bytes.TrimSpace(region), bytes.TrimSpace(output)) {
		t.Fatal("missing or stale troubleshooting region")
	}
}
