package runtimegates

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreGate "wefthq.dev/weft/core/gate"
	internalreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/review"
)

func TestVerificationFallbackEvaluationEvidence(t *testing.T) {
	for _, failedBuild := range []bool{true, false} {
		name, failure := "advisory_test_failure", "test"
		if failedBuild {
			name, failure = "advisory_build_failure", "build"
		}
		t.Run(name, func(t *testing.T) {
			root, bin := t.TempDir(), t.TempDir()
			t.Setenv("PATH", bin)
			if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module fixture\n"), 0600); err != nil {
				t.Fatal(err)
			}
			fake := "#!/bin/sh\nif [ \"$1\" = " + failure + " ]; then\n" +
				" printf '%s\\n' '=== RUN   TestFixture' ' fixture_test.go:1: network is unreachable' '--- FAIL: TestFixture (0.00s)' >&2\n exit 1\nfi\n"
			if err := os.WriteFile(filepath.Join(bin, "go"), []byte(fake), 0700); err != nil {
				t.Fatal(err)
			}
			runner := NewVerificationGateRunner(root)
			local, err := runner.RunLocal(t.Context(), "verification", coreGate.StageOutput{})
			if err != nil || !local.Passed {
				t.Fatalf("advisory outcome should still approve: %+v, %v", local, err)
			}
			neutral, handled, err := runner.AsLocalGateFunc()(t.Context(), "verification", nil)
			if err != nil || !handled || !neutral.Passed {
				t.Fatalf("neutral advisory verdict should still approve: %+v, %v", neutral, err)
			}
			// KB fd12fc07: inability to evaluate is not a PASS. Verification judges
			// build plus tests, so a test phase that ran and did not finish clean
			// supplies no evidence even after a green build. This corrects #84,
			// whose arm let an ad hoc run whose tests timed out at 5m42s complete.
			assertEvaluationSkipped(t, local, true)
			assertEvaluationSkipped(t, neutral, true)
		})
	}
}

func TestVerificationGateRunner_AsLocalGateFunc_DelegatesOnVerificationName(t *testing.T) {
	runner := NewVerificationGateRunner(t.TempDir())

	result, handled, err := runner.AsLocalGateFunc()(context.Background(), "verification", nil)
	if err != nil {
		t.Fatalf("AsLocalGateFunc: %v", err)
	}
	if !handled {
		t.Fatal("handled = false, want true")
	}
	if result == nil {
		t.Fatal("result = nil, want non-nil")
	}
	// AsLocalGateFunc returns *coreresult.Result; the
	// neutral envelope's GateName carries the gate identity.
	if result.GateName != "verification" {
		t.Fatalf("GateName = %q, want %q", result.GateName, "verification")
	}
}

func TestVerificationGateRunner_AsLocalGateFunc_FallsThroughOnOtherName(t *testing.T) {
	runner := NewVerificationGateRunner(t.TempDir())

	result, handled, err := runner.AsLocalGateFunc()(context.Background(), "code", nil)
	if err != nil {
		t.Fatalf("AsLocalGateFunc: %v", err)
	}
	if handled {
		t.Fatal("handled = true, want false")
	}
	if result != nil {
		t.Fatalf("result = %#v, want nil", result)
	}
}

func TestVerificationGateRunner_RunLocal_ReturnsGateResult(t *testing.T) {
	runner := NewVerificationGateRunner(t.TempDir())

	result, err := runner.RunLocal(context.Background(), "verification", coreGate.StageOutput{})
	if err != nil {
		t.Fatalf("RunLocal: %v", err)
	}
	if result == nil {
		t.Fatal("result = nil, want non-nil")
	}
	if result.GateName != "verification" {
		t.Fatalf("GateName = %q, want %q", result.GateName, "verification")
	}
	neutral, handled, err := runner.AsLocalGateFunc()(t.Context(), "verification", nil)
	if err != nil || !handled || neutral == nil || result.Reason == "" || result.Reason != neutral.Reason {
		t.Fatalf("local and neutral verdicts disagree: %+v, %+v, %v", result, neutral, err)
	}
}

// TestConvertFindings_PreservesActionClass is the regression for a
// prior code-review finding: convertFindings used to drop
// ActionClass during the internal-review -> plugin-review conversion,
// so downstream KB-lookup + escalation routing
// (workflow.Provider.Partition,
// gate_runner.resolveKnowledgeBackedFindings) never saw what the gate
// emitted.
func TestConvertFindings_PreservesActionClass(t *testing.T) {
	t.Parallel()

	in := []internalreview.Finding{
		{Severity: "CRITICAL", Category: "correctness", Message: "real bug", ActionClass: "AUTO_FIX"},
		{Severity: "INFO", Category: "environment", Message: "sandbox failure", ActionClass: "AUTO_FIX"},
		{Severity: "MEDIUM", Category: "style", Message: "stylistic note"}, // ActionClass empty intentionally
	}
	out := convertFindings(in)
	if len(out) != len(in) {
		t.Fatalf("convertFindings length = %d, want %d", len(out), len(in))
	}
	for i, got := range out {
		want := in[i]
		if got.Severity != want.Severity || got.Category != want.Category || got.Message != want.Message {
			t.Errorf("convertFindings[%d] severity/category/message mismatch: got %+v, want %+v", i, got, want)
		}
		if got.ActionClass != want.ActionClass {
			t.Errorf("convertFindings[%d] ActionClass = %q, want %q", i, got.ActionClass, want.ActionClass)
		}
	}
}

// TestConvertFindings_NilInput returns a nil slice for nil/empty
// input, preserving the pre-fix behavior of leaving ReviewResult.Findings
// nil when no findings exist.
func TestConvertFindings_NilInput(t *testing.T) {
	t.Parallel()

	if got := convertFindings(nil); got != nil {
		t.Errorf("convertFindings(nil) = %v, want nil", got)
	}
	if got := convertFindings([]internalreview.Finding{}); got != nil {
		t.Errorf("convertFindings(empty) = %v, want nil", got)
	}
}

// TestVerificationOutcome_RespectsSeverity is the regression for an
// earlier out-of-scope finding: the verification runner previously
// treated ANY non-empty findings
// slice as "needs revision" / "not passed", so INFO env-classification
// findings (sandbox / network failures the BuildTestGate emits as INFO)
// blocked workflow advance just as hard as CRITICAL real bugs.
//
// After the fix, the runner respects severity: findings that are ALL
// INFO produce an APPROVED disposition (gate passes); the first
// CRITICAL/HIGH/MEDIUM/LOW finding flips disposition to NEEDS_REVISION.
func TestVerificationOutcome_RespectsSeverity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		findings        []internalreview.Finding
		wantDisposition string
		wantPassed      bool
		wantSummary     string
	}{
		{
			name:            "no_findings_approved",
			findings:        nil,
			wantDisposition: review.DispositionApproved,
			wantPassed:      true,
			wantSummary:     "Build and tests passed",
		},
		{
			name: "info_only_approved",
			findings: []internalreview.Finding{
				{Severity: "INFO", Category: "environment", Message: "sandbox net failure (non-blocking)"},
			},
			wantDisposition: review.DispositionApproved,
			wantPassed:      true,
			wantSummary:     "Build and tests passed (with INFO-only environment notes)",
		},
		{
			name: "multiple_info_only_still_approved",
			findings: []internalreview.Finding{
				{Severity: "INFO", Category: "environment", Message: "noise 1"},
				{Severity: "INFO", Category: "environment", Message: "noise 2"},
			},
			wantDisposition: review.DispositionApproved,
			wantPassed:      true,
			wantSummary:     "Build and tests passed (with INFO-only environment notes)",
		},
		{
			name: "critical_blocks",
			findings: []internalreview.Finding{
				{Severity: "CRITICAL", Category: "correctness", Message: "real test failure"},
			},
			wantDisposition: review.DispositionNeedsRevision,
			wantPassed:      false,
			wantSummary:     "Build or tests failed",
		},
		{
			name: "mixed_info_and_critical_blocks",
			findings: []internalreview.Finding{
				{Severity: "INFO", Category: "environment", Message: "sandbox net failure"},
				{Severity: "CRITICAL", Category: "correctness", Message: "real bug"},
			},
			wantDisposition: review.DispositionNeedsRevision,
			wantPassed:      false,
			wantSummary:     "Build or tests failed",
		},
		{
			name: "high_blocks",
			findings: []internalreview.Finding{
				{Severity: "HIGH", Category: "correctness", Message: "regression"},
			},
			wantDisposition: review.DispositionNeedsRevision,
			wantPassed:      false,
			wantSummary:     "Build or tests failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			disposition, summary, passed := verificationOutcome(tt.findings)
			if disposition != tt.wantDisposition {
				t.Errorf("disposition = %q, want %q", disposition, tt.wantDisposition)
			}
			if passed != tt.wantPassed {
				t.Errorf("passed = %v, want %v", passed, tt.wantPassed)
			}
			if summary != tt.wantSummary {
				t.Errorf("summary = %q, want %q", summary, tt.wantSummary)
			}
		})
	}
}

func TestPrefixRuntimeIdentity(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{"go.mod": "module fixture\n", ".weft/process.yaml": `process: {name: fixture}
initial: work
states: [{name: work}, {name: done, terminal: true, terminal_kind: success}]
transitions: [{from: work, to: [done]}]
verification: {go_test: [go, test], environment: {required: [GOCACHE]}}
`} {
		if err := os.WriteFile(filepath.Join(root, file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("GOCACHE", "cache-sentinel")
	runner := NewVerificationGateRunner(root)
	for _, fail := range []bool{false, true} {
		body := "#!/bin/sh\nexit 0\n"
		if fail {
			body = "#!/bin/sh\necho \"$GOCACHE\" >&2\nexit 2\n"
		}
		if err := os.WriteFile(filepath.Join(bin, "go"), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		local, err := runner.RunLocal(t.Context(), "verification", coreGate.StageOutput{})
		if err != nil {
			t.Fatal(err)
		}
		neutral, handled, err := runner.AsLocalGateFunc()(t.Context(), "verification", nil)
		if err != nil || !handled || local.Passed == fail || neutral.Passed != local.Passed || neutral.Reason != local.Reason || len(local.Evidence)+len(neutral.Evidence) != 0 || strings.Contains(local.Reason, "cache-sentinel") || (!fail && !strings.Contains(local.Reason, "tested")) {
			t.Fatalf("runtime verdict %+v %+v %v", local, neutral, err)
		}
		want := ""
		if fail {
			want = "build failed"
		}
		if local.Diagnostic != want || neutral.Diagnostic != want {
			t.Errorf("qualified diagnostics local=%q neutral=%q, want %q", local.Diagnostic, neutral.Diagnostic, want)
		}
	}
}
