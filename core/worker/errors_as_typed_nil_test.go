package worker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"

	"wefthq.dev/weft/core/executor"
)

type typedNilWorkspaceRootError struct{}

func (*typedNilWorkspaceRootError) Error() string { return "typed nil workspace root error" }
func (*typedNilWorkspaceRootError) WorkspaceRoot() string {
	panic("WorkspaceRoot called on typed nil")
}

func TestCoreErrorsAsTypedNilIsNoMatch(t *testing.T) {
	var typedNil *typedNilWorkspaceRootError
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"wrapped", fmt.Errorf("wrapped: %w", typedNil)},
		{"double wrapped", fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", typedNil))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			logWorkspaceRenewalWriteFailure(executor.LeaseRef{Generation: "1"}, tc.err)

			var record map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &record); err != nil {
				t.Fatalf("missing renewal warning: %v: %s", err, output.String())
			}
			if record["root"] != "" {
				t.Fatalf("typed-nil workspace root matched: %q", record["root"])
			}
		})
	}
}
