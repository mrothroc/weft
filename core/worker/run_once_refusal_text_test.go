//go:build unix

package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type refusalTextSource struct {
	poolEffectBackend
	cause  error
	port   string
	reason string
}

func (s *refusalTextSource) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	if s.port == "state" {
		return s.cause
	}
	return s.poolEffectBackend.EnterWorkflowState(ctx, token, from, state)
}
func (s *refusalTextSource) Progress(ctx context.Context, token string, pct int, message string) error {
	if s.port == "progress" {
		return s.cause
	}
	return s.poolEffectBackend.Progress(ctx, token, pct, message)
}
func (s *refusalTextSource) Fail(ctx context.Context, token, reason string) error {
	s.reason = reason
	return s.poolEffectBackend.Fail(ctx, token, reason)
}
func TestRunOnceReporterRefusalReason(t *testing.T) {
	for _, port := range []string{"state", "progress"} {
		for _, outcome := range []string{executor.ProgressReportRefused, executor.ProgressReportUnavailable} {
			t.Run(port+"/"+outcome, func(t *testing.T) {
				text := "reporter prerequisite refused: retain this original reason exactly."
				if outcome == executor.ProgressReportUnavailable {
					text = "worker.workflow_state withheld: named method unavailable"
				}
				cause := &executor.ProgressReportError{Outcome: outcome, Err: errors.New(text)}
				lease := terminalLease()
				lease.LeaseTimeout = 5 * time.Minute
				baseline := &refusalTextSource{cause: cause, port: port}
				factory := func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }
				gates := workerAcceptingGateRunner{}
				provider := &wfMockProvisioner{rootDir: t.TempDir()}
				legacy := NewWorkflowRunner(baseline, factory, provider, gates)
				if err := legacy.RunWorkflow(t.Context(), lease); err == nil || baseline.reason == "" {
					t.Fatalf("legacy refusal boundary not reached: %v", err)
				}
				actual := &refusalTextSource{cause: cause, port: port}
				run := NewRunOnceExecutor(RunOnceConfig{Reporter: actual, Provisioner: provider, EngineFactory: factory, Gates: gates, Workflow: NewWorkflowRunner(actual, factory, provider, gates)})
				_, err := run.RunOnce(t.Context(), RunInput{Lease: *lease, Authority: actual, NextSequence: 1, RenewalCadence: 30 * time.Second, ResultExpectation: "observational"})
				var classified *executor.ProgressReportError
				if !errors.As(err, &classified) || classified.Outcome != outcome || !errors.Is(err, cause) {
					t.Fatalf("sink changed reporter classification/cause: %v", err)
				}
				if actual.reason != baseline.reason {
					t.Fatalf("original reporter refusal text did not reach Fail reason: got=%q want=%q", actual.reason, baseline.reason)
				}
			})
		}
	}
}
