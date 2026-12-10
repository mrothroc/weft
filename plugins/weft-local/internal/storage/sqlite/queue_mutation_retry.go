package sqlite

import (
	"context"
	"reflect"

	"wefthq.dev/weft/core/executor"
)

type mutationAttemptKey struct{}

// MutationAttempt records one provider transaction on its calling goroutine.
// It observes existing ownership; it never settles a transaction itself.
type MutationAttempt struct {
	begins          int
	begun           bool
	commitEntered   bool
	rollbackSeen    bool
	rollbackErr     error
	callbackEntered bool
	cause           error
	fenceCause      error
	fenceRefused    bool
}

// WithMutationAttempt opts one execution mutation into transaction observation.
// This provider-internal context carries no wire or domain contract.
func WithMutationAttempt(ctx context.Context) (context.Context, *MutationAttempt) {
	attempt := &MutationAttempt{}
	return context.WithValue(ctx, mutationAttemptKey{}, attempt), attempt
}

func mutationAttemptFromContext(ctx context.Context) *MutationAttempt {
	attempt, _ := ctx.Value(mutationAttemptKey{}).(*MutationAttempt)
	return attempt
}

// EnterCallback distinguishes reservation failure from an entered effect.
func (a *MutationAttempt) EnterCallback() { a.callbackEntered = true }

// Cause returns raw store evidence before synthetic lease-refusal encoding.
func (a *MutationAttempt) Cause() error {
	if a.fenceCause != nil {
		return a.fenceCause
	}
	return a.cause
}

// Replayable requires a proven pre-COMMIT failure and no committed effect.
// The caller supplies causal leaves after separating its own wire envelope.
func (a *MutationAttempt) Replayable(ctx context.Context, replayBody bool, cause error) bool {
	if a == nil || ctx.Err() != nil || a.begins != 1 || a.commitEntered || a.fenceRefused {
		return false
	}
	if a.callbackEntered && !replayBody || !MutationBusyCause(cause) {
		return false
	}
	if !a.begun {
		return a.cause != nil
	}
	// ErrTxDone is not proof of rollback completion. In particular, the
	// cancellation owner may still be inside its background driver call.
	return a.rollbackSeen && a.rollbackErr == nil
}

// MutationBusyCause accepts only the two retryable numeric codes throughout
// the retained cause tree. Unknown, nil and permanent siblings veto replay.
func MutationBusyCause(err error) bool {
	return mutationBusyCause(err, 0)
}

func mutationBusyCause(err error, depth int) bool {
	if err == nil || depth > 64 {
		return false
	}
	value := reflect.ValueOf(err)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		if value.IsNil() {
			return false
		}
	}
	if err == context.Canceled || err == context.DeadlineExceeded {
		return false
	}
	if _, lost := err.(*executor.LeaseLostError); lost {
		return false
	}
	coded, hasCode := err.(interface{ Code() int })
	if hasCode && coded.Code() != 5 && coded.Code() != 261 {
		return false
	}
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		children := e.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !mutationBusyCause(child, depth+1) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return mutationBusyCause(e.Unwrap(), depth+1)
	default:
		return hasCode
	}
}
