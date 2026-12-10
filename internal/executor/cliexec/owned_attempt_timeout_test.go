package cliexec

import (
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
)

func TestOwnedAttemptSuppressesAdapterTimer(t *testing.T) {
	for _, cap := range []time.Duration{0, 3 * time.Second} {
		t.Run(cap.String(), func(t *testing.T) {
			ctx, release := executor.ExecutionAttemptContext(t.Context(), cap)
			defer release()
			result := Run(ctx, Invocation{Binary: "/bin/sh", Args: []string{"-c", "sleep 0.2; printf completed"}, Timeout: 50 * time.Millisecond})
			if result.Class != execproc.Success || result.Stdout != "completed" {
				t.Fatalf("adapter timer overrode owned attempt: class=%v stdout=%q err=%v", result.Class, result.Stdout, result.Err)
			}
		})
	}
}
