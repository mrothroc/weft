package daemonproto

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestLeaseLossWireObservationTime(t *testing.T) {
	binding := executor.LeaseBinding{TaskID: "task", ExecutionID: "run", Lease: executor.LeaseRef{Token: "token"}}
	ctx := executor.WithLeaseBinding(context.Background(), binding)
	timestamp := time.Now().Add(-time.Hour).UTC()
	loss := executor.LeaseLoss{TaskID: binding.TaskID, ExecutionID: binding.ExecutionID, Lease: binding.Lease, Reason: executor.LeaseLossExpired, ObservedAt: timestamp}
	for _, kind := range []string{"timestamp", "missing", "unusable", "legacy"} {
		t.Run(kind, func(t *testing.T) {
			wire := LeaseLossError(loss)
			switch kind {
			case "missing":
				delete(wire.Details, "observed_at")
			case "unusable":
				wire.Details["reason"] = "unknown"
			case "legacy":
				wire = &transport.ProtocolError{Code: CodeLeaseExpired}
			}
			err := DecodeLeaseLossError(ctx, wire)
			var got *executor.LeaseLostError
			if !errors.As(err, &got) || got.Loss.ObservedAt.IsZero() {
				t.Fatalf("wire loss has no observation time: %v", err)
			}
			if kind == "timestamp" && !got.Loss.ObservedAt.Equal(timestamp) {
				t.Fatal("wire observation timestamp was not preserved")
			}
		})
	}
}

func TestDecodeLeaseLossMappedIdentityAndWrappers(t *testing.T) {
	binding := executor.LeaseBinding{ExecutionID: "run", TaskID: "task", Lease: executor.LeaseRef{Token: "token"}}
	ctx := executor.WithLeaseBinding(context.Background(), binding)
	mapped := DecodeLeaseLossError(ctx, LeaseLossError(executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: binding.Lease, Reason: executor.LeaseLossOwnerMismatch}))
	if got := DecodeLeaseLossError(ctx, mapped); got != mapped {
		t.Fatalf("matching mapped loss was nested: got=%v original=%v", got, mapped)
	}
	wrapped := fmt.Errorf("route: %w", mapped)
	if got := DecodeLeaseLossError(ctx, wrapped); got != wrapped {
		t.Fatal("decoder lost original error wrapper")
	}
	other := binding
	other.ExecutionID = "replacement"
	got := DecodeLeaseLossError(executor.WithLeaseBinding(context.Background(), other), mapped)
	var lost *executor.LeaseLostError
	if !errors.As(got, &lost) || lost.Loss.ExecutionID != other.ExecutionID || lost.Loss.Reason != executor.LeaseLossRenewalUnavailable {
		t.Fatalf("mapped loss bypassed identity validation: %v", got)
	}
}

func TestDecodeLeaseLossTypedNilMatches(t *testing.T) {
	var protocol *transport.ProtocolError
	var mapped *executor.LeaseLostError
	for _, test := range []struct {
		name  string
		cause error
	}{
		{"protocol", protocol}, {"mapped", mapped},
	} {
		for _, bound := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/bound=%t", test.name, bound), func(t *testing.T) {
				defer func() {
					if panicValue := recover(); panicValue != nil {
						t.Errorf("typed-nil match panicked: %v", panicValue)
					}
				}()
				ctx := t.Context()
				if bound {
					ctx = executor.WithLeaseBinding(ctx, executor.LeaseBinding{ExecutionID: "execution", Lease: executor.LeaseRef{Token: "grant", Generation: "1"}})
				}
				original := fmt.Errorf("wrapped missing loss facts: %w", test.cause)
				if decoded := DecodeLeaseLossError(ctx, original); decoded != original {
					t.Fatalf("typed-nil match changed unrecognised error: %T", decoded)
				}
			})
		}
	}
}

func TestDecodeLeaseLossNilMatchPreservesLegacyFallback(t *testing.T) {
	var mapped *executor.LeaseLostError
	binding := executor.LeaseBinding{ExecutionID: "execution", Lease: executor.LeaseRef{Token: "grant", Generation: "1"}}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	original := errors.Join(fmt.Errorf("absent mapped facts: %w", mapped), executor.ErrLeaseExpired)
	decoded := DecodeLeaseLossError(ctx, original)
	var loss *executor.LeaseLostError
	if !errors.As(decoded, &loss) || loss == nil || loss.Loss.Reason != executor.LeaseLossExpired {
		t.Fatalf("absent mapped facts prevented existing expiry fallback: %T", decoded)
	}
}
