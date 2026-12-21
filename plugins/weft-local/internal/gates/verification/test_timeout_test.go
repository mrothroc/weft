package verification

import (
	"context"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func TestVerificationTestTimeoutPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, wantError string
	}{
		{"with_default_runner", `test_timeout: 17s`, ""},
		{"with_go_test", `go_test: [go, test], test_timeout: 1.5s`, ""},
		{"non_string", `test_timeout: 17`, "duration"},
		{"unparsable", `test_timeout: soon`, "duration"},
		{"zero", `test_timeout: 0s`, "duration"},
		{"negative", `test_timeout: -1s`, "duration"},
		{"with_commands", `commands: [], test_timeout: 17s`, "verification.commands"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, ".weft", "process.yaml")
			writeFile(t, path, commandPolicyWorkflow+"verification: {"+tc.yaml+"}\n")
			_, err := loadVerificationPolicy(root)
			if tc.wantError == "" {
				if err != nil {
					t.Fatalf("load verification policy: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "schema error") || !strings.Contains(err.Error(), "verification.test_timeout") ||
				!strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("load verification policy returned %v, want a schema error naming verification.test_timeout and containing %q", err, tc.wantError)
			}
		})
	}
}

func TestVerificationTestTimeoutUsesDeclaredBudgetForCandidateAndBase(t *testing.T) {
	const want = 17*time.Second + 500*time.Millisecond
	for _, tc := range []struct{ name, policy string }{
		{"scoped", `go_test: [go, test], test_timeout: 17.5s`},
		{"wildcard", `test_timeout: 17.5s`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, base := baseComparisonSharedFailure(t)
			if tc.name == "wildcard" {
				writeFile(t, filepath.Join(root, "go.mod"), "module "+baseComparisonModule+"\n\ngo 1.24.0\n// Run the full suite.\n")
			}
			writeFile(t, filepath.Join(root, ".weft", "process.yaml"), commandPolicyWorkflow+"verification: {"+tc.policy+"}\n")
			type launch struct {
				candidate bool
				budget    time.Duration
			}
			var launches []launch
			g := &BuildTestGate{testRunner: func(ctx context.Context, spec execproc.Spec) execproc.Result {
				launches = append(launches, launch{candidate: spec.Dir == root, budget: spec.Timeout})
				spec.TimeoutSource = func(time.Duration) <-chan struct{} { return nil }
				return execproc.Run(ctx, spec)
			}}
			got, err := g.Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
			if err != nil {
				t.Fatalf("Evaluate() error = %v", err)
			}
			requireSharedBaseComparison(t, got, base)
			wantLaunches := []launch{
				{candidate: true, budget: want},
				{candidate: false, budget: want},
			}
			if !slices.Equal(launches, wantLaunches) {
				t.Fatalf("test launches = %+v, want %+v", launches, wantLaunches)
			}
		})
	}
}

func TestVerificationTestTimeoutExceedingBudgetSuppliesNoEvidence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture test command requires a POSIX shell")
	}
	t.Setenv("GOWORK", "off")
	root, base := selectionRepo(t)
	writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst Changed = true\n")
	writeFile(t, filepath.Join(root, "slow-test"), "#!/bin/sh\nexec sleep 20\n")
	writeFile(t, filepath.Join(root, ".weft", "process.yaml"), commandPolicyWorkflow+"verification: {go_test: [./slow-test], test_timeout: 250ms}\n")
	got, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
	requireCandidateTestTimeoutWithoutEvidence(t, got, err, "./slow-test -timeout=225ms -count=1 -v ./changed")
}

func TestVerificationTestProcessUsesSpecTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture test command requires a POSIX shell")
	}
	const budget = 17 * time.Second
	t.Setenv("GOWORK", "off")
	root, base := selectionRepo(t)
	writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst Changed = true\n")
	writeFile(t, filepath.Join(root, "slow-test"), "#!/bin/sh\nprintf 'started\\n'\nexec sleep 20\n")
	writeFile(t, filepath.Join(root, ".weft", "process.yaml"), commandPolicyWorkflow+"verification: {go_test: [./slow-test], test_timeout: 17s}\n")

	g := &BuildTestGate{testRunner: func(ctx context.Context, spec execproc.Spec) execproc.Result {
		if spec.Timeout != budget || spec.TimeoutSource != nil {
			t.Fatalf("test process Spec.Timeout = %s, TimeoutSource set = %t, want %s with no explicit source", spec.Timeout, spec.TimeoutSource != nil, budget)
		}
		expired := make(timeoutOnOutput)
		spec.StdoutTee = expired
		spec.TimeoutSource = func(duration time.Duration) <-chan struct{} {
			if duration != budget {
				t.Fatalf("timeout source got %s, want %s", duration, budget)
			}
			return expired
		}
		result := execproc.Run(ctx, spec)
		if result.Class != execproc.Timeout || result.Stdout != "started\n" {
			t.Fatalf("fake test process did not start and time out: %+v", result)
		}
		return result
	}}
	got, err := g.Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
	requireCandidateTestTimeoutWithoutEvidence(t, got, err, "./slow-test -timeout=15.3s -count=1 -v ./changed")
}

type timeoutOnOutput chan struct{}

func (expired timeoutOnOutput) Write(p []byte) (int, error) {
	select {
	case <-expired:
	default:
		close(expired)
	}
	return len(p), nil
}

func requireCandidateTestTimeoutWithoutEvidence(t *testing.T, got Evaluation, err error, command string) {
	t.Helper()
	if err != nil || len(got.Findings) != 1 {
		t.Fatalf("Evaluate() = %+v, %v, want one timeout finding", got, err)
	}
	requireComparisonFinding(t, got.Findings[0], "INFO", "environment", "HUMAN_DECISION", command, "command timed out")
	if got.CheckSucceeded {
		t.Error("CheckSucceeded = true after the test command timed out")
	}
}

func TestPolicyBudgetAtLoad(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		value string
		want  []string
	}{
		{"test_timeout: 20m", nil},
		{"test_timeout: 21m", []string{"verification.test_timeout", "21m", "20m", "1h15m"}},
		{"test_timeout: 2562047h47m16.854775807s", []string{"2562047h", "20m"}},
		{"test_timeout: 999999999999999h", []string{"999999999999999h", "20m"}},
		{"commands: [" + strings.Repeat("[go],", 12) + "]", nil},
		{"commands: [" + strings.Repeat("[go],", 13) + "]", []string{"13", "12", "1h15m"}},
	} {
		writeFile(t, filepath.Join(root, workflowPolicyPath), commandPolicyWorkflow+"verification: {"+tc.value+"}\n")
		err := ValidateProjectBudget(root, 75*time.Minute)
		if tc.want == nil && err != nil {
			t.Errorf("%s: %v", tc.value, err)
		}
		for _, part := range tc.want {
			if err == nil || !strings.Contains(err.Error(), part) {
				t.Errorf("%s: %v missing %s", tc.value, err, part)
			}
		}
	}
	writeFile(t, filepath.Join(root, workflowPolicyPath), commandPolicyWorkflow+"verification: {test_timeout: 15m}\n")
	if err := ValidateProjectBudget(root, 63*time.Minute); err == nil || !strings.Contains(err.Error(), "15m") || !strings.Contains(err.Error(), "14m") {
		t.Fatalf("unhonourable plan: %v", err)
	}
}

func TestCommittedVerificationBudgetCannotFallBack(t *testing.T) {
	root, _ := selectionRepo(t)
	path := filepath.Join(root, workflowPolicyPath)
	writeFile(t, path, commandPolicyWorkflow+"verification: {test_timeout: 21m}\n")
	head := selectionCommit(t, root)
	writeFile(t, path, commandPolicyWorkflow+"verification: {test_timeout: 15m}\n")
	_, err := LoadBoundPolicy(t.Context(), root, head)
	if err == nil || !strings.Contains(err.Error(), "21m") || !strings.Contains(err.Error(), "20m") {
		t.Fatalf("committed policy fell back: %v", err)
	}
}
