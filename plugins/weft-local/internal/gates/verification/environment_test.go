package verification

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func environmentFixture(t *testing.T, file, declaration string) VerificationInput {
	t.Helper()
	root := t.TempDir()
	policy := "verification: {commands: [[./check], [./check]], environment: " + declaration + "}\n"
	if file == workflowPolicyPath {
		policy = commandPolicyWorkflow + policy
	}
	writeFile(t, filepath.Join(root, file), policy)
	writeFile(t, filepath.Join(root, "check"), "#!/bin/sh\nprintf x >> marker\n")
	return VerificationInput{Root: root}
}

func expectRefusal(t *testing.T, input VerificationInput, kind, item string) {
	t.Helper()
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err != nil || !result.Blocked || result.CheckSucceeded || len(result.Evidence) != 0 || len(result.Findings) != 1 {
		t.Fatalf("want blocking %s for %s, got %+v, %v", kind, item, result, err)
	}
	f := result.Findings[0]
	if f.Category != kind || !strings.Contains(f.Message, item) || !strings.Contains(f.Message, kind) || f.ActionClass != "HUMAN_DECISION" || f.Severity != "HIGH" {
		t.Fatalf("wrong refusal: %+v", f)
	}
	if _, err := os.Stat(filepath.Join(input.Root, "marker")); !os.IsNotExist(err) {
		t.Fatalf("command ran before refusal: %v", err)
	}
}

func expectCommands(t *testing.T, input VerificationInput) {
	t.Helper()
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	data, readErr := os.ReadFile(filepath.Join(input.Root, "marker"))
	if err != nil || !result.CheckSucceeded || result.Blocked || readErr != nil || string(data) != "xx" {
		t.Fatalf("wanted ordered pass: %+v %v marker=%q %v", result, err, data, readErr)
	}
}

func TestVerificationEnvironmentBeforeCommands(t *testing.T) {
	for _, file := range []string{standalonePolicyPath, workflowPolicyPath} {
		t.Run(filepath.Base(file), func(t *testing.T) {
			input := environmentFixture(t, file, "{required: [GOCACHE]}")
			t.Setenv("GOCACHE", "  ")
			expectRefusal(t, input, "missing_env", "GOCACHE")
			if err := os.Unsetenv("GOCACHE"); err != nil {
				t.Fatal(err)
			}
			expectRefusal(t, input, "missing_env", "GOCACHE")
			t.Setenv("GOCACHE", t.TempDir())
			expectCommands(t, input)
		})
	}
}

func TestVerificationPolicyRejectsUnsupportedTool(t *testing.T) {
	bin := t.TempDir()
	marker := filepath.Join(bin, "observed")
	for _, name := range []string{"go", "unknown"} {
		writeFile(t, filepath.Join(bin, name), "#!/bin/sh\n: > '"+marker+"'\n")
	}
	t.Setenv("PATH", bin)
	for _, file := range []string{workflowPolicyPath, standalonePolicyPath} {
		input := environmentFixture(t, file, "{tools: {go: {exact: go1.2.3}, unknown: {exact: '1.0'}}}")
		_, err := loadVerificationPolicy(input.Root)
		var typed interface{ VerificationReason() (string, string) }
		if !errors.As(err, &typed) {
			t.Fatalf("missing typed load refusal: %v", err)
		}
		if kind, item := typed.VerificationReason(); kind != "unsupported_tool" || item != "unknown" {
			t.Fatalf("wrong reason %s %s", kind, item)
		}
		expectRefusal(t, input, "unsupported_tool", "unknown")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("probe launched at load: %v", err)
	}
}

func TestVerificationEnvironmentSchema(t *testing.T) {
	for _, decl := range []string{
		"{tools: {go: {exact: go1.2.3}, go: {exact: go1.2.3}}}",
		"{tools: {go: {exact: go1.2.3, extra: private}}}",
		"{tools: {go: {exact: 'go1.2." + strings.Repeat("1", 30) + "'}}}",
		"{required: [HOME, UNLISTED]}", "{image: 'https://example.invalid/build'}",
		"{image: 'build//invalid'}", "{image: 'build:tag?private'}",
		"{}", "null", "{required: []}", "{required: [HOME, HOME]}", "{required: [UNLISTED]}", "{required: {HOME: private}}", "{required: [HOME], required: [PATH]}", "{set: {HOME: private}}", "{tools: {}}", "{tools: {go: {min: go1.2.3}}}", "{tools: {go: {exact: go1.2}}}", "{tools: {make: {exact: 1.2}}}", "{image: 'name@private:tag'}", "{image: '" + strings.Repeat("x", 161) + "'}", "{image: &name build, required: [*name]}", "{<<: {required: [HOME]}}"} {
		input := environmentFixture(t, workflowPolicyPath, decl)
		if _, err := loadVerificationPolicy(input.Root); err == nil || strings.Contains(strings.ReplaceAll(err.Error(), input.Root, "<root>"), "private") {
			t.Errorf("invalid or disclosed %q: %v", decl, err)
		}
	}
	for _, extra := range []string{"", "commands: [], ", "go_test: [go, test], ", "test_timeout: 2m, "} {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, workflowPolicyPath), commandPolicyWorkflow+"verification: {"+extra+"environment: {required: [HOME]}}\n")
		if _, err := loadVerificationPolicy(root); err == nil {
			t.Errorf("accepted %q", extra)
		}
	}
}
