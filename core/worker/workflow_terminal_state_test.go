package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
)

type terminalStateProbe struct {
	executor.RunStateStore
	binding           executor.RunStateContext
	state             executor.RunState
	loadErr, applyErr error
	mutations         []executor.RunStateMutation
	revision          uint64
}

func TestEngineExitKeepsReadableStageTerminationReason(t *testing.T) {
	for _, message := range []string{"recorded session unavailable", strings.Repeat("界", 1000)} {
		t.Run(fmt.Sprintf("bytes-%d", len(message)), func(t *testing.T) {
			lease := executor.TaskLease{Run: fixtureRun("grant", "generation"), TaskID: "fixture", ExecutionID: "execution"}
			store := &terminalStateProbe{
				binding: executor.RunStateContext{Run: lease.Run, ExecutionID: lease.ExecutionID, Subject: executor.RunStateSubject{TaskRef: lease.TaskID}},
				state:   executor.RunState{StageVisits: []executor.RunStateVisit{{Number: 1, Status: "in_flight"}}},
			}
			runner := &WorkflowRunner{runStates: store}
			const prefix = "ENGINE_CRASH: stderr_tail (truncated): "
			reason := prefix + message
			request := executor.Finalization{
				Payload:    executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: reason},
				Diagnostic: &executor.FailureDiagnostic{Reason: executor.EscalationReasonEngineCrash, Message: message, MessageTruncated: true},
			}
			if err := runner.prepareTerminalRunState(t.Context(), &lease, request); err != nil || len(store.mutations) != 1 {
				t.Fatal(err, store.mutations)
			}
			term := store.mutations[0].Termination
			if len(reason) <= executor.RunStateTerminationReasonLimit {
				if term.Reason != reason {
					t.Fatalf("short reason lost: %q", term.Reason)
				}
			} else if !strings.HasPrefix(term.Reason, prefix+"界") || len(term.Reason) > executor.RunStateTerminationReasonLimit || !utf8.ValidString(term.Reason) {
				t.Fatalf("long reason was lost or truncated incorrectly: %q", term.Reason)
			}
			if term.Message != message || !term.MessageTruncated {
				t.Fatal("termination lost the full diagnostic")
			}
		})
	}
}

func (s *terminalStateProbe) ExecutionContext(context.Context) (executor.RunStateContext, error) {
	return s.binding, nil
}
func (s *terminalStateProbe) Load(context.Context, string) (executor.RunState, error) {
	return s.state, s.loadErr
}
func (s *terminalStateProbe) Apply(_ context.Context, revision uint64, mutation executor.RunStateMutation) (executor.RunStateReceipt, error) {
	s.revision = revision
	s.mutations = append(s.mutations, mutation)
	return executor.RunStateReceipt{}, s.applyErr
}

func TestPrepareTerminalRunStateMissingOrInFlight(t *testing.T) {
	failure := errors.New("persistence unavailable")
	for _, tc := range []struct {
		name                       string
		loadErr, applyErr          error
		wantMutation, wantRecovery bool
	}{
		{name: "missing", loadErr: executor.ErrRunStateNotFound},
		{name: "wrapped_missing", loadErr: fmt.Errorf("load: %w", executor.ErrRunStateNotFound)},
		{name: "existing_in_flight", wantMutation: true},
		{name: "load_failure", loadErr: failure, wantRecovery: true},
		{name: "closure_failure", applyErr: failure, wantMutation: true, wantRecovery: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			lease := executor.TaskLease{Run: fixtureRun("grant", "generation"), TaskID: "fixture", ExecutionID: "execution"}
			store := &terminalStateProbe{
				binding: executor.RunStateContext{Run: lease.Run, ExecutionID: lease.ExecutionID, Subject: executor.RunStateSubject{TaskRef: lease.TaskID}},
				state:   executor.RunState{Revision: 7, StageVisits: []executor.RunStateVisit{{Number: 1, Status: "complete"}, {Number: 2, Status: "in_flight"}}},
				loadErr: tc.loadErr, applyErr: tc.applyErr,
			}
			// The record may disappear after a visit has already been written.
			runner := &WorkflowRunner{runStates: store, stateStarted: true}
			err := runner.prepareTerminalRunState(t.Context(), &lease, executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportEscalate}})
			if tc.wantRecovery {
				var recovery *executor.RunStateRecoveryError
				if !errors.As(err, &recovery) || !errors.Is(err, failure) {
					t.Fatalf("failure lost typed recovery/cause: %v", err)
				}
			} else if err != nil {
				t.Fatalf("terminal preparation failed: %v", err)
			}
			wantCalls := 0
			if tc.wantMutation {
				wantCalls = 1
			}
			if len(store.mutations) != wantCalls {
				t.Fatalf("closure calls = %d, want %d", len(store.mutations), wantCalls)
			}
			if tc.wantMutation {
				m := store.mutations[0]
				if store.revision != 7 || m.Kind != "prepare_terminal" || m.Visit != 2 || m.Termination == nil || m.Termination.Kind != executor.TerminalReportEscalate || m.Termination.Reason == "" {
					t.Fatalf("incorrect closure of existing visit: revision=%d mutation=%+v", store.revision, m)
				}
			}
		})
	}
}

func TestTypedFailureDiagnosticClosesVisit(t *testing.T) {
	for _, kind := range []executor.TerminalReportKind{executor.TerminalReportFail, executor.TerminalReportEscalate} {
		t.Run(string(kind), func(t *testing.T) {
			lease := executor.TaskLease{Run: fixtureRun("grant", "generation"), TaskID: "fixture", ExecutionID: "execution"}
			store := &terminalStateProbe{binding: executor.RunStateContext{Run: lease.Run, ExecutionID: lease.ExecutionID, Subject: executor.RunStateSubject{TaskRef: lease.TaskID}}, state: executor.RunState{Revision: 3, StageVisits: []executor.RunStateVisit{{Number: 1, Status: "in_flight"}}}}
			runner := &WorkflowRunner{runStates: store}
			err := runner.prepareTerminalRunState(t.Context(), &lease, executor.Finalization{Payload: executor.TerminalPayload{Kind: kind, Reason: "physical reason", Event: executor.EscalationEvent{Reason: "fallback", Question: "fallback question"}}, Diagnostic: &executor.FailureDiagnostic{Reason: "stable", Message: "bounded detail", MessageTruncated: true}})
			if err != nil || len(store.mutations) != 1 {
				t.Fatal(err, store.mutations)
			}
			term := store.mutations[0].Termination
			if term.Reason != "stable" || term.Message != "bounded detail" || !term.MessageTruncated || term.Kind != kind {
				t.Fatalf("typed termination lost: %+v", term)
			}
		})
	}
}
