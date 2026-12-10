package sharedadapter

import (
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestWrapModelErr(t *testing.T) {
	sharedNotFound := errors.New("shared not found")
	sharedConflict := errors.New("shared conflict")
	sharedInvalid := errors.New("shared invalid")
	sharedForbidden := errors.New("shared forbidden")

	sentinels := Sentinels{
		NotFound:  sharedNotFound,
		Conflict:  sharedConflict,
		Invalid:   sharedInvalid,
		Forbidden: sharedForbidden,
	}

	unknown := errors.New("plain unknown")
	wrappedUnknown := fmt.Errorf("wrapped: %w", unknown)
	wrappedNotFound := fmt.Errorf("lookup release: %w", model.ErrNotFound)
	wrappedConflict := fmt.Errorf("update release: %w", model.ErrConflict)
	wrappedInvalid := fmt.Errorf("validate release: %w", model.ErrInvalid)
	wrappedForbidden := fmt.Errorf("authorize release: %w", model.ErrForbidden)

	tests := []struct {
		name        string
		in          error
		sentinels   Sentinels
		wantNil     bool
		wantSame    bool
		wantTarget  error
		wantMessage string
	}{
		{
			name:      "nil error returns nil",
			in:        nil,
			sentinels: sentinels,
			wantNil:   true,
		},
		{
			name:      "unknown error returns unchanged",
			in:        unknown,
			sentinels: sentinels,
			wantSame:  true,
		},
		{
			name:      "wrapped unknown error returns unchanged",
			in:        wrappedUnknown,
			sentinels: sentinels,
			wantSame:  true,
		},
		{
			name:        "wrapped model not found maps to shared not found",
			in:          wrappedNotFound,
			sentinels:   sentinels,
			wantTarget:  sharedNotFound,
			wantMessage: sharedNotFound.Error() + ": " + wrappedNotFound.Error(),
		},
		{
			name:        "wrapped model conflict maps to shared conflict",
			in:          wrappedConflict,
			sentinels:   sentinels,
			wantTarget:  sharedConflict,
			wantMessage: sharedConflict.Error() + ": " + wrappedConflict.Error(),
		},
		{
			name:        "wrapped model invalid maps to shared invalid",
			in:          wrappedInvalid,
			sentinels:   sentinels,
			wantTarget:  sharedInvalid,
			wantMessage: sharedInvalid.Error() + ": " + wrappedInvalid.Error(),
		},
		{
			name:        "wrapped model forbidden maps to shared forbidden",
			in:          wrappedForbidden,
			sentinels:   sentinels,
			wantTarget:  sharedForbidden,
			wantMessage: sharedForbidden.Error() + ": " + wrappedForbidden.Error(),
		},
		{
			name: "nil sentinel for matched class returns unchanged",
			in:   model.ErrForbidden,
			sentinels: Sentinels{
				NotFound: sharedNotFound,
				Conflict: sharedConflict,
				Invalid:  sharedInvalid,
			},
			wantSame: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := WrapModelErr(tt.in, tt.sentinels)
			if tt.wantNil {
				if got != nil {
					t.Fatalf("WrapModelErr() = %v, want nil", got)
				}
				return
			}
			if tt.wantSame {
				if got != tt.in {
					t.Fatalf("WrapModelErr() = %v (%p), want same error %v (%p)", got, got, tt.in, tt.in)
				}
				return
			}
			if got == nil {
				t.Fatal("WrapModelErr() = nil, want error")
			}
			if !errors.Is(got, tt.wantTarget) {
				t.Fatalf("WrapModelErr() = %v, want errors.Is(_, %v)", got, tt.wantTarget)
			}
			if got.Error() != tt.wantMessage {
				t.Fatalf("WrapModelErr() message = %q, want %q", got.Error(), tt.wantMessage)
			}
		})
	}
}
