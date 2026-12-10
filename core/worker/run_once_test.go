//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type runOnceSinkSpy struct {
	base      executor.EventSink
	mu        sync.Mutex
	events    []executor.RunEvent
	failKind  string
	transform func(executor.RunEvent) executor.RunEvent
	entered   chan struct{}
	blocked   <-chan struct{}
}

func (s *runOnceSinkSpy) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	s.mu.Lock()
	s.events = append(s.events, e)
	s.mu.Unlock()
	if e.Kind == s.failKind {
		return executor.EventReceipt{}, errors.New("diagnostic unavailable")
	}
	if e.Kind == "renewal_observation" && s.blocked != nil {
		select {
		case s.entered <- struct{}{}:
		default:
		}
		select {
		case <-s.blocked:
		case <-ctx.Done():
			return executor.EventReceipt{}, ctx.Err()
		}
	}
	if s.transform != nil {
		e = s.transform(e)
	}
	return s.base.Deliver(ctx, e)
}
func (s *runOnceSinkSpy) snapshot() []executor.RunEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]executor.RunEvent(nil), s.events...)
}
func runOnceFlatFixture(t *testing.T, fault string, collector executor.MetricsCollector, failKind string) (*poolEffectBackend, RunObservation, []executor.RunEvent, error) {
	t.Helper()
	f := newTrustWorkspace(t, false)
	f.lease.Workflow = nil
	f.lease.LeaseTimeout = 5 * time.Minute
	f.lease.Contract.GateNames = []string{"inspect"}
	if fault == "retry" {
		f.lease.Contract.RevisionBudget = 1
	}
	if fault == "empty" {
		f.lease.Contract.GateNames = nil
	}
	b := &poolEffectBackend{}
	var spy *runOnceSinkSpy
	engine := &trustEngine{run: func(ws *executor.Workspace) {
		if fault == "dirty" {
			if err := os.WriteFile(filepath.Join(ws.RootDir, "answer.txt"), []byte("dirty"), 0600); err != nil {
				t.Error(err)
			}
		}
	}}
	var gates executor.GateRunnerIface = approvingGates()
	if fault == "retry" {
		attempt := 0
		gates = &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
			attempt++
			accepted := attempt > 1
			result := &gate.RunResult{Accepted: accepted, Results: []gate.GateResult{{GateName: "inspect", Passed: accepted}}}
			if !accepted {
				result.Violations = []gate.Violation{{Description: "retry"}}
			}
			return result, nil
		}}
	}
	r := NewRunOnceExecutor(RunOnceConfig{Workflow: NewWorkflowRunner(b, nil, f.provider, gates), Reporter: b, Provisioner: f.provider, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, Gates: gates, Metrics: collector, WrapSink: func(base executor.EventSink) executor.EventSink {
		spy = &runOnceSinkSpy{base: base, failKind: failKind}
		return spy
	}})
	observation, err := r.RunOnce(t.Context(), RunInput{Lease: *f.lease, Authority: b, RenewalCadence: 30 * time.Second, NextSequence: 1})
	return b, observation, spy.snapshot(), err
}
func TestRunOnceNoWorkflowResultParity(t *testing.T) {
	b, observation, events, err := runOnceFlatFixture(t, "", nil, "")
	if err != nil || len(b.results) != 1 || b.results[0].WorkspaceResultRef == nil {
		t.Fatalf("flat named result missing: err=%v results=%v", err, b.results)
	}
	if observation.Mode != "no-workflow" || !observation.Terminal.Confirmed {
		t.Fatalf("no-workflow observation=%+v", observation)
	}
	if err := executor.ValidateWorkspaceResultRef(t.Context(), b.results[0].WorkspaceResultRef); err != nil {
		t.Fatal(err)
	}
	terminal := 0
	for _, event := range events {
		if event.RunID != observation.RunID || event.LeaseGeneration == "" {
			t.Fatalf("unfenced event: %s", event.Kind)
		}
		if event.Kind == "terminal_outcome" {
			terminal++
			var p map[string]any
			if err := json.Unmarshal(event.Payload, &p); err != nil {
				t.Fatal(err)
			}
			ref, ok := p["result_reference"].(map[string]any)
			if !ok || ref["ref_name"] != b.results[0].WorkspaceResultRef.Branch {
				t.Fatalf("terminal result not carried: %s", event.Payload)
			}
		}
	}
	if terminal != 1 {
		t.Fatalf("terminal events=%d", terminal)
	}
}
func TestRunOnceNoWorkflowResultRefusal(t *testing.T) {
	for _, fault := range []string{"dirty_tracked", "dirty_untracked", "branch_missing", "head_unreachable", "initial_readiness", "revision_readiness", "transient_readiness"} {
		t.Run(fault, func(t *testing.T) {
			f := newTrustWorkspace(t, false)
			f.lease.Workflow = nil
			f.lease.LeaseTimeout = 5 * time.Minute
			f.lease.Contract.GateNames = []string{"inspect"}
			f.lease.Contract.RevisionBudget = 1
			backend := &poolEffectBackend{}
			calls := 0
			var ws *executor.Workspace
			var marker []byte
			engine := workerRuntimeEngineFunc(func(_ context.Context, _ executor.TaskLease, workspace *executor.Workspace) (gate.StageOutput, error) {
				calls++
				ws = workspace
				if fault == "transient_readiness" {
					var err error
					marker, err = os.ReadFile(filepath.Join(ws.RootDir, ".git"))
					if err != nil {
						t.Fatal(err)
					}
					if err := os.Remove(filepath.Join(ws.RootDir, ".git")); err != nil {
						t.Fatal(err)
					}
					return gate.StageOutput{}, errors.New("529 overloaded")
				}
				return gate.StageOutput{}, nil
			})
			gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
				switch fault {
				case "dirty_tracked", "dirty_untracked":
					name := "answer.txt"
					if fault == "dirty_untracked" {
						name = "untracked-result"
					}
					if err := os.WriteFile(filepath.Join(ws.RootDir, name), []byte("dirty"), 0600); err != nil {
						t.Fatal(err)
					}
				case "branch_missing":
					branch := ws.ManagedIdentity.Branch
					head := trustGit(t, ws.RootDir, "rev-parse", "HEAD")
					trustGit(t, f.repo, "update-ref", "-d", branch)
					t.Cleanup(func() { trustGit(t, f.repo, "update-ref", branch, head) })
				case "head_unreachable":
					branch := ws.ManagedIdentity.Branch
					head := trustGit(t, ws.RootDir, "rev-parse", "HEAD")
					path := filepath.Clean(filepath.Join(ws.ManagedIdentity.RepositoryCommonDir, branch))
					// #nosec G703 -- Corrupt only this test-owned managed allocation's result ref.
					if err := os.WriteFile(path, []byte(strings.Repeat("1", len(head))+"\n"), 0600); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { trustGit(t, f.repo, "update-ref", branch, head) })
				case "revision_readiness":
					var err error
					marker, err = os.ReadFile(filepath.Join(ws.RootDir, ".git"))
					if err != nil {
						t.Fatal(err)
					}
					if err := os.Remove(filepath.Join(ws.RootDir, ".git")); err != nil {
						t.Fatal(err)
					}
					return &gate.RunResult{Accepted: false, Violations: []gate.Violation{{Description: "retry"}}}, nil
				}
				return &gate.RunResult{Accepted: true}, nil
			}}
			var provider executor.Provisioner = f.provider
			if fault == "initial_readiness" {
				provider = poolTrustFault{LeaseWorkspaceProvisioner: f.provider, fault: "invalid", material: &poolTrustMaterial{}}
			}
			run := NewRunOnceExecutor(RunOnceConfig{Workflow: NewWorkflowRunner(backend, nil, provider, gates), Reporter: backend, Provisioner: provider, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, Gates: gates})
			observation, err := run.RunOnce(t.Context(), RunInput{Lease: *f.lease, Authority: backend, RenewalCadence: 30 * time.Second, NextSequence: 1})
			if len(marker) > 0 {
				path := filepath.Clean(filepath.Join(ws.RootDir, ".git"))
				// #nosec G703 -- Restore the marker only inside this test-owned allocation.
				if err := os.WriteFile(path, marker, 0600); err != nil {
					t.Error(err)
				}
			}
			var recovery *executor.WorkspaceResultRecoveryError
			var provision *executor.WorkspaceProvisionError
			var effectRecovery *executor.ExternalEffectRecoveryError
			if !errors.As(err, &recovery) && !errors.As(err, &provision) && !errors.As(err, &effectRecovery) {
				t.Fatalf("flat refusal lost typed workspace classification: %v", err)
			}
			if len(backend.results) != 0 || observation.Terminal.Kind == executor.TerminalReportComplete {
				t.Fatalf("invalid flat result admitted Complete: %+v", observation)
			}
			want := 1
			if fault == "initial_readiness" {
				want = 0
			}
			if calls != want {
				t.Fatalf("engine entered before readiness: calls=%d want=%d", calls, want)
			}
			if fault != "initial_readiness" && strings.Contains(strings.Join(backend.trace.snapshot(), ","), "fail") {
				t.Fatal("result recovery became fallback Fail")
			}
		})
	}
}

func TestFreshPoolRunOnceSuppliesGateReader(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		name := "flat"
		if workflow {
			name = "workflow"
		}
		t.Run(name, func(t *testing.T) {
			f := newTrustWorkspace(t, false)
			if workflow {
				f.lease.Workflow.ProcessYAML += `gates: {inspect: {}}
gate_bindings:
 - {transition: {from: working, to: delivered}, gate: inspect, auto: true}
`
			} else {
				f.lease.Workflow = nil
			}
			f.lease.LeaseTimeout = 5 * time.Minute
			f.lease.TaskToken = "fresh-pool-gate-fixture"
			f.lease.Contract.GateNames = []string{"inspect"}
			gates := &poolGateReaderProbe{t: t, token: f.lease.TaskToken}
			backend := &poolEffectBackend{}
			engine := &trustEngine{}
			loop := newTestWorkerLoop(backend, backend, nil, func(string) (executor.RuntimeEngine, error) { return engine, nil }, f.provider, gates, WorkerIdentity{}, 1, 0, 0)
			loop.workflowRunner = NewWorkflowRunner(backend, nil, f.provider, gates)
			lease, handle, err := loop.captureExecution(t.Context(), f.lease, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { loop.retireExecution(handle) })
			run := loop.runOnceExecutor()
			_, err = run.RunOnce(t.Context(), RunInput{Lease: *lease, Authority: backend, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational", handle: handle})
			if err != nil || gates.calls == 0 {
				t.Fatalf("pool run did not reach its guarded gate: calls=%d error=%v", gates.calls, err)
			}
		})
	}
}
