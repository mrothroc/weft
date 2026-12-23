package sqlite

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
)

type typedNilCodeError struct{ code int }

func (e *typedNilCodeError) Error() string { return "typed-nil coded error" }
func (e *typedNilCodeError) Code() int     { return e.code }

type queueTypedNilErrorChain struct{ err error }

func (e queueTypedNilErrorChain) Error() string { return "typed-nil error chain" }
func (e queueTypedNilErrorChain) Unwrap() error { return e.err }

func TestWeftLocalErrorsAsTypedNilIsNoMatch(t *testing.T) {
	t.Parallel()
	injected := queueTypedNilErrorChain{err: (*typedNilCodeError)(nil)}
	cases := []struct {
		name string
		run  func(*testing.T)
	}{
		{
			name: "renewal_store_category",
			run: func(t *testing.T) {
				if got := RenewalStoreCategory(injected); got != "" {
					t.Fatalf("typed-nil code classified as %q", got)
				}
			},
		},
		{
			name: "normalize_store_transient_cause",
			run: func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				got := NormalizeStoreTransientCause(ctx, injected)
				if got != injected || errors.Is(got, context.Canceled) {
					t.Fatalf("typed-nil code joined cancellation: %v", got)
				}
			},
		},
		{
			name: "queue_storage_failure",
			run: func(t *testing.T) {
				leaser := &SQLiteTaskLeaser{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
				if got := leaser.queueStorageFailure("test", injected); got == nil {
					t.Fatal("typed-nil coded error returned no queue storage failure")
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.run)
	}
}
