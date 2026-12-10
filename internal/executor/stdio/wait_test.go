package stdio

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

func TestWaitFailureReportsUnexpectedAndWrappedErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"unexpected", errors.New("wait broke"), "wait broke"},
		{"wrapped exit", fmt.Errorf("wrapped: %w", &exec.ExitError{}), "executor exited with code -1"},
		{"nil", nil, ""},
		{"wait delay", exec.ErrWaitDelay, ""},
		{"wrapped delay", fmt.Errorf("wrapped: %w", exec.ErrWaitDelay), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := waitFailure(tc.err, "task", "stderr")
			if tc.want == "" {
				if got != nil {
					t.Fatalf("unexpected failure: %+v", got)
				}
				return
			}
			if got == nil || got.TaskID != "task" || !strings.Contains(got.Reason, tc.want) || !strings.Contains(got.Reason, "stderr") {
				t.Fatalf("wait failure silently lost: %+v", got)
			}
		})
	}
}
