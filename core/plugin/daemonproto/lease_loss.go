package daemonproto

import (
	"context"
	"errors"
	"fmt"
	"time"

	"encoding/json"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

const (
	CodeLeaseLost     = "LEASE_LOST"
	CodeLeaseExpired  = "LEASE_EXPIRED"
	CodeLeaseNotFound = "LEASE_NOT_FOUND"
)

const MethodWorkerLeaseLost = "worker_lease_lost"

// CodeLossReportUnavailable is additive. A provider that does not share this
// vocabulary never makes the host refuse or drop a loss report: an unknown or
// absent code is passed through unchanged by DecodeLeaseLossReportError.
const CodeLossReportUnavailable = "LOSS_REPORT_UNAVAILABLE"

// WorkerExecutionBinding accompanies upgraded bound worker writes.
type WorkerExecutionBinding struct {
	RunContractVersion int                  `json:"run_contract_version,omitempty"`
	Run                *executor.RunBinding `json:"run_binding,omitempty"`
	ExecutionID        string               `json:"execution_id,omitempty"`
	Lease              *executor.LeaseRef   `json:"lease,omitempty"`
}

func BindingFromContext(ctx context.Context) WorkerExecutionBinding {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok {
		return WorkerExecutionBinding{}
	}
	ref := binding.Lease
	p := WorkerExecutionBinding{ExecutionID: binding.ExecutionID, Lease: &ref}
	if binding.Run.RunID != "" {
		run := binding.Run
		p.Run = &run
		if run.ProviderAdmissionKey != "" {
			p.RunContractVersion = WorkerBindingContractVersion(run)
		}
	}
	return p
}

type WorkerLeaseLostParams struct {
	ProcessDrain *ProcessDrain      `json:"process_drain,omitempty"`
	Loss         executor.LeaseLoss `json:"loss"`
}

func LeaseLossError(loss executor.LeaseLoss) *transport.ProtocolError {
	if loss.ObservedAt.IsZero() {
		loss.ObservedAt = time.Now().UTC()
	}
	return &transport.ProtocolError{Code: CodeLeaseLost, Message: "worker execution ownership lost", Details: map[string]any{"reason": loss.Reason, "execution_id": loss.ExecutionID, "task_id": loss.TaskID, "lease": loss.Lease, "observed_at": loss.ObservedAt}}
}

// LeaseLossReportError carries neutral retry facts for a loss report the
// provider could not record. It grants no authority and never represents a
// renewal, a second loss or a dropped loss.
type LeaseLossReportError struct {
	Phase    string `json:"phase"`
	Category string `json:"category"`
	Outcome  string `json:"outcome"`
	Err      error  `json:"-"`
}

func (e *LeaseLossReportError) Error() string {
	if e == nil {
		return "lease loss report unavailable (nil)"
	}
	return "lease loss report " + e.Outcome + " (" + e.Phase + ": " + e.Category + ")"
}
func (e *LeaseLossReportError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// LeaseLossReportFailure encodes a classified, retryable loss-report refusal.
func LeaseLossReportFailure(phase, category string) *transport.ProtocolError {
	return &transport.ProtocolError{Code: CodeLossReportUnavailable, Message: "cannot record lease loss", Details: map[string]any{"phase": phase, "category": category, "outcome": "not_recorded"}}
}

// DecodeLeaseLossReportError is transform-only. It decodes the unavailable
// facts and never turns an unrecognized, absent or malformed code into a
// refusal: a loss report must never be dropped by decoding. A malformed known
// code keeps the original retryable error rather than synthesizing a refusal.
func DecodeLeaseLossReportError(err error) error {
	if err == nil {
		return nil
	}
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire == nil || wire.Code != CodeLossReportUnavailable {
		return err
	}
	raw, encodeErr := json.Marshal(wire.Details)
	var facts LeaseLossReportError
	if encodeErr != nil || jsonstrict.Decode(raw, &facts) != nil || !validLossReportFacts(facts) {
		return err
	}
	facts.Err = err
	return &facts
}

func validLossReportFacts(facts LeaseLossReportError) bool {
	if facts.Phase != "lease_loss" || facts.Outcome != "not_recorded" {
		return false
	}
	switch facts.Category {
	case "store_busy", "deadline_exceeded", "context_canceled":
		return true
	default:
		return false
	}
}

// DecodeLeaseLossError verifies a loss echo against captured execution identity.
// Legacy expiry/not-found codes bind to the caller's acquisition when available.
func DecodeLeaseLossError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var wire *transport.ProtocolError
	binding, bound := executor.LeaseBindingFromContext(ctx)
	var mapped *executor.LeaseLostError
	if errors.As(err, &mapped) && mapped != nil {
		loss := mapped.Loss
		if !ValidLeaseLossReason(loss.Reason) || bound && (loss.ExecutionID != binding.ExecutionID || loss.TaskID != binding.TaskID || loss.Lease != binding.Lease) {
			return unusableLoss(binding, fmt.Errorf("mapped lease loss does not match captured execution: %w", err))
		}
		// Preserve existing delivery wrappers and their original cause.
		return err
	}
	var loss executor.LeaseLoss
	if errors.As(err, &wire) && wire != nil && wire.Code == CodeLeaseLost {
		raw, encodeErr := json.Marshal(wire.Details)
		if encodeErr != nil {
			return unusableLoss(binding, err)
		}
		if decodeErr := json.Unmarshal(raw, &loss); decodeErr != nil {
			return unusableLoss(binding, err)
		}
		if !ValidLeaseLossReason(loss.Reason) {
			return unusableLoss(binding, err)
		}
		if bound && (loss.ExecutionID != binding.ExecutionID || loss.TaskID != binding.TaskID || loss.Lease != binding.Lease) {
			return unusableLoss(binding, fmt.Errorf("lease loss echo does not match captured execution: %w", err))
		}
		if loss.ObservedAt.IsZero() {
			loss.ObservedAt = time.Now().UTC()
		}
		return &executor.LeaseLostError{Loss: loss, Err: err}
	}
	if bound {
		switch {
		case errors.Is(err, executor.ErrLeaseExpired) || wire != nil && wire.Code == CodeLeaseExpired:
			loss.Reason = executor.LeaseLossExpired
		case errors.Is(err, executor.ErrLeaseNotFound) || wire != nil && wire.Code == CodeLeaseNotFound:
			loss.Reason = executor.LeaseLossNotFound
		default:
			return err
		}
		loss.ExecutionID = binding.ExecutionID
		loss.TaskID = binding.TaskID
		loss.Lease = binding.Lease
		if loss.ObservedAt.IsZero() {
			loss.ObservedAt = time.Now().UTC()
		}
		return &executor.LeaseLostError{Loss: loss, Err: err}
	}
	return err
}
func unusableLoss(binding executor.LeaseBinding, err error) error {
	return &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: binding.Lease, Reason: executor.LeaseLossRenewalUnavailable, ObservedAt: time.Now().UTC()}, Err: fmt.Errorf("provider returned unusable ownership evidence: %w", err)}
}
func ValidLeaseLossReason(reason executor.LeaseLossReason) bool {
	switch reason {
	case executor.LeaseLossOwnerMismatch, executor.LeaseLossExpired, executor.LeaseLossNotFound, executor.LeaseLossRenewalRefused, executor.LeaseLossRenewalUnavailable, executor.LeaseLossHeartbeatRefused, executor.LeaseLossCancelled:
		return true
	}
	return false
}

// DecodeWorkerLeaseLostParams validates the complete loss/evidence envelope.
func DecodeWorkerLeaseLostParams(raw json.RawMessage) (WorkerLeaseLostParams, error) {
	var p WorkerLeaseLostParams
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return p, err
	}
	if p.Loss.ExecutionID == "" || p.Loss.TaskID == "" || p.Loss.Lease.Token == "" || !ValidLeaseLossReason(p.Loss.Reason) {
		return p, Error(CodeInvalidParams, "invalid captured lease loss")
	}
	if err := validateProcessDrainMember(raw); err != nil {
		return p, err
	}
	return p, nil
}
