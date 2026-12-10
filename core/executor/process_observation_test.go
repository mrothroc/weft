package executor

import (
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func TestProcessObservationDiagnosticIsTrusted(t *testing.T) {
	for _, kind := range []string{"PROCESS_DRAIN_UNCONFIRMED", "PROCESS_EVIDENCE_PERSIST_FAILED", "untrusted kind"} {
		cause := errors.New("untrusted stderr 429 secret fixture")
		observation := &execproc.ProcessObservationError{Reason: kind, Err: cause, InitialSample: &execproc.InitialSampleDiagnostic{DeadlineAfterNS: 42}}
		failure := ProcessObservationFailure(observation)
		var got *execproc.ProcessObservationError
		if failure == nil || !failure.InspectionRequired || !errors.Is(failure, cause) || !errors.As(failure, &got) || got.InitialSample.DeadlineAfterNS != 42 {
			t.Fatalf("typed evidence lost: %+v", failure)
		}
		if strings.Contains(failure.Error(), "untrusted") || !strings.Contains(failure.Error(), "scope=observed_process_tree") {
			t.Fatal("untrusted diagnostic", failure)
		}
	}
	if ProcessObservationFailure(errors.New("ordinary engine error")) != nil {
		t.Fatal("ordinary error reclassified")
	}
}

func TestRuntimeProcessObservationRetainsWithoutRetry(t *testing.T) {
	for _, kind := range []string{"PROCESS_DRAIN_UNCONFIRMED", "PROCESS_EVIDENCE_PERSIST_FAILED"} {
		t.Run(kind, func(t *testing.T) {
			cause := &execproc.ProcessObservationError{Reason: kind, Err: errors.New("429 overloaded untrusted fixture")}
			engine := &stubEngine{executeErr: cause}
			provisioner := &stubProvisioner{}
			source := &engineEscalationSource{}
			err := newRuntime(provisioner, engine, &stubGateRunner{}, source).Run(t.Context())
			var observation *execproc.ProcessObservationError
			if !errors.As(err, &observation) || engine.callCount != 1 || source.reports != 0 || !source.failed || source.completed || provisioner.cleanedUp {
				t.Fatalf("inspection failure retried/reported/cleaned: calls=%d reports=%d cleanup=%v err=%v", engine.callCount, source.reports, provisioner.cleanedUp, err)
			}
			if !strings.Contains(source.failReason, kind) || !strings.Contains(source.failReason, "scope=observed_process_tree") || strings.Contains(source.failReason, "untrusted") {
				t.Fatalf("diagnostic=%s", source.failReason)
			}
		})
	}
}
