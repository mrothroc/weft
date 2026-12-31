//go:build darwin || linux

package pluginserver

import (
	"context"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

type budgetGate struct{}

func (budgetGate) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	return nil, &executor.GateRunBudgetError{Gate: names[0], Effective: time.Hour, Required: time.Hour, Remaining: time.Minute}
}

func TestAdhocGateBudgetRecovery(t *testing.T) {
	testAdhocTaskBackedDispatchWithRelease(t, adhocDispatchControl{process: taskBackedWorkflowFixture, fix: func(f *coordFixture, deps dispatch.Deps, in dispatch.DispatchInput, _ *adhocPolicyEngine) {
		ctx := execproc.WithProcessIdentityProbe(t.Context(), singleProcessProbe{})
		caps := deps.Adhoc.Capabilities.(runcomposition.Capabilities)
		caps.Gates = budgetGate{}
		deps.Adhoc.Capabilities = caps
		first, err := dispatch.NewService(deps).Dispatch(ctx, in)
		d := dispatch.DiagnoseAdhoc(first, err)
		task, readErr := f.store.GetTask(ctx, f.task)
		wantCommand := `weft tasks update --task-id=` + f.task + ` --status=todo --agent-id="$(id -un)" --reason='Run budget exhausted before gate evaluation'`
		if readErr != nil || task.Status != model.TaskStatusBlocked || task.ClaimedBy != "" || task.LockedBy != "" || d == nil || d.Details["restore_command"] != wantCommand || !strings.Contains(d.NextStep, wantCommand) {
			t.Fatalf("task=%+v read=%v diagnostic=%+v err=%v", task, readErr, d, err)
		}
		svc := service.NewTaskService(service.DepsFromFullStore(f.store))
		if _, err := svc.TransitionTask(ctx, f.task, service.TaskTransitionCommand{Status: model.TaskStatusTodo, ChangedBy: "fixture", Reason: "Run budget exhausted before gate evaluation"}); err != nil {
			t.Fatal(err)
		}
		caps.Gates = fixGate{}
		deps.Adhoc.Capabilities = caps
		second, err := dispatch.NewService(deps).Dispatch(ctx, in)
		if err != nil || first.RunID == second.RunID || first.Result == nil || second.Result == nil || first.Result.RefName == second.Result.RefName {
			t.Fatalf("retry %s -> %s: %v", first.RunID, second.RunID, err)
		}
	}}, true, false)
}

func TestAdhocGateBudgetApprovedRetry(t *testing.T) {
	const body = `process: {name: coordination-fixture}
initial: todo
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: ready_for_implementation, claimable: true, claim_target: claimed}
 - {name: claimed}
 - name: needs_design
   executor_action: design
   outputs: [{name: result, path: .weft/artifacts/result.md}]
   artifact_hook: {version: 1, handler: design.store_review}
 - {name: in_progress, executor_action: implement}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: escalated, terminal: true, terminal_kind: failure}
transitions:
 - {from: ready_for_implementation, to: [claimed]}
 - {from: needs_design, to: [claimed, ready_for_implementation]}
 - {from: todo, to: [claimed, needs_design]}
 - {from: claimed, to: [in_progress]}
 - {from: in_progress, to: [completed]}
 - {from: completed, to: [todo]}
gate_bindings:
 - {transition: {from: in_progress, to: completed}, gate: check, auto: true}
gates: {check: {}}
universal_transitions: [escalated]
preconditions:
 - transition: {from: claimed, to: in_progress}
   check: approved_design_if_required
`
	testAdhocTaskBackedDispatchWithRelease(t, adhocDispatchControl{process: body, fix: func(f *coordFixture, deps dispatch.Deps, in dispatch.DispatchInput, _ *adhocPolicyEngine) {
		ctx := execproc.WithProcessIdentityProbe(t.Context(), singleProcessProbe{})
		svc := service.NewTaskService(service.DepsFromFullStore(f.store))
		change := func(s model.TaskStatus) {
			if _, err := svc.TransitionTask(ctx, f.task, service.TaskTransitionCommand{Status: s, Force: true}); err != nil {
				t.Fatal(err)
			}
		}
		change(model.TaskStatusNeedsDesign)
		seedBridgeDesignApproval(t, f.store, svc, f.task, "previous-author", model.DesignApprovalAttestation)
		change(model.TaskStatusTodo)
		proof := readApprovedProof(t, f)

		deps.Adhoc.ClaimReporting = true
		deps.Adhoc.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
		deps.BootConfig.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture", Model: "local"}}
		caps := deps.Adhoc.Capabilities.(runcomposition.Capabilities)
		caps.Gates = budgetGate{}
		caps.ArtifactContract = func(context.Context) error { return nil }
		deps.Adhoc.Capabilities = caps

		first, err := dispatch.NewService(deps).Dispatch(ctx, in)
		d := dispatch.DiagnoseAdhoc(first, err)
		task, readErr := f.store.GetTask(ctx, f.task)
		if readErr != nil || task.Status != model.TaskStatusReadyForImplementation || task.ClaimedBy != "" || task.LockedBy != "" || d == nil || d.ReasonCode != executor.GateRunBudgetReason {
			t.Fatalf("task=%+v read=%v diagnostic=%+v err=%v", task, readErr, d, err)
		}
		caps.Gates = fixGate{}
		deps.Adhoc.Capabilities = caps
		second, err := dispatch.NewService(deps).Dispatch(ctx, in)
		if err != nil || first.RunID == second.RunID || readApprovedProof(t, f) != proof {
			t.Fatalf("retry %s -> %s: %v", first.RunID, second.RunID, err)
		}
	}}, true, false)
}
