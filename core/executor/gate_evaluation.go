package executor

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/gate"
)

// Gate evaluation outcomes distinguish verdicts from failures to evaluate.
const (
	GateEvaluationOutcomePassed        = "passed"
	GateEvaluationOutcomeRejected      = "rejected"
	GateEvaluationOutcomeUnavailable   = "unavailable"
	GateEvaluationOutcomeError         = "error"
	GateEvaluationOutcomeNotApplicable = "not_applicable"
)

// GateDispute is engine-supplied context for the next evaluation of a finding.
type GateDispute struct {
	FindingRef string                `json:"finding_ref"`
	Claim      string                `json:"claim"`
	Evidence   []GateDisputeEvidence `json:"evidence"`
}

type GateDisputeEvidence struct {
	Path       string                 `json:"path"`
	Line       int                    `json:"line"`
	EndLine    *int                   `json:"end_line,omitempty"`
	Dependency *GateDisputeDependency `json:"dependency,omitempty"`
}

type GateDisputeDependency struct {
	ID       string `json:"id"`
	Revision string `json:"revision"`
	Path     string `json:"path"`
}

type GateDisputeAudit struct {
	GateDispute
	Delivery         string `json:"delivery"`
	EvaluationStatus string `json:"evaluation_status"`
}

type GateDisputeDiagnostic struct {
	Code         string `json:"code"`
	Message      string `json:"message"`
	ProviderID   string `json:"provider_id,omitempty"`
	GateName     string `json:"gate_name,omitempty"`
	EvaluationID string `json:"evaluation_id,omitempty"`
}

// GateDisputeDispatch belongs to one synchronous gate call and its audit.
// The router fills in the selected provider and whether it returned a response.
type GateDisputeDispatch struct {
	GateName   string
	Disputes   []GateDispute
	ProviderID string
	Responded  bool
}

type gateDisputeDispatchKey struct{}

func WithGateDisputeDispatch(ctx context.Context, dispatch *GateDisputeDispatch) context.Context {
	return context.WithValue(ctx, gateDisputeDispatchKey{}, dispatch)
}

func GateDisputeDispatchFromContext(ctx context.Context, gateName string) *GateDisputeDispatch {
	dispatch, _ := ctx.Value(gateDisputeDispatchKey{}).(*GateDisputeDispatch)
	if dispatch != nil && dispatch.GateName == gateName {
		return dispatch
	}
	return nil
}

// GateEvaluationRecord is the audit of an attempted gate evaluation.
// Error and unavailable outcomes are not verdict samples for engine metrics.
type GateEvaluationRecord struct {
	ErrorClass          string                   `json:"error_class,omitempty"`
	UnavailabilityClass gate.UnavailabilityClass `json:"unavailability_class,omitempty"`
	SchemaVersion       int                      `json:"schema_version"`
	EvaluationID        string                   `json:"evaluation_id"`
	FromState           string                   `json:"from_state"`
	ToState             string                   `json:"to_state"`
	Outcome             string                   `json:"outcome"`
	PolicyAction        string                   `json:"policy_action"`
	// GateReason is the evaluated gate’s optional verdict explanation.
	GateReason        string `json:"gate_reason,omitempty"`
	UnavailableReason string `json:"unavailable_reason"`
	Diagnostic        string `json:"diagnostic"`
	TaskID            string `json:"task_id"`
	Engine            string `json:"engine"`
	Model             string `json:"model"`
	// Provider is the plugin id that served the evaluation (neutral serving
	// identity, not a model provider). It is host-side evidence: the host's own ad
	// hoc records and renderers carry it, while an empty value is omitted from the
	// shared wire encodings so the scheduler/worker digest profiles stay unchanged.
	Provider           string                 `json:"provider,omitempty"`
	GateName           string                 `json:"gate_name"`
	Attempt            int                    `json:"attempt"`
	Passed             bool                   `json:"passed"`
	EvaluatedPass      *bool                  `json:"evaluated_pass,omitempty"`
	Violations         []gate.Violation       `json:"violations"`
	NotApplicableGates []string               `json:"not_applicable_gates,omitempty"`
	Disputes           []GateDisputeAudit     `json:"disputes,omitempty"`
	DisputeDiagnostic  *GateDisputeDiagnostic `json:"dispute_diagnostic,omitempty"`
}

// ApplyVerdict records the aggregate decision and preserves skipped checks.
func (r *GateEvaluationRecord) ApplyVerdict(result *gate.RunResult) {
	r.GateReason = result.Reason
	r.Passed = result.Accepted
	r.Violations = result.Violations
	r.Provider = commonGateProvider(result.Results)
	r.PolicyAction = "none"
	r.Outcome = GateEvaluationOutcomeRejected
	r.EvaluatedPass = nil
	r.NotApplicableGates = nil
	switch {
	case result.AllNotApplicable():
		r.Passed = false
		r.PolicyAction = "continue"
		r.Outcome = GateEvaluationOutcomeNotApplicable
	case result.Accepted:
		r.Outcome = GateEvaluationOutcomePassed
		r.EvaluatedPass = new(result.HasEvaluatedPass())
	}
	if r.Outcome != GateEvaluationOutcomeNotApplicable {
		r.NotApplicableGates = result.NotApplicableGateNames()
	}
}

// commonGateProvider returns the one serving provider shared by every evaluated
// result, or "" when the set is empty or the gates disagree. The flat runner
// audits one aggregate record for its whole attempted set, so a mixed set cannot
// name a single provider; the workflow runner audits one record per gate.
func commonGateProvider(results []gate.GateResult) string {
	provider := ""
	for i, r := range results {
		if i == 0 {
			provider = r.Provider
			continue
		}
		if r.Provider != provider {
			return ""
		}
	}
	return provider
}

// GateEvaluationRecorder acknowledges durable audit delivery. Both runners require
// it for every evaluated outcome; the flat runner records one aggregate for its
// non-empty attempted set.
// Missing capability or failed delivery stops disposition and preserves recovery material.
type GateEvaluationRecorder interface {
	RecordGateEvaluation(ctx context.Context, record GateEvaluationRecord) error
}

// MarkError records a non-retryable evaluation error without inventing a verdict.
func (r *GateEvaluationRecord) MarkError(cause error) {
	r.GateReason = ""
	r.Outcome = GateEvaluationOutcomeError
	r.EvaluatedPass = nil
	r.Passed = false
	r.PolicyAction = "none"
	r.Provider = ""
	r.ErrorClass = gate.EvaluationDiagnosticClass(cause)
	r.Diagnostic = ""
	if cause != nil {
		r.Diagnostic = cause.Error()
	}
	r.UnavailableReason = ""
	r.UnavailabilityClass = ""
	r.Violations = nil
}

// GateEvaluationRecoveryError signals that the disposition could not be durably
// recorded. Run preserves the workspace and leaves lifecycle recovery to callers.
type GateEvaluationRecoveryError struct{ Err error }

func (e *GateEvaluationRecoveryError) Error() string { return e.Err.Error() }
func (e *GateEvaluationRecoveryError) Unwrap() error { return e.Err }

// PersistGateEvaluation acknowledges one gate record on the supplied context.
// Orchestration owns the record's attribution and the action after acknowledgment.
// Missing or uncertain delivery preserves both the evaluator and recorder causes
// in the existing recovery error; it never retries or submits a terminal report.
func PersistGateEvaluation(ctx context.Context, source TaskSource, record GateEvaluationRecord, cause error) error {
	recorder, ok := source.(GateEvaluationRecorder)
	if !ok {
		missing := fmt.Errorf("gate evaluation audit recorder unavailable for %s (%s)", record.GateName, record.Outcome)
		return &GateEvaluationRecoveryError{Err: errors.Join(missing, cause)}
	}
	if err := recorder.RecordGateEvaluation(ctx, record); err != nil {
		return &GateEvaluationRecoveryError{Err: fmt.Errorf("gate evaluation audit delivery for %s (%s): %w", record.GateName, record.Outcome, errors.Join(err, cause))}
	}
	return nil
}
