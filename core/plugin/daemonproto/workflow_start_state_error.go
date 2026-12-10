package daemonproto

import (
	"errors"

	"wefthq.dev/weft/core/plugin/transport"
)

// WorkflowStartUnavailableError means the provider is temporarily unable to
// answer. Message is public; Err is retained locally and is never serialized.
type WorkflowStartUnavailableError struct {
	Message string
	Err     error
}

func (e *WorkflowStartUnavailableError) Error() string {
	if e == nil || e.Message == "" {
		return "workflow start provider unavailable"
	}
	return e.Message
}

func (e *WorkflowStartUnavailableError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// WorkflowStartTaskNotFoundError is a definitive missing-task answer, distinct
// from a mapping decline or an absent method. It never requests a retry.
type WorkflowStartTaskNotFoundError struct {
	Message string
	Err     error
}

func (e *WorkflowStartTaskNotFoundError) Error() string {
	if e == nil || e.Message == "" {
		return "workflow start task not found"
	}
	return e.Message
}

func (e *WorkflowStartTaskNotFoundError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// EncodeWorkflowStartStateError encodes only the two public typed failures.
// Unknown errors and existing protocol envelopes pass through unchanged.
func EncodeWorkflowStartStateError(err error) error {
	var unavailable *WorkflowStartUnavailableError
	if errors.As(err, &unavailable) && unavailable != nil {
		return ErrorWithKind(CodeWorkflowStartUnavailable, unavailable.Error(), ErrorKindWorkflowStartUnavailable)
	}
	var missing *WorkflowStartTaskNotFoundError
	if errors.As(err, &missing) && missing != nil {
		return ErrorWithKind(CodeWorkflowStartTaskNotFound, missing.Error(), ErrorKindWorkflowStartTaskNotFound)
	}
	return err
}

// DecodeWorkflowStartStateError accepts exact code/kind pairs, preserving the
// complete routed cause. Bare NOT_FOUND and malformed/unknown pairs stay unknown.
func DecodeWorkflowStartStateError(err error) error {
	var unavailable *WorkflowStartUnavailableError
	var missing *WorkflowStartTaskNotFoundError
	if errors.As(err, &unavailable) || errors.As(err, &missing) {
		return err
	}
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire == nil {
		return err
	}
	kind, _ := wire.Details[ErrorKindDetailKey].(string)
	switch {
	case wire.Code == CodeWorkflowStartUnavailable && kind == ErrorKindWorkflowStartUnavailable:
		return &WorkflowStartUnavailableError{Message: wire.Message, Err: err}
	case wire.Code == CodeWorkflowStartTaskNotFound && kind == ErrorKindWorkflowStartTaskNotFound:
		return &WorkflowStartTaskNotFoundError{Message: wire.Message, Err: err}
	default:
		return err
	}
}
