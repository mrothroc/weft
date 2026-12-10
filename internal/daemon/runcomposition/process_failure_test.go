//go:build unix

package runcomposition_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

func TestResumedProcessFailurePersistsBothSurfaces(t *testing.T) {
	for _, reason := range []string{"PROCESS_DRAIN_UNCONFIRMED", "PROCESS_EVIDENCE_PERSIST_FAILED"} {
		t.Run(reason, func(t *testing.T) {
			f := nativeComposition(t, executionTwoStates)
			base := f.deps.Registry
			message := "original process evidence sentinel"
			failure := &executor.ExecutionFailureError{Reason: reason, Message: message, InspectionRequired: true, Err: &execproc.ProcessObservationError{Reason: reason, Err: errors.New(message)}}
			// The first-stage adapter supplies the anchor descriptor; the second
			// preserves the typed error already proven by the child-process adapter test.
			base.RegisterAdapter("codex", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
				return processFailureAdapter{cfg: cfg, failure: failure}, nil
			})
			out, err := f.run(t)
			assertSessionEscalation(t, out, err, reason)
			state := f.record(t, out.RunID)
			visit := state.StageVisits[1]
			if visit.Termination == nil || visit.Termination.Reason != reason || !strings.Contains(visit.Termination.Message, "scope=observed_process_tree") || strings.Contains(visit.Termination.Message, message) {
				t.Fatal(visit.Termination)
			}
			var observation *execproc.ProcessObservationError
			if !errors.As(err, &observation) || observation.Err.Error() != message {
				t.Fatal("original typed process cause lost", err)
			}
			found := false
			for _, receipt := range out.Observation.Events {
				if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
					text := string(receipt.Event.Payload)
					found = strings.Contains(text, reason) && strings.Contains(text, "scope=observed_process_tree") && !strings.Contains(text, message)
				}
			}
			if !found {
				t.Fatal("escalation lost trusted process diagnostic")
			}
		})
	}
}

type processFailureAdapter struct {
	cfg     iexecutor.ExecutorConfig
	failure error
}

func (e processFailureAdapter) Execute(_ context.Context, _ string, _ *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	events := make(chan iexecutor.Event, 2)
	if e.cfg.Invocation.Session.Resume != nil {
		events <- iexecutor.FailedEvent{Reason: e.failure.Error(), Err: e.failure}
	} else {
		request := e.cfg.Invocation.Session
		events <- iexecutor.NativeSessionEvent{Session: executor.AffinitySession{Engine: e.cfg.Name, AdapterVersion: "codex-json-v1", SessionID: "author-session", Model: e.cfg.Model, Principal: request.Principal, PortabilityScope: request.PortabilityScope}}
		events <- iexecutor.CompleteEvent{}
	}
	close(events)
	return events, nil
}
