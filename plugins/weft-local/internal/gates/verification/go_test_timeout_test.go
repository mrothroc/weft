package verification

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func TestVerificationGoTestPerBinaryTimeout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		budget time.Duration
		want   time.Duration
	}{
		{"fifteen_minutes", 15 * time.Minute, 14 * time.Minute},
		{"twenty_minutes", 20 * time.Minute, 19 * time.Minute},
		{"thirty_seconds", 30 * time.Second, 27 * time.Second},
		{"one_minute", time.Minute, 54 * time.Second},
		{"two_minutes", 2 * time.Minute, time.Minute + 48*time.Second},
		{"ten_minutes", 10 * time.Minute, 9 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := goTestPerBinaryTimeout(tc.budget)
			if got != tc.want {
				t.Fatalf("goTestPerBinaryTimeout(%s) = %s, want %s", tc.budget, got, tc.want)
			}
			if got <= 0 || got >= tc.budget {
				t.Fatalf("goTestPerBinaryTimeout(%s) = %s, want a positive limit strictly below the budget", tc.budget, got)
			}
		})
	}
}

func TestVerificationGoTestCallerTimeoutClamped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prefix []string
		budget time.Duration
		want   time.Duration
	}{
		{"caller_equals_less", []string{"go", "test", "-timeout=5m"}, 15 * time.Minute, 5 * time.Minute},
		{"caller_separate_less", []string{"go", "test", "-timeout", "5m"}, 15 * time.Minute, 5 * time.Minute},
		{"caller_equals_over", []string{"go", "test", "-timeout=30m"}, 15 * time.Minute, 14 * time.Minute},
		{"caller_separate_over", []string{"go", "test", "-timeout", "30m"}, 15 * time.Minute, 14 * time.Minute},
		{"caller_zero_disables", []string{"go", "test", "-timeout=0"}, 15 * time.Minute, 14 * time.Minute},
		{"derived_when_absent", nil, 15 * time.Minute, 14 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, args := goTestCommand(tc.prefix, []string{"./changed"}, tc.budget)
			values := goTestTimeoutArgs(t, args)
			if len(values) != 1 || values[0] != tc.want {
				t.Fatalf("goTestCommand(%q) timeout args = %v, args = %q; want exactly one %s", tc.prefix, values, args, tc.want)
			}
			if tc.prefix != nil && tc.want < goTestPerBinaryTimeout(tc.budget) {
				if !strings.Contains(strings.Join(args, " "), strings.Join(tc.prefix[1:], " ")) {
					t.Fatalf("caller-supplied timeout argv was not respected: %q", args)
				}
			}
		})
	}
}

func goTestTimeoutArgs(t *testing.T, args []string) []time.Duration {
	t.Helper()
	var values []time.Duration
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-timeout" || arg == "--timeout":
			if i+1 >= len(args) {
				t.Fatalf("timeout flag without a value in %q", args)
			}
			value, err := time.ParseDuration(args[i+1])
			if err != nil {
				t.Fatalf("parse timeout %q in %q: %v", args[i+1], args, err)
			}
			values = append(values, value)
			i++
		case strings.HasPrefix(arg, "-timeout="), strings.HasPrefix(arg, "--timeout="):
			_, raw, _ := strings.Cut(arg, "=")
			value, err := time.ParseDuration(raw)
			if err != nil {
				t.Fatalf("parse timeout %q in %q: %v", arg, args, err)
			}
			values = append(values, value)
		}
	}
	return values
}

func TestVerificationGoTestTimeoutFollowsPolicy(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		policy               string
		fullSuite            bool
		additionalPackages   int
		wantCandidateBudget  time.Duration
		wantBaseBudget       time.Duration
		wantCandidateTimeout time.Duration
		wantBaseTimeout      time.Duration
	}{
		{
			name:                 "policy_scoped",
			policy:               "verification: {go_test: [go, test], test_timeout: 15m}\n",
			wantCandidateBudget:  15 * time.Minute,
			wantBaseBudget:       15 * time.Minute,
			wantCandidateTimeout: 14 * time.Minute,
			wantBaseTimeout:      14 * time.Minute,
		},
		{
			name:                 "policy_wildcard",
			policy:               "verification: {go_test: [go, test], test_timeout: 30s}\n",
			fullSuite:            true,
			wantCandidateBudget:  30 * time.Second,
			wantBaseBudget:       30 * time.Second,
			wantCandidateTimeout: 27 * time.Second,
			wantBaseTimeout:      27 * time.Second,
		},
		{
			name:                 "wildcard_default",
			fullSuite:            true,
			wantCandidateBudget:  wildcardTimeout(),
			wantBaseBudget:       wildcardTimeout(),
			wantCandidateTimeout: goTestPerBinaryTimeout(wildcardTimeout()),
			wantBaseTimeout:      goTestPerBinaryTimeout(wildcardTimeout()),
		},
		{
			name:                 "scoped_default",
			additionalPackages:   9,
			wantCandidateBudget:  scaleTimeout(10),
			wantBaseBudget:       scaleTimeout(1),
			wantCandidateTimeout: goTestPerBinaryTimeout(scaleTimeout(10)),
			wantBaseTimeout:      goTestPerBinaryTimeout(scaleTimeout(1)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := baseComparisonRepo(t, "func TestBaseFixture(t *testing.T) {}\n")
			base := selectionCommit(t, root)
			writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst Candidate = true\n")
			for i := 0; i < tc.additionalPackages; i++ {
				writeFile(t, filepath.Join(root, "extra", "pkg"+string(rune('a'+i)), "code.go"), "package pkg"+string(rune('a'+i))+"\n")
			}
			if tc.policy != "" {
				writeFile(t, filepath.Join(root, workflowPolicyPath), commandPolicyWorkflow+tc.policy)
			}
			if tc.fullSuite {
				writeFile(t, filepath.Join(root, "go.mod"), "module "+baseComparisonModule+"\n\ngo 1.24.0\n// run the full suite\n")
			}
			type launch struct {
				candidate bool
				budget    time.Duration
				args      []string
			}
			var launches []launch
			g := &BuildTestGate{testRunner: func(ctx context.Context, spec execproc.Spec) execproc.Result {
				candidate := spec.Dir == root
				launches = append(launches, launch{candidate: candidate, budget: spec.Timeout, args: append([]string(nil), spec.Args...)})
				name := "TestCandidate"
				if !candidate {
					name = "TestBase"
				}
				stdout := "=== RUN   " + name + "\n    code_test.go:1: " + strings.ToLower(name) + " failure\n--- FAIL: " + name + " (0.00s)\nFAIL\t" + baseComparisonModule + "/changed\t0.01s\n"
				return execproc.Result{Class: execproc.ExitError, ExitCode: 1, Err: errors.New("exit status 1"), Stdout: stdout}
			}}
			if _, err := g.Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base}); err != nil {
				t.Fatalf("Evaluate() error = %v", err)
			}
			if len(launches) != 2 || !launches[0].candidate || launches[1].candidate {
				t.Fatalf("test launches = %+v, want candidate then base", launches)
			}
			wantBudgets := map[bool]time.Duration{true: tc.wantCandidateBudget, false: tc.wantBaseBudget}
			wantTimeouts := map[bool]time.Duration{true: tc.wantCandidateTimeout, false: tc.wantBaseTimeout}
			for i, got := range launches {
				if got.budget != wantBudgets[got.candidate] {
					t.Fatalf("launch %d (%s) budget = %s, want %s", i, map[bool]string{true: "candidate", false: "base"}[got.candidate], got.budget, wantBudgets[got.candidate])
				}
				if values := goTestTimeoutArgs(t, got.args); len(values) != 1 || values[0] != wantTimeouts[got.candidate] {
					t.Fatalf("launch %d args = %q, timeout args = %v, want exactly one %s", i, got.args, values, wantTimeouts[got.candidate])
				}
			}
		})
	}
}

func TestVerificationGoTestScaledDefaultDoesNotTruncateReport(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("scaled go wrapper requires a POSIX shell")
	}
	root := baseComparisonRepo(t, `import (
	"os"
	"time"
)
func TestSlow(t *testing.T) {
	time.Sleep(1500 * time.Millisecond)
	file, err := os.OpenFile(os.Getenv("HOME")+"/slow-ran", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString("x"); err != nil {
		t.Fatal(err)
	}
}
func TestShared(t *testing.T) { t.Fatal("shared failure") }
`)
	// Declared commands omit GOWORK. Keep both go test and the base go list
	// inside this fixture when TMPDIR lives under another Go workspace.
	writeFile(t, filepath.Join(root, "go.work"), "go 1.24.0\n\nuse .\n")
	base := selectionCommit(t, root)
	writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst Candidate = true\n")
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "scaled-go"), `#!/bin/sh
for arg in "$@"; do
  case "$arg" in
    -timeout|-timeout=*|--timeout|--timeout=*) exec go "$@" ;;
  esac
done
first="$1"
shift
exec go "$first" -timeout=1s "$@"
`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	home := t.TempDir()
	t.Setenv("HOME", home)
	// Keep cold compilation out of the scaled deadline. Only the gate runs
	// TestSlow and writes the candidate and base completion markers.
	warm := exec.CommandContext(t.Context(), "go", "test", "-c", "-o", os.DevNull, "./changed")
	warm.Dir = root
	if out, err := warm.CombinedOutput(); err != nil {
		t.Fatalf("compile slow fixture: %v\n%s", err, out)
	}
	writeFile(t, filepath.Join(root, workflowPolicyPath), commandPolicyWorkflow+"verification: {go_test: [scaled-go, test], test_timeout: 10s}\n")

	got, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
	if err != nil {
		t.Fatalf("Evaluate() error = %v", err)
	}
	ran, err := os.ReadFile(filepath.Join(home, "slow-ran"))
	if err != nil || len(ran) != 2 {
		t.Fatalf("slow test completion marker = %q, %v; want the test to complete on candidate and base. Evaluate() = %+v", ran, err, got)
	}
	if got.Blocked || got.CheckSucceeded || len(got.Findings) != 1 || got.DegradedSummary == "" {
		t.Fatalf("Evaluate() = %+v, want a degraded shared-failure result with a complete report", got)
	}
	requireComparisonFinding(t, got.Findings[0], "INFO", "environment", "",
		base, "reproduced on the base", "TestShared", "Verification degraded")
}
