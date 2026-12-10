package executor

import (
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestLeaseErrorsNilReceivers(t *testing.T) {
	var lost *LeaseLostError
	var transient *RenewalTransientError
	other := errors.New("unrelated error")
	for _, test := range []struct {
		name  string
		value error
		text  string
	}{
		{"lost", lost, "lease loss error (nil)"}, {"transient", transient, "renewal transient error (nil)"},
	} {
		for _, operation := range []string{"is", "as", "error"} {
			t.Run(test.name+"/"+operation, func(t *testing.T) {
				defer func() {
					if panicValue := recover(); panicValue != nil {
						t.Errorf("nil receiver %s panicked: %v", operation, panicValue)
					}
				}()
				switch operation {
				case "is":
					if errors.Is(fmt.Errorf("x: %w", test.value), other) {
						t.Error("nil receiver matched unrelated error")
					}
				case "as":
					var protocol *transport.ProtocolError
					if errors.As(fmt.Errorf("x: %w", test.value), &protocol) {
						t.Error("nil receiver supplied protocol facts")
					}
				case "error":
					if got := test.value.Error(); got != test.text {
						t.Errorf("nil diagnostic=%q want %q", got, test.text)
					}
				}
			})
		}
	}
}

func TestLeaseErrorsNonNilBehaviorPreserved(t *testing.T) {
	cause := errors.New("provider cause")
	lost := &LeaseLostError{Loss: LeaseLoss{ExecutionID: "execution", TaskID: "subject", Reason: LeaseLossExpired}, Err: cause}
	transient := &RenewalTransientError{Category: "store_busy", Phase: "authority_read", Err: cause}
	if lost.Error() != "lease lost: expired (execution execution, task subject)" || lost.Unwrap() != cause || !lost.Is(ErrLeaseLost) || lost.Is(cause) {
		t.Error("non-nil loss behavior changed")
	}
	if transient.Error() != "renewal attempt transient: store_busy (authority_read)" || transient.Unwrap() != cause {
		t.Error("non-nil transient behavior changed")
	}
	for _, wrapped := range []error{fmt.Errorf("x: %w", lost), fmt.Errorf("x: %w", transient)} {
		if !errors.Is(wrapped, cause) {
			t.Error("non-nil cause was lost")
		}
	}
}
