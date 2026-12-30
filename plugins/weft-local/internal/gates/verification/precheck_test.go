package verification

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/result"
)

const lintHeader = "WEFT_GO_TEST_PRECHECK/v1 lint "

func lintExit(stderr string) execproc.Result {
	return execproc.Result{Class: execproc.ExitError, ExitCode: 1, Err: errors.New("exit status 1"), StderrComplete: true, Stderr: stderr}
}

func lintEvaluation(t *testing.T, root string, raw execproc.Result, policy Policy) string {
	t.Helper()
	g := BuildTestGate{}
	_, r := runProcess(t.Context(), func(context.Context, execproc.Spec) execproc.Result { return raw }, "", 0, nil, "wrapper", nil)
	findings, blocked := commandFindings(t.Context(), r, 0, "wrapper", nil)
	failure := prefixFailure(policy, "test", r, findings, blocked)
	f, err := g.compareBaseTestFailures(t.Context(), VerificationInput{Root: root}, policy, nil, []string{"CHILD=childCanary"}, raw, "wrapper", failure)
	if err != nil || len(f.Findings) == 0 || f.CheckSucceeded || f.DegradedSummary != "" {
		t.Fatalf("lost rejection %v", err)
	}
	return f.RejectionDiagnostic()
}

func lintReport(t *testing.T, root string, paths ...string) string {
	t.Helper()
	lines := []string{}
	for _, p := range paths {
		writeFile(t, filepath.Join(root, p), "package widget\n")
		lines = append(lines, "SIZE_LIMIT: "+p+" (50 bytes, limit 40)")
	}
	b, err := json.Marshal(lines)
	if err != nil {
		t.Fatal(err)
	}
	return lintHeader + string(b) + "\n"
}

func TestRepositoryLintDiagnosticDisclosureAndLimit(t *testing.T) {
	root := t.TempDir()
	policy := Policy{GoTest: []string{"wrapper"}}
	t.Setenv("PARENT", "parentCanary")
	t.Setenv("SHORT", "xy")
	report := lintReport(t, root, "parentCanary.go", "dir/childCanary.go", "ghp_synthetic.go", "xy/file.go", "safe.go", "other.go")
	noise := strings.Repeat("noise.go:1\n", 300) + "launcher: === RUN   preflight\n"
	got := lintEvaluation(t, root, lintExit(noise+report+"exit status 1\n"), policy)
	if got != "repository lint failed: SIZE_LIMIT: safe.go (50 bytes, limit 40)" {
		t.Fatal(got)
	}
	t.Setenv("PARENT", "")
	if !strings.Contains(lintEvaluation(t, root, lintExit(report), policy), "parentCanary.go") {
		t.Fatal("missing positive control")
	}
	deep := strings.Repeat(strings.Repeat("a", 100)+"/", 5)
	got = lintEvaluation(t, root, lintExit(lintReport(t, root, deep+"ghp_hidden.go", "safe.go")), policy)
	if !strings.Contains(got, "safe.go") {
		t.Fatal("clipped before filtering")
	}
	path := strings.Repeat(strings.Repeat("一", 32)+"/", 5) + "file.go"
	got = lintEvaluation(t, root, lintExit(lintReport(t, root, path)), policy)
	if !utf8.ValidString(got) || !result.ValidRejectionDiagnostic(got) || len(got) > result.MaxDiagnosticBytes || !strings.HasSuffix(got, "... (truncated)") {
		t.Fatal(got)
	}
}

func TestRepositoryLintDiagnosticAllDetailsFiltered(t *testing.T) {
	root := t.TempDir()
	for _, s := range []string{lintReport(t, root, "ghp_secret.go", "childCanary.go"), lintReport(t, root), lintHeader + `["RULE: missing.go","RULE: bad\nline"]` + "\n"} {
		if got := lintEvaluation(t, root, lintExit(s), Policy{GoTest: []string{"wrapper"}}); got != "repository lint failed" {
			t.Fatal(got)
		}
	}
}

func TestRepositoryLintDiagnosticPrecedence(t *testing.T) {
	root := t.TempDir()
	marker := lintReport(t, root, "sample.go")
	policy := Policy{GoTest: []string{"wrapper"}}
	cut := lintExit(marker)
	cut.StderrTruncated = true
	unknown := lintExit(marker)
	unknown.StderrComplete = false
	stdout := lintExit("")
	stdout.Stdout = marker
	for _, raw := range []execproc.Result{
		cut, unknown, stdout, lintExit(marker + marker), lintExit(strings.TrimSpace(marker)),
		lintExit(lintHeader + "[null]\n"), lintExit(lintHeader + "[] junk\n"),
		lintExit(strings.Replace(marker, "v1", "v2", 1)),
		lintExit(lintHeader + strings.Repeat(" ", 16384) + "[]\n"),
		lintExit("OVER_CAP: sample.go\n"),
	} {
		if got := lintEvaluation(t, root, raw, policy); got != "test failed" {
			t.Fatal(got)
		}
	}
	for _, p := range []Policy{{}, {GoTest: policy.GoTest, Environment: &Environment{}}} {
		if got := lintEvaluation(t, root, lintExit(marker), p); got != "test failed" {
			t.Fatal(got)
		}
	}
	for _, s := range []string{"=== RUN   TestExample\n--- FAIL: TestExample (0.00s)\nFAIL\texample.org/pkg\t0.01s\n", "FAIL\texample.org/pkg [setup failed]\n"} {
		if got := lintEvaluation(t, root, lintExit(marker+s), policy); strings.Contains(got, "lint") {
			t.Fatal(got)
		}
	}
}
