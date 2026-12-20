package worker

import (
	"encoding/json"
	"wefthq.dev/weft/core/executor"
)

func recordRunMode(lease *executor.TaskLease) string {
	if lease.Workflow == nil {
		return "no-workflow"
	}
	return "workflow"
}
func buildRunObservation(lease *executor.TaskLease, d *runExecutionDeps, err error) RunObservation {
	observation := RunObservation{RunID: lease.Run.RunID, Attempt: lease.Run.Attempt, Mode: recordRunMode(lease), Failures: d.session.Failures()}
	if lease.Workflow == nil {
		observation.GateNames = append([]string(nil), lease.Contract.GateNames...)
		observation.GateRosterSource = "contract"
	} else {
		observation.GateRosterSource = "unobserved"
	}
	observation.RunStartedAt, observation.Events = d.session.Observation()
	if d.workflow != nil && d.workflow.stageProvenance != nil {
		observation.StageProvenance = d.workflow.stageProvenance.snapshot()
	}
	if d.finalizer != nil {
		observation.UncommittedSnapshot = d.finalizer.SnapshotObservation()
		observation.LeaseBranchDisposition = d.finalizer.LeaseBranchObservation()
	}
	for _, receipt := range observation.Events {
		if lease.Workflow != nil && receipt.Event != nil && receipt.Event.Kind == "gate_evaluation" {
			var record executor.GateEvaluationRecord
			if json.Unmarshal(receipt.Event.Payload, &record) == nil && record.GateName != "" {
				found := false
				for _, name := range observation.GateNames {
					if name == record.GateName {
						found = true
					}
				}
				if !found {
					observation.GateNames = append(observation.GateNames, record.GateName)
				}
				observation.GateRosterSource = "evaluations"
			}
		}
		if receipt.Event == nil || receipt.Event.Kind != "terminal_outcome" {
			continue
		}
		var payload executor.TerminalPayload
		if json.Unmarshal(receipt.Event.Payload, &payload) == nil {
			observation.Terminal = executor.TerminalReceipt{Kind: payload.Kind, Attempted: true, Confirmed: receipt.Accepted, Err: err}
		}
	}
	return observation
}
