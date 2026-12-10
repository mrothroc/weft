package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRunGeneratesGoAndOpenAPI(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	goOut := filepath.Join(tmpDir, "design_lifecycle_generated.go")
	embedOut := filepath.Join(tmpDir, "design_lifecycle_embed_generated.go")
	openAPIOut := filepath.Join(tmpDir, "design_status_enum.yaml")

	err := Run([]string{
		"--in", filepath.Join("..", "..", "sdlc-contract", "workflows", "design-lifecycle.yaml"),
		"--go-out", goOut,
		"--embed-out", embedOut,
		"--openapi-out", openAPIOut,
		"--package", "model",
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	goData, err := os.ReadFile(goOut)
	if err != nil {
		t.Fatalf("ReadFile(goOut): %v", err)
	}
	goText := string(goData)

	for _, want := range []string{
		"DO NOT EDIT",
		"package model",
		"type DesignStatus string",
		"const DesignProcessName = \"design-lifecycle\"",
		"DesignStatusDraft",
		"DesignStatusApproved",
		"DesignStatusRejected",
		"= \"draft\"",
		"= \"approved\"",
		"= \"rejected\"",
		"func DesignStatuses() []string",
		"func IsDesignStatus(value string) bool",
	} {
		if !strings.Contains(goText, want) {
			t.Fatalf("generated Go missing %q\n%s", want, goText)
		}
	}

	embedData, err := os.ReadFile(embedOut)
	if err != nil {
		t.Fatalf("ReadFile(embedOut): %v", err)
	}
	if !strings.Contains(string(embedData), "const embeddedDesignLifecycleYAML = ") {
		t.Fatalf("generated embed Go missing const\n%s", embedData)
	}

	openAPIData, err := os.ReadFile(openAPIOut)
	if err != nil {
		t.Fatalf("ReadFile(openAPIOut): %v", err)
	}
	openAPIText := string(openAPIData)

	for _, want := range []string{
		"DO NOT EDIT",
		"components:",
		"schemas:",
		"DesignStatus:",
		"Allowed values for the design status field.",
		"enum:",
		"- draft",
		"- approved",
		"- rejected",
	} {
		if !strings.Contains(openAPIText, want) {
			t.Fatalf("generated OpenAPI missing %q\n%s", want, openAPIText)
		}
	}
}

func TestRunGeneratesEmbedGo(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	input := filepath.Join("..", "..", "sdlc-contract", "workflows", "release-lifecycle.yaml")
	embedOut := filepath.Join(tmpDir, "release_lifecycle_embed_generated.go")

	err := Run([]string{
		"--in", input,
		"--embed-out", embedOut,
		"--package", "bff",
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	embedData, err := os.ReadFile(embedOut)
	if err != nil {
		t.Fatalf("ReadFile(embedOut): %v", err)
	}
	embedText := string(embedData)

	for _, want := range []string{
		"DO NOT EDIT",
		"package bff",
		"const embeddedReleaseLifecycleYAML = ",
	} {
		if !strings.Contains(embedText, want) {
			t.Fatalf("generated embed Go missing %q\n%s", want, embedText)
		}
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, embedOut, embedData, 0)
	if err != nil {
		t.Fatalf("parser.ParseFile(embedOut): %v\n%s", err, embedText)
	}

	gotYAML, ok := constStringValue(t, file, "embeddedReleaseLifecycleYAML")
	if !ok {
		t.Fatalf("generated embed Go missing embeddedReleaseLifecycleYAML\n%s", embedText)
	}

	wantYAML, err := os.ReadFile(input)
	if err != nil {
		t.Fatalf("ReadFile(input): %v", err)
	}
	if gotYAML != string(wantYAML) {
		t.Fatalf("embedded YAML mismatch\ngot:\n%s\nwant:\n%s", gotYAML, wantYAML)
	}
}

func TestRunSourcePathIsStableAcrossInvocationDirs(t *testing.T) {
	t.Parallel()

	// Build an isolated module rooted at moduleDir/ with the lifecycle YAML
	// nested inside it. The generated Source comment must be the same regardless
	// of which absolute prefix the YAML lives under (e.g. which git worktree
	// the generator was invoked from), because the stable label is computed
	// from the YAML's enclosing go.mod.
	//
	// Driving this directly through stableSourceLabel keeps the test free of
	// process-global state (no os.Chdir), so it stays compatible with the
	// rest of the package's t.Parallel() suite.
	moduleA := t.TempDir()
	moduleB := t.TempDir()
	for _, root := range []string{moduleA, moduleB} {
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.test\n\ngo 1.22\n"), 0o644); err != nil {
			t.Fatalf("write go.mod under %s: %v", root, err)
		}
		yamlDir := filepath.Join(root, "workflows")
		if err := os.MkdirAll(yamlDir, 0o755); err != nil {
			t.Fatalf("mkdir workflows under %s: %v", root, err)
		}
		if err := os.WriteFile(filepath.Join(yamlDir, "design-lifecycle.yaml"), []byte("process:\n  name: design-lifecycle\n"), 0o644); err != nil {
			t.Fatalf("write yaml under %s: %v", root, err)
		}
	}

	want := "workflows/design-lifecycle.yaml"
	gotA := stableSourceLabel(filepath.Join(moduleA, "workflows", "design-lifecycle.yaml"))
	gotB := stableSourceLabel(filepath.Join(moduleB, "workflows", "design-lifecycle.yaml"))
	if gotA != want || gotB != want {
		t.Fatalf("stableSourceLabel produced absolute-prefix-dependent output:\nmoduleA -> %q\nmoduleB -> %q\nwant: %q", gotA, gotB, want)
	}

	// Inputs outside any module fall back to the basename so output is still
	// deterministic across worktrees.
	standalone := filepath.Join(t.TempDir(), "loose.yaml")
	if err := os.WriteFile(standalone, []byte("process:\n  name: loose\n"), 0o644); err != nil {
		t.Fatalf("write loose yaml: %v", err)
	}
	if got := stableSourceLabel(standalone); got != "loose.yaml" {
		t.Fatalf("standalone fallback: got %q, want %q", got, "loose.yaml")
	}
}

func TestRunRejectsMalformedYAML(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	badInput := filepath.Join(tmpDir, "bad.yaml")
	if err := os.WriteFile(badInput, []byte("process:\n  name: bad\nstates: ["), 0o644); err != nil {
		t.Fatalf("WriteFile(badInput): %v", err)
	}

	err := Run([]string{
		"--in", badInput,
		"--go-out", filepath.Join(tmpDir, "bad.go"),
		"--package", "model",
	})
	if err == nil {
		t.Fatal("Run() error = nil, want malformed YAML error")
	}
	if !strings.Contains(err.Error(), "invalid YAML") {
		t.Fatalf("Run() error = %v, want invalid YAML", err)
	}
}

func TestRunRejectsMissingProcessName(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	input := filepath.Join(tmpDir, "missing-process-name.yaml")
	if err := os.WriteFile(input, []byte(`
process:
  version: "1.0"
states:
  - name: draft
initial: draft
transitions: []
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
params:
  claim_timeout: 30m
  max_attempts: 1
  poison_task_escalation: false
`), 0o644); err != nil {
		t.Fatalf("WriteFile(input): %v", err)
	}

	err := Run([]string{
		"--in", input,
		"--go-out", filepath.Join(tmpDir, "out.go"),
		"--package", "model",
	})
	if err == nil {
		t.Fatal("Run() error = nil, want missing process name error")
	}
	if !strings.Contains(err.Error(), "missing process name") {
		t.Fatalf("Run() error = %v, want missing process name", err)
	}
}

func TestRunIsIdempotent(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	goOut := filepath.Join(tmpDir, "design_lifecycle_generated.go")
	openAPIOut := filepath.Join(tmpDir, "design_status_enum.yaml")
	args := []string{
		"--in", filepath.Join("..", "..", "sdlc-contract", "workflows", "design-lifecycle.yaml"),
		"--go-out", goOut,
		"--openapi-out", openAPIOut,
		"--package", "model",
	}

	if err := Run(args); err != nil {
		t.Fatalf("first Run() error = %v", err)
	}
	firstGo, err := os.ReadFile(goOut)
	if err != nil {
		t.Fatalf("ReadFile(first goOut): %v", err)
	}
	firstOpenAPI, err := os.ReadFile(openAPIOut)
	if err != nil {
		t.Fatalf("ReadFile(first openAPIOut): %v", err)
	}

	if err := Run(args); err != nil {
		t.Fatalf("second Run() error = %v", err)
	}
	secondGo, err := os.ReadFile(goOut)
	if err != nil {
		t.Fatalf("ReadFile(second goOut): %v", err)
	}
	secondOpenAPI, err := os.ReadFile(openAPIOut)
	if err != nil {
		t.Fatalf("ReadFile(second openAPIOut): %v", err)
	}

	if !bytes.Equal(firstGo, secondGo) {
		t.Fatalf("generated Go differs across runs\nfirst:\n%s\nsecond:\n%s", firstGo, secondGo)
	}
	if !bytes.Equal(firstOpenAPI, secondOpenAPI) {
		t.Fatalf("generated OpenAPI differs across runs\nfirst:\n%s\nsecond:\n%s", firstOpenAPI, secondOpenAPI)
	}
}

func TestRunSupportsTaskStyleOverrides(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	goOut := filepath.Join(tmpDir, "task_lifecycle_generated.go")
	openAPIOut := filepath.Join(tmpDir, "task_status_enum.yaml")

	err := Run([]string{
		"--in", filepath.Join("..", "..", "sdlc-contract", "workflows", "software-engineering.yaml"),
		"--go-out", goOut,
		"--openapi-out", openAPIOut,
		"--package", "model",
		"--entity-name", "task",
		"--entity-title", "GeneratedTask",
		"--type-name", "generatedTaskStatus",
		"--states-func", "generatedTaskStatuses",
		"--valid-func", "isGeneratedTaskStatus",
		"--schema-name", "TaskStatus",
		"--process-const", "TaskProcessName",
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	goData, err := os.ReadFile(goOut)
	if err != nil {
		t.Fatalf("ReadFile(goOut): %v", err)
	}
	goText := string(goData)

	for _, want := range []string{
		"type generatedTaskStatus string",
		"const TaskProcessName = \"software-engineering\"",
		"GeneratedTaskStatusVerified",
		"GeneratedTaskStatusReviewing",
		"GeneratedTaskStatusWaitingForHuman",
		"func generatedTaskStatuses() []string",
		"func isGeneratedTaskStatus(value string) bool",
	} {
		if !strings.Contains(goText, want) {
			t.Fatalf("generated Go missing %q\n%s", want, goText)
		}
	}

	openAPIData, err := os.ReadFile(openAPIOut)
	if err != nil {
		t.Fatalf("ReadFile(openAPIOut): %v", err)
	}
	openAPIText := string(openAPIData)

	for _, want := range []string{
		"TaskStatus:",
		"Allowed values for the task status field.",
		"- verified",
		"- reviewing",
		"- waiting_for_human",
	} {
		if !strings.Contains(openAPIText, want) {
			t.Fatalf("generated OpenAPI missing %q\n%s", want, openAPIText)
		}
	}
}

func constStringValue(t *testing.T, file *ast.File, constName string) (string, bool) {
	t.Helper()

	for _, decl := range file.Decls {
		genDecl, ok := decl.(*ast.GenDecl)
		if !ok || genDecl.Tok != token.CONST {
			continue
		}
		for _, spec := range genDecl.Specs {
			valueSpec, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for idx, name := range valueSpec.Names {
				if name.Name != constName {
					continue
				}
				if idx >= len(valueSpec.Values) {
					t.Fatalf("const %s has no value", constName)
				}
				lit, ok := valueSpec.Values[idx].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("const %s is not a string literal", constName)
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("strconv.Unquote(%s): %v", lit.Value, err)
				}
				return value, true
			}
		}
	}

	return "", false
}
