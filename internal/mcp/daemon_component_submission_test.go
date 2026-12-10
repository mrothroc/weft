package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestProtocolEnqueuerSubmissionDisposition(t *testing.T) {
	req := EnqueueRequest{AdmissionKey: "key", Run: executor.RunAdmission{RunID: "run", Placement: "pool", DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}, TaskID: "task", RequiredEngine: "engine", Contract: daemonproto.EnqueueContract{ExecutionTimeout: "30m"}}
	for _, tc := range []struct {
		name, code, want string
		cause            error
		raw              json.RawMessage
	}{
		{name: "invalid", code: "INVALID_PARAMS", want: "rejected"}, {name: "conflict", code: "CONFLICT", want: "unknown"}, {name: "unauthorized", code: "UNAUTHORIZED", want: "rejected"}, {name: "forbidden", code: "FORBIDDEN", want: "rejected"}, {name: "missing", code: "NOT_FOUND", want: "rejected"},
		{name: "internal", code: "INTERNAL", want: "unknown"}, {name: "internal-error", code: "INTERNAL_ERROR", want: "unknown"}, {name: "timeout", code: "TIMEOUT", want: "unknown"}, {name: "crash", code: "PLUGIN_CRASHED", want: "unknown"}, {name: "new-code", code: "NEW_CODE", want: "unknown"},
		{name: "cancel", cause: context.Canceled, want: "unknown"}, {name: "deadline", cause: context.DeadlineExceeded, want: "unknown"}, {name: "eof", cause: io.EOF, want: "unknown"}, {name: "malformed", raw: json.RawMessage(`{`), want: "unknown"}, {name: "mismatch", raw: json.RawMessage(`{}`), want: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := tc.cause
			if tc.code != "" {
				cause = fmt.Errorf("wrapped: %w", &transport.ProtocolError{Code: tc.code, Message: "test refusal"})
			}
			f := &fakeInvoke{err: cause, result: tc.raw}
			err := NewProtocolEnqueuer(f.invoke, nil).SubmitTask(t.Context(), req)
			var classified interface{ SubmissionDisposition() string }
			if !errors.As(err, &classified) || classified.SubmissionDisposition() != tc.want {
				t.Fatalf("error=%v classification=%v want=%s", err, classified, tc.want)
			}
			if cause != nil && !errors.Is(err, cause) {
				t.Fatalf("cause lost: %v", err)
			}
		})
	}
	t.Run("before-invoke", func(t *testing.T) {
		err := NewProtocolEnqueuer(nil, nil).SubmitTask(t.Context(), req)
		var classified interface{ SubmissionDisposition() string }
		if !errors.As(err, &classified) || classified.SubmissionDisposition() != "rejected" {
			t.Fatalf("local refusal=%v", err)
		}
	})
}
