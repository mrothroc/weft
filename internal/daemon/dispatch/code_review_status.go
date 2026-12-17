package dispatch

import (
	"encoding/json"

	"wefthq.dev/weft/core/executor"
)

// CodeReviewStatusNotPerformed says a run reached its outcome after the code
// review gate was unavailable and policy allowed the run to continue without a
// verdict. No reviewer served the gate.
const CodeReviewStatusNotPerformed = "not_performed"

// CodeReviewStatus reports the factual code-review result for host-rendered run
// surfaces. A recorded verdict wins; an unavailable evaluation waived by policy
// with no verdict at all reports not_performed. Absent or unrelated gate
// evaluations leave the status empty rather than inventing a review fact.
func CodeReviewStatus(records []executor.GateEvaluationRecord) string {
	notPerformed := false
	for _, record := range records {
		if record.GateName != "code_review" {
			continue
		}
		switch record.Outcome {
		case executor.GateEvaluationOutcomePassed, executor.GateEvaluationOutcomeRejected:
			return ""
		case executor.GateEvaluationOutcomeUnavailable:
			if record.PolicyAction == "pass" {
				notPerformed = true
			}
		}
	}
	if notPerformed {
		return CodeReviewStatusNotPerformed
	}
	return ""
}

// CodeReviewStatusFromEvents decodes frozen gate-evaluation events into records
// and reports the same status as CodeReviewStatus.
func CodeReviewStatusFromEvents(events []executor.EventReceipt) string {
	var records []executor.GateEvaluationRecord
	for _, receipt := range events {
		if receipt.Event == nil || receipt.Event.Kind != "gate_evaluation" {
			continue
		}
		var record executor.GateEvaluationRecord
		if json.Unmarshal(receipt.Event.Payload, &record) == nil {
			records = append(records, record)
		}
	}
	return CodeReviewStatus(records)
}

// CodeReviewStatus reports the code-review status observed in this dispatch.
func (out DispatchOutcome) CodeReviewStatus() string {
	if out.Observation == nil {
		return ""
	}
	return CodeReviewStatusFromEvents(out.Observation.Events)
}
