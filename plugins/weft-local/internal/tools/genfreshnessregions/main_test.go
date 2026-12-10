package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/freshness"
)

func TestSortedUnique(t *testing.T) {
	got := sortedUnique([]string{"b", "a", "b", "c", "a"})
	want := "a,b,c"
	if strings.Join(got, ",") != want {
		t.Fatalf("sortedUnique: got %v, want %v", got, want)
	}
}

// TestStaleBinaryConstantsSectionMatchesVocabulary proves the rendered section is
// derived from the vocabulary enumerators rather than a second list: every
// AllStates/AllReasons value must appear exactly once as a row, and no row may
// name a value the vocabulary does not declare.
func TestStaleBinaryConstantsSectionMatchesVocabulary(t *testing.T) {
	section, err := staleBinaryConstantsSection()
	if err != nil {
		t.Fatalf("staleBinaryConstantsSection: %v", err)
	}
	rows := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(section), "\n") {
		if !strings.HasPrefix(line, "| ") || strings.HasPrefix(line, "| Category") || strings.HasPrefix(line, "|---") {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 4 {
			t.Fatalf("malformed row: %q", line)
		}
		cat := strings.TrimSpace(parts[1])
		val := strings.Trim(strings.TrimSpace(parts[2]), "`")
		key := cat + ":" + val
		if rows[key] {
			t.Fatalf("duplicate row %q in section:\n%s", key, section)
		}
		rows[key] = true
	}
	for _, s := range freshness.AllStates() {
		if !rows["freshness_state:"+string(s)] {
			t.Errorf("section omits freshness_state %q", string(s))
		}
	}
	for _, r := range freshness.AllReasons() {
		if !rows["reason_code:"+string(r)] {
			t.Errorf("section omits reason_code %q", string(r))
		}
	}
	if got, want := len(rows), len(freshness.AllStates())+len(freshness.AllReasons()); got != want {
		t.Fatalf("section has %d rows, want %d (states+reasons); extra rows are not in the vocabulary:\n%s", got, want, section)
	}
}

// --- YAML workflow parsing tests ---

func TestParseCIWorkflow(t *testing.T) {
	yaml := `on:
  public:
  push:
    branches: [main]
  pull_request:
    branches: [main]
jobs:
  check:
    runs-on: ubuntu-24.04
    steps:
      - run: bash .github/scripts/ci-check
`
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.yml")
	if err := os.WriteFile(path, []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}

	triggers, checkSteps, err := parseCIWorkflow(path)
	if err != nil {
		t.Fatalf("parseCIWorkflow: %v", err)
	}
	if len(triggers) != 3 || !slices.Contains(triggers, "repository publication") {
		t.Fatalf("expected push, pull request and publication triggers, got %v", triggers)
	}
	if len(checkSteps) != 1 || checkSteps[0] != "bash .github/scripts/ci-check" {
		t.Fatalf("expected the shared CI command, got %v", checkSteps)
	}
}

func TestParseCIWorkflow_Modified(t *testing.T) {
	// AC1 arm: feed modified workflow, assert output changes.
	yaml := `on:
  push:
    branches: [develop]
  pull_request:
    branches: [develop]
jobs:
  check:
    runs-on: ubuntu-latest
    steps:
      - run: make check
`
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.yml")
	if err := os.WriteFile(path, []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}

	triggers, _, err := parseCIWorkflow(path)
	if err != nil {
		t.Fatalf("parseCIWorkflow: %v", err)
	}

	got := strings.Join(triggers, ",")
	if !strings.Contains(got, "develop") {
		t.Fatalf("expected triggers to mention 'develop', got %q", got)
	}
}

func TestParseCIWorkflow_EmptyBranchListFailsLoud(t *testing.T) {
	// A push event WITH no branches means trigger on every branch — the generator
	// cannot auto-render this and must fail loudly so a human decides the text.
	yaml := `on:
  push:
  pull_request:
    branches: [main]
`
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.yml")
	if err := os.WriteFile(path, []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}

	_, _, err := parseCIWorkflow(path)
	if err == nil {
		t.Fatal("expected error from empty push branch list, got nil")
	}
	if !strings.Contains(err.Error(), "push") || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("error should mention 'push' and 'empty', got: %v", err)
	}
}

func TestParseCIWorkflow_EmptyPRBranchListFailsLoud(t *testing.T) {
	yaml := `on:
  push:
    branches: [main]
  pull_request:
`
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.yml")
	if err := os.WriteFile(path, []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}

	_, _, err := parseCIWorkflow(path)
	if err == nil {
		t.Fatal("expected error from empty pull_request branch list, got nil")
	}
	if !strings.Contains(err.Error(), "pull_request") || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("error should mention 'pull_request' and 'empty', got: %v", err)
	}
}

func TestParseReleaseWorkflow(t *testing.T) {
	yaml := `on:
  push:
    tags:
      - v*
`
	dir := t.TempDir()
	path := filepath.Join(dir, "release.yml")
	if err := os.WriteFile(path, []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}

	triggers, err := parseReleaseWorkflow(path)
	if err != nil {
		t.Fatalf("parseReleaseWorkflow: %v", err)
	}
	if len(triggers) != 1 {
		t.Fatalf("expected 1 trigger, got %d: %v", len(triggers), triggers)
	}
	if !strings.Contains(triggers[0], "v*") {
		t.Fatalf("expected trigger to mention 'v*', got %q", triggers[0])
	}
}

// --- AC1: CI triggers interpolation test ---
// Prove the output CHANGES when the input workflow changes.
func TestCITriggersInterpolation(t *testing.T) {
	dir := t.TempDir()

	// Write a known workflow.
	origYAML := `on:
  push:
    branches: [main]
  pull_request:
    branches: [main]
jobs:
  check:
    runs-on: ubuntu-latest
    steps:
      - run: make check
`
	origPath := filepath.Join(dir, "ci.yml")
	if err := os.WriteFile(origPath, []byte(origYAML), 0644); err != nil {
		t.Fatal(err)
	}

	// Parse it.
	origTriggers, _, err := parseCIWorkflow(origPath)
	if err != nil {
		t.Fatalf("original parse: %v", err)
	}
	origOutput := strings.Join(origTriggers, ",")

	// Write a DIFFERENT workflow (modified branches).
	modYAML := `on:
  push:
    branches: [develop]
  pull_request:
    branches: [develop]
jobs:
  check:
    runs-on: ubuntu-latest
    steps:
      - run: make check
`
	modPath := filepath.Join(dir, "ci_modified.yml")
	if err := os.WriteFile(modPath, []byte(modYAML), 0644); err != nil {
		t.Fatal(err)
	}

	modTriggers, _, err := parseCIWorkflow(modPath)
	if err != nil {
		t.Fatalf("modified parse: %v", err)
	}
	modOutput := strings.Join(modTriggers, ",")

	if origOutput == modOutput {
		t.Fatalf("AC1 FAIL: expected INTERPOLATED output to differ between main and develop triggers, but got identical: %q", origOutput)
	}
}

// Format list test
func TestFormatList(t *testing.T) {
	if got := formatList([]string{"main"}); got != "main" {
		t.Fatalf("formatList single: got %q, want 'main'", got)
	}
	if got := formatList([]string{"main", "develop"}); got != "main and develop" {
		t.Fatalf("formatList multi: got %q, want 'main and develop'", got)
	}
}

func TestFormatCheckSteps(t *testing.T) {
	if got := formatCheckSteps([]string{"make check"}); got != "its only check step is `make check`" {
		t.Fatalf("formatCheckSteps single: got %q", got)
	}
	if got := formatCheckSteps([]string{"make check", "make test"}); got != "its check steps are `make check` and `make test`" {
		t.Fatalf("formatCheckSteps multi: got %q", got)
	}
}

func TestFormatReleaseTriggers(t *testing.T) {
	// The trigger strings already contain backtick-quoted values from
	// parseReleaseWorkflow, so formatReleaseTriggers passes them through.
	if got := formatReleaseTriggers([]string{"tags matching `v*`"}); got != "tags matching `v*`" {
		t.Fatalf("formatReleaseTriggers single: got %q", got)
	}
	if got := formatReleaseTriggers([]string{"tags matching `v*`", "tags matching `release-*`"}); got != "tags matching `v*` and tags matching `release-*`" {
		t.Fatalf("formatReleaseTriggers multi: got %q", got)
	}
}
