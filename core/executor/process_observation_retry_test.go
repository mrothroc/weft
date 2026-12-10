package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gate"
)

func TestProcessObservationTransientSequence(t *testing.T) {
	for _, projected := range []bool{false, true} {
		for _, cause := range []error{errors.New("429 overloaded timeout fixture"), context.Canceled, context.DeadlineExceeded} {
			for _, revision := range []bool{false, true} {
				t.Run(fmt.Sprintf("projected=%v/cause=%s/revision=%v", projected, cause, revision), func(t *testing.T) {
					observation := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: cause}
					var proof error = observation
					if projected {
						proof = ProcessObservationFailure(proof)
					}
					eng := &sequentialEngine{}
					add := func(err error) {
						eng.results = append(eng.results, struct {
							output gate.StageOutput
							err    error
						}{gate.StageOutput{Data: "429 overloaded untrusted output"}, err})
					}
					gates := &stubGateRunner{results: []gate.RunResult{{Accepted: false}, {Accepted: true}}}
					if revision {
						add(nil)
					}
					add(errors.New("429 overloaded"))
					add(proof)
					source := &engineEscalationSource{}
					prov := &stubProvisioner{}
					rt := newRuntime(prov, eng, gates, source)
					rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
					err := rt.Run(t.Context())
					want := 2
					gateCalls := 0
					if revision {
						want++
						gateCalls = 1
					}
					if eng.callCount != want || gates.callIdx != gateCalls || source.reports != 0 || !source.failed || source.completed || prov.cleanedUp || !errors.Is(err, observation) {
						t.Fatalf("calls=%d want=%d gates=%d reports=%d fail=%v complete=%v cleanup=%v cause=%v", eng.callCount, want, gates.callIdx, source.reports, source.failed, source.completed, prov.cleanedUp, err)
					}
					if !strings.Contains(source.failReason, "scope=observed_process_tree") {
						t.Fatal(source.failReason)
					}
				})
			}
		}
	}
}

func TestProcessObservationNeverTransient(t *testing.T) {
	for _, projected := range []bool{false, true} {
		observation := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: errors.New("429 overloaded timeout")}
		var err error = observation
		if projected {
			err = ProcessObservationFailure(err)
		}
		err = errors.Join(fmt.Errorf("wrapped: %w", err), context.Canceled)
		if IsTransientError(err, "529 overloaded") {
			t.Errorf("projected=%v classified proof as transient", projected)
		}
	}
	if !IsTransientError(errors.New("429 overloaded"), "") {
		t.Fatal("ordinary transient disabled")
	}
}

// Revision sequences require the same gate-audit capability as a real reporter.
func (s *engineEscalationSource) RecordGateEvaluation(context.Context, GateEvaluationRecord) error {
	return nil
}

func TestProcessObservationFinalizationPolicy(t *testing.T) {
	called := false
	if handled, err := FinalizeProcessObservation(t.Context(), nil, errors.New("ordinary"), func(*ExecutionFailureError) (EscalationEvent, error) { called = true; return EscalationEvent{}, nil }); handled || err != nil || called {
		t.Fatal("unrelated error finalized")
	}
	for _, kind := range []string{"PROCESS_DRAIN_UNCONFIRMED", "PROCESS_EVIDENCE_PERSIST_FAILED"} {
		for _, mode := range []string{"accepted", "refused", "preparation"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				raw := &execproc.ProcessObservationError{Reason: kind, Err: context.Canceled}
				source := &engineEscalationSource{}
				prov := &stubProvisioner{}
				if mode == "refused" {
					source.escalateErr = errors.New("fixture report refusal")
				}
				lease := newTestLease()
				lease.Workflow = &WorkflowSpec{}
				finalizer := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: lease, Source: source, Provisioner: prov})
				finalizer.SetWorkspace(&Workspace{RootDir: "/tmp/workspace"})
				preparation := errors.New("fixture preparation")
				handled, err := FinalizeProcessObservation(t.Context(), finalizer, raw, func(*ExecutionFailureError) (EscalationEvent, error) {
					if mode == "preparation" {
						return EscalationEvent{}, preparation
					}
					return EscalationEvent{Reason: "untrusted", Question: "untrusted"}, nil
				})
				if !handled || !errors.Is(err, raw) || prov.cleanedUp || source.failed || source.completed {
					t.Fatalf("cause/outcome lost: %v", err)
				}
				if mode == "preparation" {
					var recovery *WorkspaceResultRecoveryError
					if !errors.As(err, &recovery) || !errors.Is(err, preparation) || source.reports != 0 {
						t.Fatal(err)
					}
					return
				}
				if source.reports != 1 || source.lastEscalation.Reason != kind || strings.Contains(source.lastEscalation.Question, "untrusted") {
					t.Fatalf("reports=%d event=%+v", source.reports, source.lastEscalation)
				}
				var refusal *TerminalReportError
				if (mode == "refused") != errors.As(err, &refusal) {
					t.Fatalf("refusal classification: %v", err)
				}
			})
		}
	}
}

func TestProcessObservationTransientSuccessControl(t *testing.T) {
	eng := &sequentialEngine{}
	for _, err := range []error{errors.New("429 overloaded"), nil} {
		eng.results = append(eng.results, struct {
			output gate.StageOutput
			err    error
		}{gate.StageOutput{Data: "successful output"}, err})
	}
	source := &engineEscalationSource{}
	prov := &stubProvisioner{}
	gates := &stubGateRunner{results: []gate.RunResult{{Accepted: true}}}
	rt := newRuntime(prov, eng, gates, source)
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
	if err := rt.Run(t.Context()); err != nil || eng.callCount != 2 || !source.completed || source.failed || source.reports != 0 || !prov.cleanedUp || gates.callIdx != 1 {
		t.Fatalf("ordinary transient success changed: calls=%d source=%+v cleanup=%v err=%v", eng.callCount, source, prov.cleanedUp, err)
	}
}
