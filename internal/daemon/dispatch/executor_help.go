package dispatch

import (
	"errors"
	"strings"

	"wefthq.dev/weft/core/executor"
)

// LocalExecutorSelectionHelp is shared by the MCP schema and CLI flag help.
const LocalExecutorSelectionHelp = "For local pool and ad hoc dispatch, an explicit executor wins; otherwise daemon.yaml default_executor selects a registered executor (refusing if unavailable), or, without a default, exactly one automatic inventory executor is selected and zero or several require an executor."

// Keep only the first refusal in the error chain. A second workflow error
// would take precedence over EXECUTOR_REQUIRED in the public diagnostic.
type missingDispatchInputs struct {
	cause  error
	remedy string
}

func (e *missingDispatchInputs) Unwrap() error { return e.cause }
func (e *missingDispatchInputs) Error() string {
	if _, ok := e.cause.(*executor.ExecutorRequiredError); ok {
		return executor.ExecutorRequired + ": " + e.remedy
	}
	return workflowRequiredReason + ": " + e.remedy
}

func (p *PreparedDispatch) missingInputs(engine *executor.ExecutorRequiredError, wf *executor.WorkflowSpec, workflowErr error) error {
	if workflowErr != nil {
		var absent *WorkflowRequiredError
		if !errors.As(workflowErr, &absent) || absent.cause != nil || absent.diagnostic != "" {
			return workflowErr
		}
	}
	primary := workflowErr
	var steps []string
	if engine != nil {
		primary = engine
		names := availableExecutorDetail(engine.Available, nil)
		steps = append(steps, "Supply --executor (available executors: "+names+").")
	}
	if p.input.Model == "" && p.mayNeedModel(engine, wf) {
		steps = append(steps, "Supply --model if a native session stage lacks a configured model.")
	}
	if workflowErr != nil {
		steps = append(steps, workflowRequiredRemedy)
	}
	if len(steps) == 1 {
		return primary
	}
	return &missingDispatchInputs{primary, strings.Join(steps, " ")}
}

// Before provider entry mapping we can only offer conditional advice.
// Never commit a hypothetical selection to the prepared dispatch.
func (p *PreparedDispatch) mayNeedModel(engine *executor.ExecutorRequiredError, wf *executor.WorkflowSpec) bool {
	defaults := p.config.ExecutorDefaults
	if wf == nil {
		if engine != nil {
			return true
		}
		d := defaults[p.input.Executor]
		return executor.NativeSessionAdapter(d.Adapter) && d.Model == ""
	}
	def, err := wf.EffectiveDefinition()
	if err != nil {
		return false
	}
	start, end := wf.StartState, wf.TargetState
	if r := p.input.StageRange; r != nil {
		start, end = r.Entry, r.End
	}
	for _, name := range engine.Available {
		contract := executionSettingsContract(wf, def, name, p.input.ExecutorOptions, defaults)
		if contract.ExecutionSettingsVersion == 0 {
			continue
		}
		lease := executor.TaskLease{RequiredEngine: name, Contract: contract}
		if executor.CheckStageModels(def, start, end, lease) != nil {
			return true
		}
	}
	return false
}
