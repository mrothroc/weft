package cliexec

import (
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

func TestPlainProcessObservationKeepsCause(t *testing.T) {
	for _, kind := range []string{"PROCESS_DRAIN_UNCONFIRMED", "PROCESS_EVIDENCE_PERSIST_FAILED"} {
		cause := errors.New("untrusted observation fixture")
		observation := &execproc.ProcessObservationError{Reason: kind, Err: cause}
		ch := make(chan iexecutor.Event, 1)
		(&CLIExecutor{Binary: "fixture"}).emitTerminal(t.Context(), ch, "task", execproc.Result{Class: execproc.ExitError, ExitCode: -1, Err: observation, Stdout: "untrusted stdout", Stderr: "untrusted stderr"})
		failed, ok := (<-ch).(iexecutor.FailedEvent)
		var diagnostic *executor.ExecutionFailureError
		if !ok || !errors.Is(failed.Err, cause) || !errors.As(failed.Err, &diagnostic) || diagnostic.Reason != kind || !strings.Contains(failed.Reason, "scope=observed_process_tree") || strings.Contains(failed.Reason, "untrusted") {
			t.Fatalf("cause lost or untrusted text rendered: %+v", failed)
		}
	}
}

func TestProcessObservationPrecedesCollectedControls(t *testing.T) {
	ch := make(chan iexecutor.Event, 2)
	results := make(chan execproc.Result, 1)
	results <- execproc.Result{Class: execproc.ExitError, Err: &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: errors.New("untrusted cause")}}
	cli := &CLIExecutor{CollectedControls: func(execproc.Result) ([]iexecutor.Event, error) {
		t.Error("parsed child controls after process proof failure")
		return []iexecutor.Event{iexecutor.CompleteEvent{}}, nil
	}}
	cli.pumpEvents(t.Context(), ch, "task", executor.NewRingBuffer(16), results)
	count := 0
	for event := range ch {
		count++
		failed, ok := event.(iexecutor.FailedEvent)
		if !ok || !strings.Contains(failed.Reason, "scope=observed_process_tree") || strings.Contains(failed.Reason, "untrusted") {
			t.Fatalf("child output overrode evidence: %+v", event)
		}
	}
	if count != 1 {
		t.Fatalf("events=%d", count)
	}
}
