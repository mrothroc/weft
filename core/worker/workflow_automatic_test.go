package worker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/core/transition"
)

const autoPair = workflowContractAutoRewind + " - {transition: {from: inspect, to: done}, gate: alpha, auto: true}\ngates: {revision-check: {}, remote_check: {}, alpha: {}}\n"

func TestFullRunAutomaticGateSequence(t *testing.T) {
	def, err := process.ParseAndValidate([]byte(autoPair), "pair")
	if err != nil {
		t.Fatal(err)
	}
	for _, reject := range []string{"", "alpha", "remote_check", "remote_check alpha"} {
		t.Run("reject_"+reject, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.lease.Workflow.ProcessYAML = autoPair
			f.lease.Contract.RevisionBudget = 0
			var calls []string
			checks := map[string]transition.GateFunc{}
			want := []string{"remote_check", "alpha"}
			for _, name := range want {
				checks[name] = func(context.Context, gate.StageOutput) (gate.GateResult, error) {
					return gate.GateResult{GateName: name, Passed: !strings.Contains(reject, name)}, nil
				}
			}
			expected, err := transition.Run(t.Context(), def, "inspect", "done", gate.StageOutput{}, checks)
			if err != nil {
				t.Fatal(err)
			}
			f.gates.fn = func(ctx context.Context, n []string, _ int) (*gate.RunResult, error) {
				calls = append(calls, n...)
				gr, _ := checks[n[0]](ctx, gate.StageOutput{})
				r := &gate.RunResult{Accepted: true}
				r.Merge(gr)
				return r, nil
			}
			err = f.runner(false, nil).RunWorkflow(t.Context(), f.lease)
			if slices.Contains(f.trace.snapshot(), "enter:done") != expected.Accepted || !slices.Equal(calls, want) || len(f.backend.records) != 2 || expected.Accepted != (len(f.backend.results) == 1) || expected.Accepted != (err == nil) {
				t.Fatalf("calls %v want %v, synchronous accepted=%v, completions=%d err=%v", calls, want, expected.Accepted, len(f.backend.results), err)
			}
		})
	}
}

func TestFullRunSingleAutomaticGate(t *testing.T) {
	f := newWorkflowContractFixture(t)
	f.lease.Workflow.ProcessYAML = workflowContractAutoRewind
	if err := f.runner(false, nil).RunWorkflow(t.Context(), f.lease); err != nil || f.gates.calls != 1 || len(f.backend.records) != 1 || len(f.backend.results) != 1 || f.backend.results[0].RevisionCount != 0 {
		t.Fatalf("err=%v trace=%v", err, f.trace.snapshot())
	}
}

func TestAutomaticEdgeRewindAndDispute(t *testing.T) {
	for _, mode := range []string{"retry", "unanswered", "withdraw", "other_reject"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.lease.Workflow.ProcessYAML = autoPair
			f.lease.Contract.RevisionBudget = 1
			store := newRecordingCheckpointStore()
			var id string
			var seen []string
			f.engine.fn = func(_ context.Context, l executor.TaskLease) (gate.StageOutput, error) {
				if f.engine.calls == 1 {
					return gate.StageOutput{Data: "original"}, nil
				}
				id = f.backend.records[1].EvaluationID
				if !strings.Contains(string(l.TaskSpec), "alpha finding") {
					t.Fatalf("missing feedback %s", l.TaskSpec)
				}
				if mode == "retry" {
					return gate.StageOutput{Data: "fixed"}, nil
				}
				return gate.StageOutput{Data: "revision\n" + disputeFixtureBlock(id)}, nil
			}
			f.gates.fn = func(ctx context.Context, n []string, _ int) (*gate.RunResult, error) {
				name := n[0]
				seen = append(seen, name)
				if name == "alpha" && f.engine.calls == 1 {
					return rejectResult(name, "alpha finding"), nil
				}
				if name == "revision-check" {
					return approveResult(name), nil
				}
				dispatch := executor.GateDisputeDispatchFromContext(ctx, name)
				if name == "remote_check" && f.engine.calls == 2 && mode != "retry" {
					cp, err := store.LoadCheckpoint(ctx, f.lease.TaskID)
					if err != nil || cp == nil || cp.DisputeGuard == nil || cp.DisputeGuard.SourceEvaluationID != id || !automaticCheckpointHeld(cp) {
						t.Fatal("missing guard before sibling dispatch")
					}
				}
				if name != "alpha" || mode == "retry" {
					if dispatch != nil {
						t.Fatal("dispute delivered to sibling")
					}
					if mode == "other_reject" && f.engine.calls == 2 {
						return rejectResult(name, "independent"), nil
					}
					return approveResult(name), nil
				}
				if dispatch == nil || dispatch.Disputes[0].FindingRef != id+"/1" {
					t.Fatal("missing dispute")
				}
				cp, err := store.LoadCheckpoint(ctx, f.lease.TaskID)
				if err != nil || cp == nil || cp.DisputeGuard == nil || cp.DisputeGuard.GateName != "alpha" || !automaticCheckpointHeld(cp) {
					t.Fatal("earlier gate cleared guard")
				}
				res := approveResult(name)
				if mode != "unanswered" {
					res.Results[0].DisputeAcknowledgements = []coreresult.DisputeAcknowledgement{{DisputeID: id + "/1", ReviewedHead: "reviewed-head", Resolution: coreresult.DisputeResolutionWithdrawn, Reason: "withdrawn"}}
				}
				return res, nil
			}
			runner := f.runner(false, nil)
			runner.SetCheckpointStore(store)
			err := runner.RunWorkflow(t.Context(), f.lease)
			if mode != "retry" {
				saves := store.snapshots()
				last := saves[len(saves)-1]
				if last.DisputeGuard != nil || automaticCheckpointHeld(&last) != (mode == "unanswered") {
					t.Fatalf("wrong post-audit guard or terminal hold in %s", mode)
				}
			}
			if !slices.Contains(f.trace.snapshot(), "enter:revising") || strings.Join(seen, ",") != "remote_check,alpha,revision-check,remote_check,alpha" || f.engine.calls != 2 {
				t.Fatalf("calls %v err=%v", seen, err)
			}
			if mode == "unanswered" || mode == "other_reject" {
				if err == nil || len(f.backend.events) != 1 || len(f.backend.results) != 0 {
					t.Fatalf("err=%v events=%+v", err, f.backend.events)
				}
				m := f.backend.events[0].Metadata
				if mode == "unanswered" && (m["gate_name"] != "alpha" || m["evaluation_id"] != id) || mode == "other_reject" && m["gate_name"] != "remote_check" {
					t.Fatalf("wrong source %+v", m)
				}
			} else if err != nil || len(f.backend.results) != 1 || f.backend.results[0].RevisionCount != 1 {
				t.Fatalf("err=%v results=%+v", err, f.backend.results)
			}
		})
	}
}

func TestAutomaticSequenceResume(t *testing.T) {
	for _, mode := range []string{"pass", "waive", "reject", "configured"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.lease.ExecutionID = "execution"
			yaml := autoPair
			if mode == "waive" {
				yaml = strings.Replace(yaml, "auto: true", "auto: true\n   on_unavailable: pass", 1)
			}
			if mode == "configured" {
				yaml = strings.Replace(yaml, "alpha, auto: true", "alpha, auto: true, value: 17", 1)
			}
			f.lease.Workflow.ProcessYAML = yaml
			f.lease.Contract.RevisionBudget = 0
			store := newInvocationStore("auto")
			f.gates.fn = func(_ context.Context, n []string, _ int) (*gate.RunResult, error) {
				if n[0] == "remote_check" {
					switch mode {
					case "waive":
						return nil, workflowContractUnavailable()
					case "reject":
						return rejectResult(n[0], "fix"), nil
					}
				}
				return approveResult(n[0]), nil
			}
			r := f.runner(false, nil)
			r.SetGateContextValidator(&contextObservation{})
			r.SetCheckpointStore(store)
			if err := r.RunWorkflow(t.Context(), f.lease); err != nil && mode != "reject" {
				t.Fatal(err)
			}
			ledger := map[string]executor.GateInvocation{}
			checked := 0
			for _, cp := range store.saved() {
				for _, inv := range cp.Invocations {
					ledger[inv.InvocationID] = inv
				}
				saved, err := restoreCompletionCheckpoint(&cp)
				if err != nil {
					t.Fatalf("restore: %v %s", err, cp.StageOutput)
				}
				if saved.auto == nil || len(saved.auto.Prefix) != 1 {
					continue
				}
				if mode == "waive" && (len(cp.PassedGates) != 0 || saved.evaluatedPass) {
					t.Fatal("waiver counted as pass")
				}
				cp.Invocations = nil
				for _, inv := range ledger {
					cp.Invocations = append(cp.Invocations, inv)
				}
				cp.WorkspacePath = t.TempDir()
				restart := newInvocationStore("auto")
				restart.add(cp)
				reporter := &rrRecordingBackend{resumeMockBackend: &resumeMockBackend{}}
				calls := 0
				gates := &wfMockGateRunner{fn: func(ctx context.Context, n []string, out gate.StageOutput) (*gate.RunResult, error) {
					calls++
					if n[0] != "alpha" || (out.Data.(WorkflowGateInput).Binding != nil) != (mode == "configured") {
						t.Fatalf("wrong replay %+v %+v", n, out)
					}
					return approveResult(n[0]), nil
				}}
				loop := newWorkerLoopForResume(reporter, gates, restart)
				loop.leaser.(*fixtureRenewalLeaser).savedRun = f.lease.Run
				err = loop.processCheckpoint(t.Context(), &cp)
				if mode == "reject" && (len(reporter.completeCalls) != 0 || len(reporter.escalateCalls) != 1 || reporter.escalateCalls[0].event.Reason != "GATE_REJECTED_ON_RESUME") {
					t.Fatalf("rejection lost: %+v", reporter)
				}
				if calls != 1 || len(reporter.records) != 1 || (err != nil) != (mode == "reject") {
					t.Fatalf("calls=%d rows=%v err=%v", calls, reporter.records, err)
				}
				checked++
			}
			if checked != 2 {
				t.Fatalf("want saves after A and before B, got %d", checked)
			}
		})
	}
}

// A waiver encountered during replay must survive the next interruption,
// including on a store with no invocation ledger.
func TestAutomaticReplayWaiverProgress(t *testing.T) {
	f := newWorkflowContractFixture(t)
	f.lease.ExecutionID = "execution"
	yaml := strings.Replace(autoPair, "alpha, auto: true", "alpha, auto: true, on_unavailable: pass", 1)
	f.lease.Workflow.ProcessYAML = strings.Replace(yaml, "\ngates: {", "\n - {transition: {from: inspect, to: done}, gate: last, auto: true}\ngates: {last: {}, ", 1)
	store := newRecordingCheckpointStore()
	runner := f.runner(false, nil)
	runner.SetCheckpointStore(store)
	if err := runner.RunWorkflow(t.Context(), f.lease); err != nil {
		t.Fatal(err)
	}
	saves := store.snapshots()
	if len(saves) != 3 {
		t.Fatalf("saves %d", len(saves))
	}
	cp := saves[0]
	cp.WorkspacePath = t.TempDir()
	for _, want := range []string{"alpha,last", "last"} {
		restart := newRecordingCheckpointStore()
		reporter := &rrRecordingBackend{resumeMockBackend: &resumeMockBackend{}}
		gates := &resumeCaptureGateRunner{fn: func(_ context.Context, n []string, _ gate.StageOutput) (*gate.RunResult, error) {
			if n[0] == "alpha" {
				return nil, workflowContractUnavailable()
			}
			return approveResult(n[0]), nil
		}}
		loop := newWorkerLoopForResume(reporter, gates, restart)
		loop.leaser.(*fixtureRenewalLeaser).savedRun = f.lease.Run
		if err := loop.processCheckpoint(t.Context(), &cp); err != nil {
			t.Fatal(err)
		}
		if strings.Join(gates.calls, ",") != want || len(reporter.completeCalls) != 1 {
			t.Fatalf("calls %v completions %v", gates.calls, reporter.completeCalls)
		}
		if want == "last" {
			break
		}
		if len(reporter.records) != 2 || reporter.records[0].PolicyAction != "pass" || reporter.records[0].Passed {
			t.Fatalf("records %+v", reporter.records)
		}
		saves = restart.snapshots()
		cp = saves[len(saves)-2]
		if len(cp.PassedGates) != 1 {
			t.Fatalf("waiver manufactured a result %+v", cp.PassedGates)
		}
	}
}

func TestAutomaticSequenceStopsOnPersistenceFailure(t *testing.T) {
	for _, audit := range []bool{true, false} {
		f := newWorkflowContractFixture(t)
		f.lease.Workflow.ProcessYAML = autoPair
		if audit {
			f.backend.auditErr = errors.New("audit refused")
		} else {
			f.store.saveErr = errors.New("save refused")
		}
		err := f.runner(false, nil).RunWorkflow(t.Context(), f.lease)
		if err == nil || f.gates.calls != 1 || len(f.backend.results) != 0 || len(f.backend.events) != 0 || len(f.backend.reasons) != 0 {
			t.Fatalf("audit=%t err=%v trace=%v", audit, err, f.trace.snapshot())
		}
	}
}

func TestAutomaticTerminalUnavailableHeld(t *testing.T) {
	f := newWorkflowContractFixture(t)
	f.lease.Workflow.ProcessYAML = autoPair
	f.backend.reportErr["escalate"] = errors.New("refused")
	f.gates.fn = func(_ context.Context, n []string, _ int) (*gate.RunResult, error) {
		if n[0] == "alpha" {
			return nil, workflowContractUnavailable()
		}
		return approveResult(n[0]), nil
	}
	err := f.runner(false, nil).RunWorkflow(t.Context(), f.lease)
	cp := f.store.get(f.lease.TaskID)
	if err == nil || cp == nil || !automaticCheckpointHeld(cp) || len(f.backend.records) != 2 {
		t.Fatalf("err=%v trace=%v", err, f.trace.snapshot())
	}
	if _, err := restoreCompletionCheckpoint(cp); err == nil {
		t.Fatal("terminal gate replayable after report refusal")
	}
}
