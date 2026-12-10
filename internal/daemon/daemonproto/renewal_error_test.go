package daemonproto

import (
	"wefthq.dev/weft/core/plugin/daemonproto"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestRenewalTransientAdditiveWireRoundTrip(t *testing.T) {
	if daemonproto.CodeRenewalTransient != "RENEWAL_TRANSIENT" {
		t.Fatal("additive renewal code drifted")
	}
	binding := executor.LeaseBinding{ExecutionID: "execution", Lease: executor.LeaseRef{Token: "private-grant", Generation: "1"}}
	cause := errors.New("private SQL driver detail")
	original := &executor.RenewalTransientError{Binding: binding, Category: "store_busy", Phase: "authority_read", Err: cause}
	data, err := json.Marshal(daemonproto.RenewalTransientError(original))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), cause.Error()) || strings.Contains(original.Error(), binding.Lease.Token) {
		t.Fatal("transient diagnostic exposed private cause or bearer")
	}
	var wire transport.ProtocolError
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"execution_id", "task_id", "lease", "category", "phase"} {
		if _, ok := wire.Details[key]; !ok {
			t.Errorf("transient wire omitted pinned key %s", key)
		}
	}
	if len(wire.Details) != 5 {
		t.Errorf("taskless transient wire changed keys: %v", wire.Details)
	}
	decoded := daemonproto.DecodeRenewalError(executor.WithLeaseBinding(t.Context(), binding), &wire)
	if !executor.IsRenewalTransient(decoded, binding) || errors.Is(decoded, executor.ErrLeaseLost) {
		t.Fatalf("serialized transient lost taskless neutral contract: %v", decoded)
	}
}
func TestRenewalTransientWireRefusesUnusableEcho(t *testing.T) {
	binding := executor.LeaseBinding{ExecutionID: "execution", TaskID: "subject", Lease: executor.LeaseRef{Token: "private-grant", Generation: "1"}}
	for _, fault := range []string{"unbound", "execution", "subject", "generation", "category", "phase"} {
		t.Run(fault, func(t *testing.T) {
			ctx := executor.WithLeaseBinding(t.Context(), binding)
			wire := daemonproto.RenewalTransientError(&executor.RenewalTransientError{Binding: binding, Category: "store_busy", Phase: "authority_read"})
			switch fault {
			case "unbound":
				ctx = t.Context()
			case "execution":
				wire.Details["execution_id"] = "other"
			case "subject":
				wire.Details["task_id"] = "other"
			case "generation":
				wire.Details["lease"] = executor.LeaseRef{Token: binding.Lease.Token, Generation: "2"}
			case "category":
				wire.Details["category"] = "permission_denied"
			case "phase":
				wire.Details["phase"] = "terminal_write"
			}
			decoded := daemonproto.DecodeRenewalError(ctx, wire)
			if !errors.Is(decoded, executor.ErrLeaseLost) || executor.IsRenewalTransient(decoded, binding) {
				t.Fatalf("unusable transient echo authorized retry: %v", decoded)
			}
		})
	}
}

func TestRenewalTransientWirePreservesEquivalentRunTime(t *testing.T) {
	lease := executor.LeaseRef{Token: "private-grant", Generation: "1"}
	binding := executor.LeaseBinding{ExecutionID: "execution", TaskID: "subject", Lease: lease, Run: executor.RunBinding{RunID: "run", Attempt: 1, DispatchedAt: time.Now(), Placement: "pool", Lease: lease}}
	data, err := json.Marshal(daemonproto.RenewalTransientError(&executor.RenewalTransientError{Binding: binding, Category: "store_busy", Phase: "authority_read"}))
	if err != nil {
		t.Fatal(err)
	}
	var wire transport.ProtocolError
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	decoded := daemonproto.DecodeRenewalError(executor.WithLeaseBinding(t.Context(), binding), &wire)
	var transient *executor.RenewalTransientError
	if !errors.As(decoded, &transient) || errors.Is(decoded, executor.ErrLeaseLost) {
		t.Fatalf("equivalent serialized run time became unusable lease loss: %v", decoded)
	}
}

func TestRenewalTransientWireTypedNilProtocol(t *testing.T) {
	var absent *transport.ProtocolError
	err := fmt.Errorf("wrapped absent protocol: %w", absent)
	decoded := daemonproto.DecodeRenewalError(t.Context(), err)
	var transient executor.RenewalTransientFacts
	if decoded != err || errors.As(decoded, &transient) {
		t.Fatalf("typed-nil protocol changed meaning or acquired retry semantics: %T", decoded)
	}
}

func TestRenewalTransientEncoderRejectsNilAttempt(t *testing.T) {
	var absent *executor.RenewalTransientError
	for _, test := range []struct {
		name    string
		attempt executor.RenewalTransientFacts
	}{
		{"nil_interface", nil}, {"typed_nil", absent},
	} {
		t.Run(test.name, func(t *testing.T) {
			wire := daemonproto.RenewalTransientError(test.attempt)
			if wire == nil || wire.Code != daemonproto.CodeInvalidParams || wire.Code == daemonproto.CodeRenewalTransient {
				t.Fatalf("absent attempt became retryable or lost refusal: %v", wire)
			}
		})
	}
}

func TestNilRenewalErrorsDecodeWithoutAuthorityFacts(t *testing.T) {
	var loss *executor.LeaseLostError
	var transient *executor.RenewalTransientError
	binding := executor.LeaseBinding{ExecutionID: "execution", Lease: executor.LeaseRef{Token: "grant", Generation: "1"}}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	for name, value := range map[string]error{"loss": loss, "transient": transient} {
		for decoderName, decode := range map[string]func(context.Context, error) error{"renewal": daemonproto.DecodeRenewalError, "loss": daemonproto.DecodeLeaseLossError} {
			t.Run(name+"/"+decoderName, func(t *testing.T) {
				defer func() {
					if panicValue := recover(); panicValue != nil {
						t.Errorf("nil decoding/classification panicked: %v", panicValue)
					}
				}()
				original := fmt.Errorf("absent error: %w", value)
				decoded := decode(ctx, original)
				if decoded != original || errors.Is(decoded, executor.ErrLeaseLost) || executor.IsRenewalTransient(decoded, executor.LeaseBinding{}) {
					t.Error("nil error acquired authority classification or changed unrecognised result")
				}
			})
		}
	}
}
