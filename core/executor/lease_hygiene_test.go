package executor

import (
	"context"
	"errors"
	"testing"
)

func TestLeaseHelpersMissingContext(t *testing.T) {
	t.Run("binding", func(t *testing.T) {
		//nolint:staticcheck // SA1012: deliberately probe the nil-context boundary.
		if got, ok := LeaseBindingFromContext(nil); ok || !got.Equal(LeaseBinding{}) {
			t.Fatalf("nil context fabricated binding: %+v %v", got, ok)
		}
	})
	t.Run("loss", func(t *testing.T) {
		//nolint:staticcheck // SA1012: deliberately probe the nil-context boundary.
		if got := LeaseLossFromContext(nil); got != nil {
			t.Fatalf("nil context fabricated loss: %v", got)
		}
	})
	binding := LeaseBinding{ExecutionID: "execution", TaskID: "task", Lease: LeaseRef{Token: "opaque"}}
	if got, ok := LeaseBindingFromContext(WithLeaseBinding(context.Background(), binding)); !ok || !got.Equal(binding) {
		t.Fatal("real binding lost")
	}
	loss := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(loss)
	if !errors.Is(LeaseLossFromContext(ctx), ErrLeaseLost) {
		t.Fatal("real loss ignored")
	}
}
func TestTerminalReportFailureNil(t *testing.T) {
	for _, kind := range []TerminalReportKind{TerminalReportComplete, TerminalReportFail, TerminalReportEscalate} {
		if got := TerminalReportFailure(kind, nil); got != nil {
			t.Errorf("nil report error fabricated refusal for %s: %v", kind, got)
		}
	}
	cause := errors.New("transport unavailable")
	first := TerminalReportFailure(TerminalReportFail, cause)
	if got := TerminalReportFailure(TerminalReportFail, first); got != first || !errors.Is(got, cause) {
		t.Fatal("terminal wrapper identity changed")
	}
}
