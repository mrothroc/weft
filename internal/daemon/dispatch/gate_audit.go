package dispatch

import (
	"fmt"
	"maps"
	"slices"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
)

const ReasonGateAuditCapabilityRequired = "dispatch_gate_audit_capability_required"

// GateAuditCapabilityRequiredError identifies the invocation whose effort
// cannot be represented by the bound daemon's gate audit schema.
type GateAuditCapabilityRequiredError struct {
	Stage, Capability string
	cause             error
}

func (e *GateAuditCapabilityRequiredError) ReasonCode() string {
	return ReasonGateAuditCapabilityRequired
}
func (e *GateAuditCapabilityRequiredError) Unwrap() error { return e.cause }
func (e *GateAuditCapabilityRequiredError) Error() string {
	return fmt.Sprintf("stage %q records effort on a gated transition and requires provider capability %s", e.Stage, e.Capability)
}

// Both placements share the daemon binding captured in AdhocDeps. A pool
// without a declared profile gets the strict v1 projection.
func (s *Service) checkGateAudit(wf *executor.WorkflowSpec, placement, engine string, contract executor.TaskContract, plan *worker.WorkflowRangePlan) error {
	if wf == nil || wf.ProcessYAML == "" || !contract.StagedVersion() {
		return nil
	}
	var audit daemonproto.GateAuditProfile
	if s.deps.Adhoc != nil {
		audit = s.deps.Adhoc.GateAudit
	}
	def, err := wf.EffectiveDefinition()
	if err != nil {
		return err
	}
	if len(def.GateBindings) == 0 {
		return nil
	}
	profile, _ := executor.BuiltinPlacementExecutionProfile(placement)
	entry, target, err := worker.ResolveWorkflowExecutionBounds(*wf, def, profile, contract, plan)
	if err != nil {
		return err
	}

	// Cover all declared branches, even beyond opaque artifact hooks. The
	// worker also knows about rewinds to otherwise unvisited predecessors.
	stages := make(map[string]*process.ExecutionSettings)
	for _, stage := range artifactReadinessStages(def, entry, target, plan) {
		stages[stage.Name] = stage.Execution
	}
	if executable, err := worker.ExecutableStages(*wf, def, profile, contract, plan); err == nil {
		for _, stage := range executable {
			stages[stage.Name] = stage.Execution
		}
	}
	hasGate := workGatePredicate(def, plan)
	base := executor.TaskLease{RequiredEngine: engine, Contract: contract}
	for _, name := range slices.Sorted(maps.Keys(stages)) {
		if !hasGate(name) {
			continue
		}
		stage, err := executor.ResolveExecution(base, stages[name])
		if err != nil {
			// As in CheckStageModels, engine selection has its own diagnostics.
			if executor.IsEngineSelectionError(err) {
				continue
			}
			return err
		}
		invocation := executor.TaskLease{StageExecution: stage}
		if effort := invocation.StageEffort(); effort != "" {
			_, err = audit.Project(executor.GateEvaluationRecord{SchemaVersion: executor.GateEvaluationSchemaVersion, Effort: effort})
			if err != nil {
				return &GateAuditCapabilityRequiredError{Stage: name, Capability: daemonproto.CapabilityGateEvaluationV2, cause: err}
			}
		}
	}
	return nil
}

// Match the invocation that supplies the audit in worker.selectWorkflowWorkGate.
// A two-hop gate uses this invocation only across a non-work intermediate.
// A compiled range limits both hops to the corridor.
func workGatePredicate(def *process.ProcessDefinition, plan *worker.WorkflowRangePlan) func(string) bool {
	edges := def.Transitions
	if plan != nil {
		edges = make(map[string][]string)
		for i := 1; i < len(plan.States); i++ {
			edges[plan.States[i-1]] = plan.States[i : i+1]
		}
	}
	type edge struct{ from, to string }
	bound := make(map[edge]bool)
	for _, b := range def.GateBindings {
		bound[edge{b.From, b.To}] = true
	}
	sm := process.NewStateMachine(def)
	direct := func(from string) bool {
		for _, to := range edges[from] {
			if bound[edge{from, to}] && sm.IsLegalTransition(from, to) {
				return true
			}
		}
		return false
	}
	return func(from string) bool {
		if direct(from) {
			return true
		}
		for _, mid := range edges[from] {
			if sm.IsLegalTransition(from, mid) && direct(mid) {
				return def.States[mid].ExecutorAction == ""
			}
		}
		return false
	}
}

// checkAdhocGateAudit applies the admission-time gate audit check to a
// task-backed ad hoc dispatch. It completes the contract's model and
// revision budget first, as the check evaluates the contract the run will use.
func (s *Service) checkAdhocGateAudit(p *PreparedDispatch, contract *executor.TaskContract) error {
	if p.input.TaskID == "" {
		return nil
	}
	contract.Model = p.input.Model
	contract.RevisionBudget = adhocRevisionBudget
	return s.checkGateAudit(p.workflow, "adhoc", p.input.Executor, *contract, p.rangePlan)
}
