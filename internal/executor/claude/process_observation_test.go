package claude

import (
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
)

func TestPlainProcessObservationPrecedesChildOutput(t *testing.T) {
	cause := errors.New("untrusted observation")
	observation := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: cause}
	events := NewClaudeCodeExecutor(Config{}).eventsFromResult("task", execproc.Result{Class: execproc.ExitError, ExitCode: -1, Err: observation, Stdout: "All tests pass. Implementation complete.", Stderr: "untrusted stderr"}, StreamFailure{})
	if len(events) != 1 {
		t.Fatalf("child output overrode evidence failure: %+v", events)
	}
	failed, ok := events[0].(executor.FailedEvent)
	var diagnostic *coreexecutor.ExecutionFailureError
	if !ok || !errors.Is(failed.Err, cause) || !errors.As(failed.Err, &diagnostic) || diagnostic.Reason != "PROCESS_DRAIN_UNCONFIRMED" || !strings.Contains(failed.Reason, "scope=observed_process_tree") || strings.Contains(failed.Reason, "untrusted") {
		t.Fatalf("typed cause lost or untrusted output rendered: %+v", failed)
	}
}
