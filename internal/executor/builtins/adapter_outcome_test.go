//go:build darwin || linux

package builtins_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/executor"
)

func TestAdapterDeadlineRunOutcome(t *testing.T) { adapterDeadlineRoster(t, true, true) }

type deadlineSource struct{ reports []string }

func (*deadlineSource) AckTask(context.Context, string) error               { return nil }
func (*deadlineSource) Progress(context.Context, string, int, string) error { return nil }
func (s *deadlineSource) Fail(ctx context.Context, _ string, reason string) error {
	s.reports = append(s.reports, reason)
	return ctx.Err()
}
func (s *deadlineSource) Complete(context.Context, string, coreexecutor.RunResult) error {
	s.reports = append(s.reports, "complete")
	return nil
}
func (s *deadlineSource) Escalate(context.Context, string, coreexecutor.EscalationEvent) error {
	s.reports = append(s.reports, "escalate")
	return nil
}

type deadlineWorkspace struct{ root string }

func (p deadlineWorkspace) Provision(context.Context, coreexecutor.ProvisionOpts) (*coreexecutor.Workspace, error) {
	return &coreexecutor.Workspace{RootDir: p.root}, nil
}
func (deadlineWorkspace) Cleanup(context.Context, *coreexecutor.Workspace) error { return nil }

type deadlineObserver struct{ done chan execproc.ProcessEvidence }

func (*deadlineObserver) BeforeStart(context.Context, string) error               { return nil }
func (*deadlineObserver) Started(context.Context, execproc.ProcessIdentity) error { return nil }
func (o *deadlineObserver) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	o.done <- e
	return nil
}
func adapterTimeoutOutcome(t *testing.T, parent context.Context, registry *executor.ExecutorRegistry, name, workspace string, quest *executor.Quest, cap time.Duration) {
	t.Helper()
	engine, err := runcomposition.EngineFactoryFromRegistry(registry)(name)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(quest)
	if err != nil {
		t.Fatal(err)
	}
	source := &deadlineSource{}
	observer := &deadlineObserver{done: make(chan execproc.ProcessEvidence, 1)}
	lease := coreexecutor.TaskLease{TaskID: "fixture", LeaseToken: "token", RequiredEngine: name, TaskSpec: raw, Contract: coreexecutor.TaskContract{ExecutionTimeout: cap}}
	rt := coreexecutor.NewRunnerRuntime(lease, deadlineWorkspace{workspace}, engine, nil, source)
	ctx := coreexecutor.WithSessionObserver(parent, func(context.Context, coreexecutor.AffinitySession) error { return nil })
	err = rt.Run(execproc.WithProcessObserver(ctx, observer))
	var timeout *coreexecutor.ExecutionTimeoutError
	if !errors.As(err, &timeout) || timeout.Timeout != cap {
		// A handled outcome summarizes the classification. Preserve the report's
		// full failure reason and captured output to diagnose an early engine exit.
		t.Fatalf("typed timeout lost: %T %v; reports=%q; output=%q", err, err, source.reports, engine.(coreexecutor.OutputTailer).OutputTail())
	}
	if len(source.reports) != 1 || source.reports[0] != coreexecutor.ExecutionTimeoutReason {
		t.Fatalf("terminal reports=%q", source.reports)
	}
	receipt := rt.TerminalReceipt()
	outcome, code := dispatch.ClassifyOutcome(dispatch.DispatchOutcome{Observation: &worker.RunObservation{Terminal: receipt}}, err)
	if outcome != "execution_timeout" || code != 5 {
		t.Fatalf("outcome=%s exit_code=%d err=%v", outcome, code, err)
	}
	select {
	case evidence := <-observer.done:
		if !evidence.Joined || !evidence.DrainKnown {
			t.Fatalf("process not proven stopped/joined: %+v", evidence)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("process join evidence not delivered")
	}
}
