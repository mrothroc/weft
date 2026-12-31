package dispatch

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestAdhocRefusalCatalog(t *testing.T) {
	for _, kind := range []string{
		"adhoc_reference_bootstrap_required", "adhoc_reference_journal_rollback",
		"adhoc_reference_recovery_required", "adhoc_reference_legacy_recovery_required",
		"adhoc_reference_scope_mismatch", "adhoc_reference_provider_unavailable",
		"adhoc_reference_required", "adhoc_reference_invalid", "adhoc_reference_issuer_untrusted",
		"adhoc_reference_cross_lease", "adhoc_reference_expired", "adhoc_reference_stale",
		"adhoc_reference_reused", "adhoc_reference_cancelled", "adhoc_reference_receipt_missing",
		"adhoc_issuer_authority_absent", "adhoc_issuer_authority_unsafe",
	} {
		t.Run(kind, func(t *testing.T) {
			d := DiagnoseAdhoc(DispatchOutcome{}, daemonproto.AdhocReferenceFailure(kind))
			if d.ErrorKind != kind || d.Cause == "" || d.NextStep == "" || d.Cause == guidance["adhoc_dispatch_provider_refused"].Cause {
				t.Fatalf("missing dedicated remedy: %+v", d)
			}
			if kind == "adhoc_issuer_authority_absent" || kind == "adhoc_issuer_authority_unsafe" {
				row, ok := guidance[kind]
				if !ok {
					t.Fatalf("authority kind %s has no dedicated guidance row", kind)
				}
				if d.Cause != row.Cause || d.NextStep != row.NextStep {
					t.Fatalf("authority kind %s did not use its dedicated remedy: %+v", kind, d)
				}
				if !strings.Contains(d.NextStep, "WEFT_ADHOC_AUTHORITY_ROOT") {
					t.Fatalf("authority kind %s remedy does not name WEFT_ADHOC_AUTHORITY_ROOT: %q", kind, d.NextStep)
				}
			}
		})
	}
}

// TestExecutionTimeoutDiagnosticNamesRetainedWork: a run stopped at its
// execution_timeout gets its own remedy. With a commit on the result branch the
// next step names that ref and head commit; with none it says nothing was kept.
func TestExecutionTimeoutDiagnosticNamesRetainedWork(t *testing.T) {
	observed := &worker.RunObservation{}
	timeout := &executor.ExecutionTimeoutError{Timeout: 30 * time.Minute}
	committed := DispatchOutcome{Observation: observed, Result: &ResultReference{Kind: "git_branch", RefName: "refs/heads/weft/lease/abc", BaseCommit: "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0", HeadCommit: "c0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ff"}}
	d := DiagnoseAdhoc(committed, timeout)
	if d == nil || d.ReasonCode != executor.ExecutionTimeoutReason || d.Cause == guidance["adhoc_dispatch_run_failed"].Cause {
		t.Fatalf("timeout lacks a dedicated remedy: %+v", d)
	}
	for _, want := range []string{"refs/heads/weft/lease/abc", "c0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ff", "30m0s", "execution_timeout"} {
		if !strings.Contains(d.NextStep, want) {
			t.Errorf("committed next step %q lacks %q", d.NextStep, want)
		}
	}
	unchanged := committed
	unchanged.Result = &ResultReference{Kind: "git_branch", RefName: "refs/heads/weft/lease/abc", BaseCommit: "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0", HeadCommit: "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"}
	d = DiagnoseAdhoc(unchanged, timeout)
	if d == nil || strings.Contains(d.NextStep, "c0ffee") || !strings.Contains(d.NextStep, "no commit") || !strings.Contains(d.NextStep, "execution_timeout") {
		t.Fatalf("uncommitted next step: %+v", d)
	}
}

// TestEffectRootMismatchDiagnosticNamesRootsAndRemedy pins that dispatch keeps
// the typed runtime-root mismatch and replaces the generic preparation advice
// with both physical effect roots and the pinned runtime root.
func TestEffectRootMismatchDiagnosticNamesRootsAndRemedy(t *testing.T) {
	err := &adhoclease.EffectRootMismatchError{
		Pinned:  "/private/runtime-a/adhoc-effect-locks",
		Current: "/private/runtime-b/adhoc-effect-locks",
	}
	d := DiagnoseAdhoc(DispatchOutcome{Placement: "adhoc"}, err)
	if d.ErrorKind != adhoclease.ErrorKindEffectRootMismatch {
		t.Fatalf("error kind = %q", d.ErrorKind)
	}
	if d.NextStep == guidance["adhoc_dispatch_prepare_failed"].NextStep {
		t.Fatalf("kept generic next step: %q", d.NextStep)
	}
	for _, want := range []string{
		"/private/runtime-a/adhoc-effect-locks",
		"/private/runtime-b/adhoc-effect-locks",
		"/private/runtime-a",
		"WEFT_RUNTIME_DIR",
	} {
		if !strings.Contains(d.Cause+" "+d.NextStep+" "+d.Message, want) {
			t.Errorf("diagnostic %+v does not name %q", d, want)
		}
	}
}

func TestGateRetryTimeout(t *testing.T) {
	const maxTime = time.Duration(math.MaxInt64)
	for _, tc := range []struct{ effective, want time.Duration }{
		{time.Hour, 62 * time.Minute},
		{time.Hour - time.Nanosecond, 61 * time.Minute},
		{maxTime - time.Minute - time.Second, maxTime},
		{maxTime, 0},
	} {
		b := &executor.GateRunBudgetError{Effective: tc.effective, Required: 2 * time.Minute, Remaining: time.Minute}
		if got := gateRetryTimeout(b); got != tc.want {
			t.Errorf("effective=%s got=%s want=%s", tc.effective, got, tc.want)
		}
	}
}

func TestGenuinePreparationFailureStaysPrepareFailed(t *testing.T) {
	err := errors.New("prepare dispatch workspace: source root unavailable")
	d := DiagnoseAdhoc(DispatchOutcome{Placement: "adhoc", TaskID: "item"}, err)
	if d == nil || d.ErrorKind != "adhoc_dispatch_prepare_failed" {
		t.Fatalf("genuine preparation failure diagnostic = %+v", d)
	}
	if d.Cause != guidance["adhoc_dispatch_prepare_failed"].Cause || d.NextStep != guidance["adhoc_dispatch_prepare_failed"].NextStep {
		t.Fatalf("genuine preparation failure changed generic guidance: %+v", d)
	}
	if d.Message != err.Error() {
		t.Fatalf("genuine preparation failure lost its message: %+v", d)
	}
}
