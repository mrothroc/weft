package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testBeginMarker = "    # BEGIN gen-plan-review-scoring (generated from sdlc-contract/workflows/snippets/plan_review_scoring.yaml; edit the snippet and run `make generate`. DO NOT EDIT between markers.)\n"
	testEndMarker   = "    # END gen-plan-review-scoring\n"
	testSnippet     = "    stochastic:\n      - endpoint: review-service\n        regime: llm-plan\n    dimensions:\n      task_definition: 0.25\n      work_breakdown: 0.20\n      sequencing: 0.15\n      dependencies: 0.15\n      risk_management: 0.10\n      technical_completeness: 0.10\n      quality_planning: 0.05\n    threshold: 5\n"
)

func TestRunSplicesSnippetIntoTargetsAndIsIdempotent(t *testing.T) {
	tmpDir := t.TempDir()
	snippet := writeFile(t, tmpDir, "snippet.yaml", testSnippet)
	targetA := writeFile(t, tmpDir, "target-a.yaml", validTarget("    stochastic: []\n    dimensions: {}\n    threshold: 1\n"))
	targetB := writeFile(t, tmpDir, "target-b.yaml", validTarget("    stochastic:\n      - endpoint: stale\n        regime: stale\n    dimensions:\n      stale: 0.01\n    threshold: 9\n"))

	if err := Run([]string{
		"--snippet", snippet,
		"--target", targetA,
		"--target", targetB,
	}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	want := validTarget(testSnippet)
	for _, target := range []string{targetA, targetB} {
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", target, err)
		}
		if string(got) != want {
			t.Fatalf("%s content mismatch\ngot:\n%s\nwant:\n%s", target, got, want)
		}
	}

	before, err := os.ReadFile(targetA)
	if err != nil {
		t.Fatalf("ReadFile(targetA before second run): %v", err)
	}
	if err := Run([]string{
		"--snippet", snippet,
		"--target", targetA,
		"--target", targetB,
	}); err != nil {
		t.Fatalf("second Run() error = %v", err)
	}
	after, err := os.ReadFile(targetA)
	if err != nil {
		t.Fatalf("ReadFile(targetA after second run): %v", err)
	}
	if !bytes.Equal(after, before) {
		t.Fatalf("idempotent run changed %s", targetA)
	}
}

func TestRunErrorsWithoutModifyingTarget(t *testing.T) {
	cases := []struct {
		name          string
		snippet       string
		targetContent string
	}{
		{
			name:          "missing BEGIN",
			snippet:       testSnippet,
			targetContent: strings.Replace(validTarget("    stochastic: []\n    dimensions: {}\n    threshold: 1\n"), testBeginMarker, "", 1),
		},
		{
			name:          "missing END",
			snippet:       testSnippet,
			targetContent: strings.Replace(validTarget("    stochastic: []\n    dimensions: {}\n    threshold: 1\n"), testEndMarker, "", 1),
		},
		{
			name:          "duplicate BEGIN",
			snippet:       testSnippet,
			targetContent: strings.Replace(validTarget("    stochastic: []\n    dimensions: {}\n    threshold: 1\n"), testBeginMarker, testBeginMarker+testBeginMarker, 1),
		},
		{
			name:          "END before BEGIN",
			snippet:       testSnippet,
			targetContent: endBeforeBeginTarget("    stochastic: []\n    dimensions: {}\n    threshold: 1\n"),
		},
		{
			name:          "empty snippet",
			snippet:       "",
			targetContent: validTarget("    stochastic: []\n    dimensions: {}\n    threshold: 1\n"),
		},
		{
			name:          "snippet without trailing newline",
			snippet:       strings.TrimSuffix(testSnippet, "\n"),
			targetContent: validTarget("    stochastic: []\n    dimensions: {}\n    threshold: 1\n"),
		},
		{
			name:          "snippet containing tabs",
			snippet:       strings.Replace(testSnippet, "    stochastic:", "\tstochastic:", 1),
			targetContent: validTarget("    stochastic: []\n    dimensions: {}\n    threshold: 1\n"),
		},
		{
			name:          "spliced document fails ParseProcessYAML",
			snippet:       "    stochastic: [\n",
			targetContent: validTarget("    stochastic: []\n    dimensions: {}\n    threshold: 1\n"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			snippet := writeFile(t, tmpDir, "snippet.yaml", tc.snippet)
			target := writeFile(t, tmpDir, "target.yaml", tc.targetContent)
			before, err := os.ReadFile(target)
			if err != nil {
				t.Fatalf("ReadFile(target before Run): %v", err)
			}

			err = Run([]string{"--snippet", snippet, "--target", target})
			if err == nil {
				t.Fatal("Run() error = nil, want error")
			}

			after, err := os.ReadFile(target)
			if err != nil {
				t.Fatalf("ReadFile(target after Run): %v", err)
			}
			if !bytes.Equal(after, before) {
				t.Fatalf("Run() modified target after error\nafter:\n%s\nbefore:\n%s", after, before)
			}
		})
	}
}

func validTarget(generatedRegion string) string {
	return "process:\n" +
		"  name: fixture\n" +
		"states:\n" +
		"  - name: open\n" +
		"initial: open\n" +
		"transitions: []\n" +
		"gates:\n" +
		"  plan_review:\n" +
		"    deterministic: [completeness]\n" +
		testBeginMarker +
		generatedRegion +
		testEndMarker
}

func endBeforeBeginTarget(generatedRegion string) string {
	return "process:\n" +
		"  name: fixture\n" +
		"states:\n" +
		"  - name: open\n" +
		"initial: open\n" +
		"transitions: []\n" +
		"gates:\n" +
		"  plan_review:\n" +
		"    deterministic: [completeness]\n" +
		testEndMarker +
		generatedRegion +
		testBeginMarker
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
	return path
}
