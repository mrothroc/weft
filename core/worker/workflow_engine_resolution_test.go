package worker

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func TestWorkflowEngineResolutionTypedRefusal(t *testing.T) {
	for _, name := range []string{"missing-engine", ""} {
		_, err := resolvedStageSettings(&executor.TaskLease{RequiredEngine: name}, (*process.ExecutionSettings)(nil))
		var coded interface{ ReasonCode() string }
		want := "STAGE_ENGINE_UNAVAILABLE"
		if name == "" {
			want = "EXECUTOR_REQUIRED"
		}
		if !errors.As(err, &coded) || coded.ReasonCode() != want {
			t.Errorf("engine %q wanted %s, got %T: %v", name, want, err, err)
		}
	}
}

func TestStageEngineCauseSurvivesEscalationFinishRun(t *testing.T) {
	for _, cause := range []error{
		&executor.EngineUnavailableError{Engine: "missing-engine"},
		&executor.ExecutorRequiredError{Available: []string{"available"}},
	} {
		t.Run(cause.(interface{ ReasonCode() string }).ReasonCode(), func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			runner := f.runner(false, nil)
			ctx := t.Context()
			workspace, err := runner.provisioner.Provision(ctx, executor.ProvisionOptsFromLease(*f.lease))
			if err != nil {
				t.Fatal(err)
			}
			runner.revisionBudget = executor.NewRevisionBudget(1)
			runner.finalizer = runner.newFinalizer(ctx, f.lease)
			runner.finalizer.SetWorkspace(workspace)
			err = runner.stageExecutionError(ctx, f.lease, workspace, "inspect", errors.Join(continuity(executor.StageEngineUnavailable), cause))
			err = runner.finalizer.FinishRun(ctx, err)
			if !errors.Is(err, cause) {
				t.Errorf("FinishRun lost typed engine cause: %v", err)
			}
			var handled *executor.HandledRunError
			var unavailable *executor.EngineUnavailableError
			var required *executor.ExecutorRequiredError
			hasEngineCause := errors.As(err, &unavailable) || errors.As(err, &required)
			if !errors.As(err, &handled) || handled.Reason != "workflow escalated" || !hasEngineCause {
				t.Errorf("escalation classification and engine cause must survive together: %v", err)
			}
			f.trace.wantReports(t, "escalate")
		})
	}
}
