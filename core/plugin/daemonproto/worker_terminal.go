package daemonproto

import (
	"encoding/json"
	"wefthq.dev/weft/core/executor"
)

const (
	MethodWorkerComplete = "worker_complete"
	MethodWorkerFail     = "worker_fail"
	MethodWorkerEscalate = "worker_escalate"
)

// WorkerCompleteParams is the worker_complete request.
type WorkerCompleteParams struct {
	WorkerExecutionBinding
	LeaseToken string             `json:"lease_token"`
	Result     executor.RunResult `json:"result"`
}

// WorkerFailParams is the worker_fail request.
type WorkerFailParams struct {
	ProcessDrain *ProcessDrain `json:"process_drain,omitempty"`
	WorkerExecutionBinding
	LeaseToken string `json:"lease_token"`
	Reason     string `json:"reason"`
}

// WorkerEscalateParams is the worker_escalate request.
type WorkerEscalateParams struct {
	ProcessDrain *ProcessDrain `json:"process_drain,omitempty"`
	WorkerExecutionBinding
	LeaseToken string                   `json:"lease_token"`
	Event      executor.EscalationEvent `json:"event"`
}

// DecodeWorkerCompleteParams decodes the operation's request and requires lease_token.
func DecodeWorkerCompleteParams(raw json.RawMessage) (WorkerCompleteParams, error) {
	var p WorkerCompleteParams
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return WorkerCompleteParams{}, err
	}
	if p.LeaseToken == "" {
		return WorkerCompleteParams{}, Error(CodeInvalidParams, "worker_complete requires lease_token")
	}
	if evidence := p.Result.ExecutionEvidence; evidence != nil {
		if err := evidence.Validate(); err != nil {
			return WorkerCompleteParams{}, Error(CodeInvalidParams, err.Error())
		}
	}
	return p, nil
}

// DecodeWorkerFailParams decodes the operation's request and requires lease_token.
func DecodeWorkerFailParams(raw json.RawMessage) (WorkerFailParams, error) {
	var p WorkerFailParams
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return WorkerFailParams{}, err
	}
	if p.LeaseToken == "" {
		return WorkerFailParams{}, Error(CodeInvalidParams, "worker_fail requires lease_token")
	}
	if err := validateProcessDrainMemberWith(raw, DecodeWorkerFailProcessDrain); err != nil {
		return p, err
	}
	return p, nil
}

// DecodeWorkerEscalateParams decodes the operation's request and requires lease_token.
func DecodeWorkerEscalateParams(raw json.RawMessage) (WorkerEscalateParams, error) {
	var p WorkerEscalateParams
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return WorkerEscalateParams{}, err
	}
	if p.LeaseToken == "" {
		return WorkerEscalateParams{}, Error(CodeInvalidParams, "worker_escalate requires lease_token")
	}
	if err := validateProcessDrainMember(raw); err != nil {
		return p, err
	}
	return p, nil
}

func validateProcessDrainMember(raw json.RawMessage) error {
	return validateProcessDrainMemberWith(raw, DecodeProcessDrain)
}

func validateProcessDrainMemberWith(raw json.RawMessage, decode func(json.RawMessage) (ProcessDrain, error)) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return err
	}
	if member, present := object["process_drain"]; present {
		if _, err := decode(member); err != nil {
			return Error(CodeInvalidParams, "invalid process_drain evidence")
		}
	}
	return nil
}
