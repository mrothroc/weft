package executor

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// ExecutionEvidence carries observations bound to one admitted execution.
type ExecutionEvidence struct {
	Version         int                           `json:"version"`
	RunID           string                        `json:"run_id"`
	ExecutionID     string                        `json:"execution_id"`
	LeaseGeneration string                        `json:"lease_generation"`
	Engine          string                        `json:"engine"`
	Invocations     []ExecutionEvidenceInvocation `json:"invocations"`
}

// ExecutionEvidenceInvocation describes one engine invocation. A nil count
// means the observation is unknown and cannot be submitted as v1 evidence.
type ExecutionEvidenceInvocation struct {
	StageID               string  `json:"stage_id"`
	InvocationID          string  `json:"invocation_id"`
	SuccessfulCompletions *uint32 `json:"successful_completions"`
	FailureCode           string  `json:"failure_code,omitempty"`
}

// BuildExecutionEvidence fills acquisition correlation from the host binding.
func BuildExecutionEvidence(binding LeaseBinding, engine string, invocations []ExecutionEvidenceInvocation) (*ExecutionEvidence, error) {
	evidence := &ExecutionEvidence{
		Version: ExecutionEvidenceVersion, RunID: binding.Run.RunID, ExecutionID: binding.ExecutionID,
		LeaseGeneration: binding.Lease.Generation, Engine: engine, Invocations: invocations,
	}
	if err := evidence.Validate(); err != nil {
		return nil, err
	}
	return evidence, nil
}

func (e ExecutionEvidence) Validate() error {
	if e.Version != ExecutionEvidenceVersion {
		return errors.New("unsupported execution evidence version")
	}
	for _, field := range []struct{ name, value string }{
		{"run_id", e.RunID}, {"execution_id", e.ExecutionID}, {"lease_generation", e.LeaseGeneration}, {"engine", e.Engine},
	} {
		if field.value == "" || !utf8.ValidString(field.value) {
			return fmt.Errorf("execution evidence requires valid %s", field.name)
		}
	}
	if len(e.Invocations) < 1 || len(e.Invocations) > 32 {
		return errors.New("execution evidence requires 1 to 32 invocations")
	}
	for i, inv := range e.Invocations {
		if !validExecutionEvidenceID(inv.StageID) || !validExecutionEvidenceID(inv.InvocationID) {
			return fmt.Errorf("execution evidence invocation %d requires valid stage and invocation IDs", i)
		}
		if inv.SuccessfulCompletions == nil {
			return fmt.Errorf("execution evidence invocation %d requires successful_completions", i)
		}
		switch inv.FailureCode {
		case "", EvidenceProviderAuth, EvidenceProviderUnavailable, EvidenceZeroCompletions, EvidenceUnavailable:
		default:
			return fmt.Errorf("execution evidence invocation %d has an invalid failure_code", i)
		}
	}
	return nil
}

func validExecutionEvidenceID(value string) bool {
	return len(value) >= 1 && len(value) <= 128 && utf8.ValidString(value)
}

func (e ExecutionEvidence) validateBinding(binding LeaseBinding) error {
	if err := e.Validate(); err != nil {
		return err
	}
	if e.RunID != binding.Run.RunID || e.ExecutionID != binding.ExecutionID || e.LeaseGeneration != binding.Lease.Generation {
		return errors.New("execution evidence does not match the captured grant")
	}
	return nil
}
