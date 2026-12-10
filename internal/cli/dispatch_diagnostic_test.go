package cli

import (
	"context"
	"errors"
	"io"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

type dispatchShortJSONWriter struct{}

func (dispatchShortJSONWriter) Write([]byte) (int, error) { return 0, nil }

func TestDispatchJSONWriteFailurePreservesExitPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
		code  int
	}{
		{"interrupted", context.Canceled, 130},
		{"unconfirmed", &executor.TerminalReportError{Report: executor.TerminalReportFail, Err: errors.New("unconfirmed")}, 8},
		{"refused", errors.New("refused"), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := renderDispatchJSON(dispatchShortJSONWriter{}, dispatch.DispatchOutcome{}, tc.cause)
			var outcome *DispatchExitError
			if !errors.As(err, &outcome) || outcome.Code != tc.code || !errors.Is(err, io.ErrShortWrite) {
				t.Fatalf("expected exit %d with short write, got %v", tc.code, err)
			}
		})
	}
}
