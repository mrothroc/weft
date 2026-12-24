package stdio

import (
	"encoding/json"
	"fmt"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// validActions is the set of event actions the protocol recognizes from executors.
var validActions = map[executor.Action]bool{
	executor.ActionProgress: true,
	executor.ActionComplete: true,
	executor.ActionFailed:   true,
	executor.ActionEscalate: true,
}

// taskIDMismatchError reports an executor event whose task_id differs from the
// dispatched task. It is a typed error so the read loop can distinguish a
// task_id mismatch — which is terminal — from a skippable protocol violation.
type taskIDMismatchError struct {
	Dispatched string
	Event      string
}

func (e *taskIDMismatchError) Error() string {
	return fmt.Sprintf("event task_id %q does not match dispatched task %q", e.Event, e.Dispatched)
}

// checkTaskID enforces the dispatched task identity. An empty dispatched ID is
// a taskless run with no task to mismatch, so any non-empty event task_id is
// accepted there; an empty event task_id is refused per action before this.
func checkTaskID(dispatched, event string) error {
	if dispatched == "" || event == dispatched {
		return nil
	}
	return &taskIDMismatchError{Dispatched: dispatched, Event: event}
}

// parseAndValidate deserializes a JSON line into a protocol event.
// It rejects unknown action types and validates required fields.
// Returns (nil, nil) for empty/whitespace lines.
// Returns (nil, error) for protocol violations.
func parseAndValidate(line []byte, taskID string) (executor.Event, error) {
	// Skip empty lines.
	if len(line) == 0 {
		return nil, nil
	}

	var env executor.MessageEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return nil, fmt.Errorf("malformed JSON: %w", err)
	}

	// Reject unknown event types.
	if !validActions[env.Action] {
		return nil, fmt.Errorf("unknown action %q", env.Action)
	}

	switch env.Action {
	case executor.ActionProgress:
		var pe executor.ProgressEvent
		if err := json.Unmarshal(line, &pe); err != nil {
			return nil, fmt.Errorf("parsing progress event: %w", err)
		}
		if pe.TaskID == "" {
			return nil, fmt.Errorf("progress event missing required field task_id")
		}
		if err := checkTaskID(taskID, pe.TaskID); err != nil {
			return nil, err
		}
		if pe.Percentage < 0 || pe.Percentage > 100 {
			return nil, fmt.Errorf("progress event percentage %d out of range [0,100]", pe.Percentage)
		}
		return pe, nil

	case executor.ActionComplete:
		var ce executor.CompleteEvent
		if err := json.Unmarshal(line, &ce); err != nil {
			return nil, fmt.Errorf("parsing complete event: %w", err)
		}
		if ce.TaskID == "" {
			return nil, fmt.Errorf("complete event missing required field task_id")
		}
		if err := checkTaskID(taskID, ce.TaskID); err != nil {
			return nil, err
		}
		return ce, nil

	case executor.ActionFailed:
		var fe executor.FailedEvent
		if err := json.Unmarshal(line, &fe); err != nil {
			return nil, fmt.Errorf("parsing failed event: %w", err)
		}
		if fe.TaskID == "" {
			return nil, fmt.Errorf("failed event missing required field task_id")
		}
		if err := checkTaskID(taskID, fe.TaskID); err != nil {
			return nil, err
		}
		if fe.Reason == "" {
			return nil, fmt.Errorf("failed event missing required field reason")
		}
		problem, status := cliexec.DecodeEnvironmentProblem(fe.Reason)
		switch status {
		case cliexec.EnvironmentProblemFound:
			fe.Reason = problem.FailureReason()
			fe.Err = &coreexecutor.EnvironmentProblemError{Problem: problem}
		case cliexec.EnvironmentProblemMalformed:
			fe.Reason = cliexec.MalformedEnvironmentProblemFailedEvent(fe.TaskID).Reason
			fe.Err = nil
		}
		return fe, nil

	case executor.ActionEscalate:
		var ee executor.EscalateEvent
		if err := json.Unmarshal(line, &ee); err != nil {
			return nil, fmt.Errorf("parsing escalate event: %w", err)
		}
		if ee.TaskID == "" {
			return nil, fmt.Errorf("escalate event missing required field task_id")
		}
		if err := checkTaskID(taskID, ee.TaskID); err != nil {
			return nil, err
		}
		if ee.Question == "" {
			return nil, fmt.Errorf("escalate event missing required field question")
		}
		return ee, nil
	}

	return nil, fmt.Errorf("unhandled action %q", env.Action)
}
