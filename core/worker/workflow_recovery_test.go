package worker

import (
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestIsWorkflowRecovery(t *testing.T) {
	recovery := &recoveryError{errors.New("durable delivery did not complete")}
	handled := &executor.HandledRunError{Reason: "ordinary engine failure"}
	terminal := &executor.TerminalReportError{Report: executor.TerminalReportFail, Err: errors.New("refused")}

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"unwrapped recovery", recovery, true},
		{"wrapped recovery", fmt.Errorf("workflow: %w", recovery), true},
		{"nil", nil, false},
		{"plain error", errors.New("ordinary failure"), false},
		{"handled run error", handled, false},
		{"terminal report error", terminal, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsWorkflowRecovery(tt.err); got != tt.want {
				t.Fatalf("IsWorkflowRecovery(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
