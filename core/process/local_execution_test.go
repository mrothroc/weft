package process

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/testutil/gitfixture"
)

const localBase = `# source
process: {name: fixture}
initial: draft
states:
 - {name: draft, executor_action: compose, execution: {session_affinity: draft, options: {effort: low, keep: value}}}
 - {name: inspect, executor_action: inspect, execution: {engine: old, model: old-model, independent_of: draft}}
 - {name: apply, executor_action: apply, execution: {session_affinity: draft}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: draft, to: [inspect]}
 - {from: inspect, to: [apply]}
 - {from: apply, to: [done]}
`

func putLocal(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, ".weft", name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadProjectWorkflowFileLocalExecution(t *testing.T) {
	root := t.TempDir()
	putLocal(t, root, "workflows/default.yaml", localBase)
	gitfixture.Init(t, root, gitfixture.InitOptions{Files: map[string]string{".gitignore": ".weft/*\n!.weft/process.yaml\n", ".weft/process.yaml": localBase}, Config: [][2]string{{"maintenance.auto", "false"}, {"gc.auto", "0"}}})
	putLocal(t, root, "execution.local.yaml", "stages:\n  inspect: {engine: reviewer, model: provider/model:variant}\n  draft: {options: {effort: high}}\n")
	if got := gitfixture.Run(t, root, "status", "--porcelain"); got != "" {
		t.Fatal(got)
	}
	want, err := ParseAndValidate([]byte(localBase), "base")
	if err != nil {
		t.Fatal(err)
	}
	want.States["draft"].Execution.Options["effort"] = "high"
	review := want.States["inspect"].Execution
	review.Engine, review.Model = "reviewer", "provider/model:variant"
	for _, tier := range []int{1, 2} {
		if tier == 2 {
			if err := os.Remove(filepath.Join(root, ".weft/process.yaml")); err != nil {
				t.Fatal(err)
			}
		}
		got, err := LoadProjectWorkflowFile(root)
		if err != nil {
			t.Fatal(err)
		}
		if got.Tier != tier || string(got.Data) != localBase || !reflect.DeepEqual(got.Definition, want) {
			t.Errorf("tier %d: draft=%+v inspect=%+v", tier, got.Definition.States["draft"].Execution, got.Definition.States["inspect"].Execution)
		}
	}
}

func TestLoadProjectWorkflowFileRejectsLocalExecution(t *testing.T) {
	root := t.TempDir()
	putLocal(t, root, "process.yaml", localBase)
	for _, tc := range [][2]string{
		{"", "expected nonempty stages mapping"},
		{"# no overrides\n", "expected nonempty stages mapping"},
		{"---\n", "expected nonempty stages mapping"},
		{"stages: {missing: {engine: x}}", "stages.missing names an unknown state"},
		{"stages: {inspect: {gate_bindings: []}}", "stages.inspect.gate_bindings is not allowed"},
		{"states: []", "states"},
		{"transitions: []", "transitions"},
		{"stages: {done: {model: x}}", "done"},
		{"stages: {inspect: {independent_of: x}}", "independent_of"},
		{"stages: {draft: {model: null}}", "model"},
		{"stages: {draft: {engine: a, engine: b}}", "engine"},
		{"stages: {draft: {model: x}}\n---\n{}", "document"},
		{"stages: {draft: {engine: '', model: x}}", "engine"},
		{"stages: {draft: {options: {effort: high, effort: low}}}", "effort"},
		{"stages: {draft: &patch {model: x}, inspect: *patch}", "unsupported"},
	} {
		putLocal(t, root, "execution.local.yaml", tc[0])
		got, err := LoadProjectWorkflowFile(root)
		var e *ProjectWorkflowFileError
		if got != nil || !errors.As(err, &e) || e.Path != filepath.Join(root, ".weft/execution.local.yaml") || (strings.HasPrefix(tc[1], "stages.") && e.Line != 1) || !strings.Contains(err.Error(), tc[1]) {
			t.Errorf("%s: %v", tc[0], err)
		}
	}
}

func TestLocalExecutionRequiresActiveSource(t *testing.T) {
	root := t.TempDir()
	putLocal(t, root, "execution.local.yaml", "stages: {inspect: {model: ''}}")
	if _, err := LoadProjectWorkflowFile(root); err == nil {
		t.Fatal("orphan overrides accepted")
	}
	putLocal(t, root, "workflows/default.yaml", localBase)
	putLocal(t, root, "process.yaml", strings.ReplaceAll(localBase, "inspect", "review"))
	if _, err := LoadProjectWorkflowFile(root); err == nil || !strings.Contains(err.Error(), "stages.inspect") {
		t.Fatalf("tier 2 leaked into tier 1: %v", err)
	}
	putLocal(t, root, "process.yaml", localBase)
	file, err := LoadProjectWorkflowFile(root)
	if err != nil {
		t.Fatal(err)
	}
	if e := file.Definition.States["inspect"].Execution; !e.ModelSet || e.Model != "" {
		t.Fatalf("empty model lost: %+v", e)
	}
	putLocal(t, root, "execution.local.yaml", "invalid")
	def, err := LoadWithOptions(t.Context(), root, "", nil, LoadOptions{IgnoreLocalExecution: true})
	if err != nil || def.States["inspect"].Execution.Model != "old-model" {
		t.Fatalf("worker rediscovered local file: %v", err)
	}
	putLocal(t, root, "process.yaml", "[")
	var failure *ProjectWorkflowFileError
	if _, err = LoadProjectWorkflowFile(root); !errors.As(err, &failure) || failure.Path != filepath.Join(root, ".weft/process.yaml") {
		t.Fatal(err)
	}
}
