package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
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
	ReviewedHead     string `json:"reviewed_head,omitempty"`
	Resolution       string `json:"resolution,omitempty"`
	Reason           string `json:"reason,omitempty"`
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

// GateEvaluationSchemaVersion adds optional invocation effort to the audit.
const GateEvaluationSchemaVersion = 2

// StageEffort returns only the resolved option, never a prior stage's defaults.
func (l *TaskLease) StageEffort() string {
	if l.StageExecution != nil {
		return l.StageExecution.Options["effort"]
	}
	return ""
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
	Effort            string `json:"effort,omitempty"`
	// Provider is the plugin id that served the evaluation (neutral serving
	// identity, not a model provider). It is host-side evidence: the host's own ad
	// hoc records and renderers carry it, while an empty value is omitted from the
	// shared wire encodings so the scheduler/worker digest profiles stay unchanged.
	Provider                string                              `json:"provider,omitempty"`
	GateName                string                              `json:"gate_name"`
	Attempt                 int                                 `json:"attempt"`
	Passed                  bool                                `json:"passed"`
	EvaluatedPass           *bool                               `json:"evaluated_pass,omitempty"`
	Violations              []gate.Violation                    `json:"violations"`
	NotApplicableGates      []string                            `json:"not_applicable_gates,omitempty"`
	Disputes                []GateDisputeAudit                  `json:"disputes,omitempty"`
	DisputeDiagnostic       *GateDisputeDiagnostic              `json:"dispute_diagnostic,omitempty"`
	DisputeAcknowledgements []coreresult.DisputeAcknowledgement `json:"dispute_acknowledgements,omitempty"`
	ReviewedHead            string                              `json:"reviewed_head,omitempty"`
}

// ValidateDisputeAcknowledgements validates the record's optional
// acknowledgement member for shared daemonproto decoders.
func (r GateEvaluationRecord) ValidateDisputeAcknowledgements() error {
	return coreresult.ValidateDisputeAcknowledgements(r.DisputeAcknowledgements)
}

// GateDisputeGuard is the durable checkpoint guard for an in-flight dispute
// adjudication. It is persisted before the dispute-enabled gate rerun and
// retained until the resulting adjudication audit is acknowledged.
type GateDisputeGuard struct {
	SourceEvaluationID string        `json:"source_evaluation_id"`
	GateName           string        `json:"gate_name"`
	FromState          string        `json:"from_state"`
	ToState            string        `json:"to_state"`
	Disputes           []GateDispute `json:"disputes"`
}

// cloneGateDisputes deep-copies a dispute slice including nested evidence
// pointers so checkpoints cannot alias in-memory requests.
func cloneGateDisputes(in []GateDispute) []GateDispute {
	if in == nil {
		return nil
	}
	out := make([]GateDispute, len(in))
	for i, d := range in {
		d.Evidence = append([]GateDisputeEvidence(nil), d.Evidence...)
		for j := range d.Evidence {
			if d.Evidence[j].EndLine != nil {
				line := *d.Evidence[j].EndLine
				d.Evidence[j].EndLine = &line
			}
			if d.Evidence[j].Dependency != nil {
				dep := *d.Evidence[j].Dependency
				d.Evidence[j].Dependency = &dep
			}
		}
		out[i] = d
	}
	return out
}

// GateDisputeDigest returns the canonical digest of a dispute request, or ""
// when no dispute was submitted. The invocation identity includes this digest
// only when a dispute is present, preserving the six-part coordinator parity
// for ordinary evaluations.
func GateDisputeDigest(disputes []GateDispute) string {
	if len(disputes) == 0 {
		return ""
	}
	raw, err := json.Marshal(disputes)
	if err != nil {
		// Typed disputes contain only JSON-safe strings, integers and slices.
		raw = []byte(fmt.Sprintf("%v", disputes))
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ApplyVerdict records the aggregate decision and preserves skipped checks.
func (r *GateEvaluationRecord) ApplyVerdict(result *gate.RunResult) {
	r.DisputeAcknowledgements = nil
	for _, gr := range result.Results {
		r.DisputeAcknowledgements = append(r.DisputeAcknowledgements, gr.DisputeAcknowledgements...)
	}
	r.GateReason = result.Reason
	r.Diagnostic = ""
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
	default:
		r.Diagnostic = result.Diagnostic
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
