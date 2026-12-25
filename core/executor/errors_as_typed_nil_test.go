package executor

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestCoreErrorsAsTypedNilIsNoMatch(t *testing.T) {
	var typedNil *ProgressReportError
	wrapped := fmt.Errorf("wrapped: %w", typedNil)
	for _, tc := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "normalize progress marker",
			run: func(t *testing.T) {
				err := NormalizeProgressReportError(context.Background(), wrapped)
				var progress *ProgressReportError
				if !errors.As(err, &progress) || progress == nil || progress.Outcome != ProgressReportUnavailable {
					t.Fatalf("typed-nil progress marker did not fall back to unavailable: %v", err)
				}
			},
		},
		{
			name: "fail progress report",
			run: func(t *testing.T) {
				source := &MockTaskSource{FailFn: func(context.Context, string, string) error {
					t.Fatal("typed-nil progress match submitted a terminal failure")
					return nil
				}}
				err := FailProgressReport(context.Background(), source, "token", "item", wrapped)
				if err != wrapped {
					t.Fatalf("typed-nil progress match changed the error: got %v want original wrapper", err)
				}
			},
		},
	} {
		t.Run(tc.name, tc.run)
	}
}
