package daemonproto

import (
	"errors"
	"fmt"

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

// WorkflowEntryDeclinedError carries a provider-certified alternative.
// ApprovedRevision is opaque and present only for a refused approved resume.
type WorkflowEntryDeclinedError struct {
	EntryState, WorkingEntryState, ApprovedRevision string
	Err                                             error
}

func (e *WorkflowEntryDeclinedError) Error() string {
	if e == nil {
		return "workflow entry declined"
	}
	revision := ""
	if e.ApprovedRevision != "" {
		revision = fmt.Sprintf(" for approved revision %q", e.ApprovedRevision)
	}
	return fmt.Sprintf("cannot enter %q%s. Use %q", e.EntryState, revision, e.WorkingEntryState)
}
func (e *WorkflowEntryDeclinedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *WorkflowEntryDeclinedError) valid() bool {
	return adhocID(e.EntryState) && adhocID(e.WorkingEntryState) && (e.ApprovedRevision == "" || adhocID(e.ApprovedRevision))
}

// EncodeWorkflowStartStateError encodes the public typed failures.
// Unknown errors and existing protocol envelopes pass through unchanged.
func EncodeWorkflowStartStateError(err error) error {
	var entry *WorkflowEntryDeclinedError
	if errors.As(err, &entry) && entry != nil {
		if !entry.valid() {
			return Error(CodeInternal, "invalid workflow entry refusal")
		}
		pe := ErrorWithKindAndReason(CodeWorkflowStartDeclined, entry.Error(), ErrorKindWorkflowStartDeclined, DeclineReasonEntryNotAdmitted)
		pe.Details["entry_state"] = entry.EntryState
		pe.Details["working_entry_state"] = entry.WorkingEntryState
		if entry.ApprovedRevision != "" {
			pe.Details["approved_revision"] = entry.ApprovedRevision
		}
		return pe
	}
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
	var entry *WorkflowEntryDeclinedError
	if errors.As(err, &entry) || errors.As(err, &unavailable) || errors.As(err, &missing) {
		return err
	}
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire == nil {
		return err
	}
	kind, _ := wire.Details[ErrorKindDetailKey].(string)
	switch {
	case wire.Code == CodeWorkflowStartDeclined && kind == ErrorKindWorkflowStartDeclined && wire.Details[DeclineReasonDetailKey] == DeclineReasonEntryNotAdmitted:
		state, _ := wire.Details["entry_state"].(string)
		working, _ := wire.Details["working_entry_state"].(string)
		revision, _ := wire.Details["approved_revision"].(string)
		if _, ok := wire.Details["approved_revision"]; ok && revision == "" {
			return err
		}
		entry = &WorkflowEntryDeclinedError{EntryState: state, WorkingEntryState: working, ApprovedRevision: revision, Err: err}
		if !entry.valid() {
			return err
		}
		return entry
	case wire.Code == CodeWorkflowStartUnavailable && kind == ErrorKindWorkflowStartUnavailable:
		return &WorkflowStartUnavailableError{Message: wire.Message, Err: err}
	case wire.Code == CodeWorkflowStartTaskNotFound && kind == ErrorKindWorkflowStartTaskNotFound:
		return &WorkflowStartTaskNotFoundError{Message: wire.Message, Err: err}
	default:
		return err
	}
}
