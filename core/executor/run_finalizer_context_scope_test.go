package executor

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type finalizerScopeCheckpointStore struct {
	*runnerContractStore
	check func(context.Context, string)
}

func (s *finalizerScopeCheckpointStore) DeleteCheckpoint(ctx context.Context, task string) error {
	s.check(ctx, "checkpoint deletion")
	return s.runnerContractStore.DeleteCheckpoint(ctx, task)
}

type finalizerScopeSource struct {
	*runnerContractSource
	check func(context.Context, string)
}

func (s *finalizerScopeSource) AckTask(ctx context.Context, token string) error {
	s.check(ctx, "acknowledgment")
	return s.runnerContractSource.AckTask(ctx, token)
}
func (s *finalizerScopeSource) Escalate(ctx context.Context, token string, event EscalationEvent) error {
	s.check(ctx, "escalation")
	return s.runnerContractSource.Escalate(ctx, token, event)
}
func (s *finalizerScopeSource) RecordGateEvaluation(ctx context.Context, record GateEvaluationRecord) error {
	s.check(ctx, "audit")
	return s.runnerContractSource.RecordGateEvaluation(ctx, record)
}

type finalizerScopeProvisioner struct {
	*runnerContractProvisioner
	check        func(context.Context, string)
	dispositions []string
}

func (p *finalizerScopeProvisioner) RecordWorkspaceDisposition(ctx context.Context, ws *Workspace, value string) error {
	p.check(ctx, "disposition")
	p.dispositions = append(p.dispositions, value)
	p.trace.add("disposition:" + value)
	return nil
}

func TestRunnerRuntimePreservesCallerContextScope(t *testing.T) {
	for _, bound := range []bool{false, true} {
		scope := "standalone"
		if bound {
			scope = "authenticated"
		}
		for _, path := range []string{"human", "budget", "unavailable"} {
			for _, arm := range []string{"accepted", "clearance_failure", "refused"} {
				t.Run(scope+"/"+path+"/"+arm, func(t *testing.T) {
					f, runtime, _ := finalizerRuntimeCase(t, path)
					binding := LeaseBinding{ExecutionID: f.lease.ExecutionID, TaskID: f.lease.TaskID, Lease: LeaseRef{Token: f.lease.LeaseToken, Generation: f.lease.LeaseGeneration}}
					type scopeKey struct{}
					ctx := context.WithValue(context.Background(), scopeKey{}, scope)
					if bound {
						ctx = WithLeaseBinding(ctx, binding)
					}
					observed := map[string]int{}
					check := func(ctx context.Context, operation string) {
						observed[operation]++
						actual, present := LeaseBindingFromContext(ctx)
						if present != bound || present && !actual.Equal(binding) || ctx.Value(scopeKey{}) != scope {
							t.Errorf("%s changed caller context scope: binding present=%t want=%t binding=%+v", operation, present, bound, actual)
						}
					}
					source := &finalizerScopeSource{runnerContractSource: f.source, check: check}
					provider := &finalizerScopeProvisioner{runnerContractProvisioner: f.prov, check: check}
					runtime.taskSource = source
					runtime.provisioner = provider
					runtime.SetCheckpointStore(&finalizerScopeCheckpointStore{runnerContractStore: f.store, check: check})
					cause := errors.New("clearance or delivery refused")
					if arm == "clearance_failure" {
						f.store.deleteErr = cause
					}
					if arm == "refused" {
						f.source.escalateErr = cause
					}
					result := runtime.Run(ctx)
					f.trace.wantReports(t, "escalate")
					if arm == "refused" {
						var report *TerminalReportError
						if !errors.As(result, &report) || !errors.Is(result, cause) {
							t.Fatalf("selected escalation refusal lost cause: %v", result)
						}
					} else {
						runnerContractHandled(t, result)
					}
					want := WorktreeInspectionOnly
					if arm != "accepted" {
						want = WorktreeRecoveryUnsettled
					}
					if len(provider.dispositions) == 0 || provider.dispositions[len(provider.dispositions)-1] != want {
						t.Fatalf("workspace disposition=%v want final %s", provider.dispositions, want)
					}
					f.evidence(t, true, arm != "accepted")
					if observed["acknowledgment"] != 1 || observed["audit"] != 1 || observed["escalation"] != 1 || observed["disposition"] == 0 {
						t.Fatalf("context scope observations=%v", observed)
					}
					if arm == "refused" {
						if observed["checkpoint deletion"] != 0 {
							t.Fatal("refused escalation cleared checkpoint")
						}
					} else {
						if observed["checkpoint deletion"] != 1 {
							t.Fatal("checkpoint clearance not attempted exactly once")
						}
						f.trace.before(t, "escalate", "delete")
						f.trace.before(t, "delete", "disposition:"+want)
					}
					if slices.Contains(f.trace.snapshot(), "cleanup") {
						t.Fatal("inspection escalation invoked cleanup")
					}
				})
			}
		}
	}
}
