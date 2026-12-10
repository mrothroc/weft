package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestLeaseLossContractAndSanitizedError(t *testing.T) {
	ref := LeaseRef{Token: "bearer-secret", Generation: "opaque"}
	wire, err := json.Marshal(ref)
	if err != nil {
		t.Fatal(err)
	}
	if string(wire) != `{"lease_token":"bearer-secret","lease_generation":"opaque"}` {
		t.Fatalf("frozen LeaseRef changed: %s", wire)
	}
	cause := errors.New("provider leaked bearer-secret")
	lost := &LeaseLostError{Loss: LeaseLoss{ExecutionID: "run", TaskID: "item", Lease: ref, Reason: LeaseLossOwnerMismatch}, Err: cause}
	if !errors.Is(lost, ErrLeaseLost) || !errors.Is(lost, cause) {
		t.Fatal("lease loss lost classification/cause")
	}
	if strings.Contains(lost.Error(), ref.Token) {
		t.Fatal("lease error leaked bearer token")
	}
	binding := LeaseBinding{ExecutionID: "run", TaskID: "item", Lease: ref}
	ctx := WithLeaseBinding(context.Background(), binding)
	got, ok := LeaseBindingFromContext(context.WithoutCancel(ctx))
	if !ok || !got.Equal(binding) {
		t.Fatal("execution binding did not survive detached context")
	}
	if _, ok := LeaseBindingFromContext(context.Background()); ok {
		t.Fatal("missing identity was treated as bound")
	}
}

func TestLeaseLossBypassesProgressFallback(t *testing.T) {
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossOwnerMismatch}}
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(lost)
	source := &MockTaskSource{FailFn: func(context.Context, string, string) error {
		t.Error("lease loss submitted a fallback Fail")
		return nil
	}}
	// A progress classification can wrap a typed ownership refusal. Loss must
	// outrank that marker, even after an adapter has already normalized it.
	wrapped := &ProgressReportError{Outcome: ProgressReportRefused, Err: lost}
	got := NormalizeProgressReportError(ctx, wrapped)
	if !errors.Is(got, ErrLeaseLost) {
		t.Fatalf("normalization erased lease loss: %v", got)
	}
	var progress *ProgressReportError
	if errors.As(got, &progress) {
		t.Error("lease loss stayed classified as ordinary progress refusal")
	}
	if got = FailProgressReport(ctx, source, "token", "item", wrapped); !errors.Is(got, ErrLeaseLost) {
		t.Fatalf("fallback erased lease loss: %v", got)
	}
	for name, report := range map[string]func() error{
		"progress": func() error { return ReportProgress(ctx, source, "token", 10, "working") },
		"state":    func() error { return ReportWorkflowState(ctx, source, "token", "", "run") },
	} {
		if got := report(); !errors.Is(got, ErrLeaseLost) {
			t.Errorf("%s erased cancellation cause: %v", name, got)
		}
	}
}

func TestLeaseLossProgressPreservesRacingTerminalRefusal(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}})
	refusal := &TerminalReportError{Report: TerminalReportFail, Err: context.Canceled}
	audit := &GateEvaluationRecoveryError{Err: context.Canceled}
	for _, original := range []error{refusal, audit} {
		for _, normalize := range []func(context.Context, error) error{
			NormalizeProgressReportError,
			func(ctx context.Context, err error) error { return FailProgressReport(ctx, nil, "token", "item", err) },
		} {
			if got := normalize(ctx, original); got != original {
				t.Errorf("racing loss replaced existing report/recovery outcome: %v", got)
			}
		}
	}
}

type capturedLossGuard struct{ err error }

func (g capturedLossGuard) LossError() error { return g.err }
func TestDetachedCapturedLossBypassesProgressFallback(t *testing.T) {
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossOwnerMismatch}}
	ctx := context.WithoutCancel(WithLeaseLossGuard(context.Background(), capturedLossGuard{lost}))
	source := &MockTaskSource{FailFn: func(context.Context, string, string) error {
		t.Error("detached lost execution submitted fallback Fail")
		return nil
	}}
	progress := &ProgressReportError{Outcome: ProgressReportRefused, Err: errors.New("independent progress refusal")}
	err := FailProgressReport(ctx, source, "token", "task", progress)
	if !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("detached context lost captured revocation: %v", err)
	}
}

func TestLeaseLossCauseSurvivesHealthyGuard(t *testing.T) {
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
	ctx, cancel := context.WithCancelCause(WithLeaseLossGuard(context.Background(), capturedLossGuard{}))
	cancel(lost)
	if got := LeaseLossFromContext(ctx); got != lost {
		t.Fatalf("healthy guard hid cancellation loss: %v", got)
	}
}
func TestFailProgressReportUnwrapsLeaseLoss(t *testing.T) {
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossOwnerMismatch}}
	err := FailProgressReport(context.Background(), &MockTaskSource{}, "token", "task", &ProgressReportError{Outcome: ProgressReportRefused, Err: lost})
	if err != lost {
		t.Fatalf("progress wrapper obscured lease loss: %T %v", err, err)
	}
}

func TestNilLeaseLostErrorUnwrapHasNoCause(t *testing.T) {
	var absent *LeaseLostError
	if cause := absent.Unwrap(); cause != nil {
		t.Fatalf("nil loss contains a cause: %v", cause)
	}
}
