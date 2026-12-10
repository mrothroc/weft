package entity

import "context"

// ValidationOperation names the provider operation being checked. The
// operation values mirror the neutral Provider method set; providers own
// the concrete field names, action names, stage names, and validation
// rules behind each operation.
type ValidationOperation string

const (
	// ValidationOperationCreate validates a CreateOp-shaped payload.
	ValidationOperationCreate ValidationOperation = "create"

	// ValidationOperationUpdate validates an UpdateOp-shaped payload.
	ValidationOperationUpdate ValidationOperation = "update"

	// ValidationOperationDelete validates a DeleteOp-shaped intent.
	ValidationOperationDelete ValidationOperation = "delete"

	// ValidationOperationAction validates an ActionOp-shaped intent.
	ValidationOperationAction ValidationOperation = "action"

	// ValidationOperationTransition validates a LifecycleOp-shaped intent.
	ValidationOperationTransition ValidationOperation = "transition"
)

// ValidationOp asks a provider to check an entity operation without
// persisting it. For create calls, Kind identifies the target kind. For
// existing-record operations, Ref identifies the record. Current may carry
// a caller-supplied snapshot when the validator needs old values.
//
// Data, Action, Stage, and Extras are plugin-owned. The host routes them
// unchanged and must not interpret individual fields or stage strings.
//
// Providers MUST return:
//   - ErrInvalid for malformed inputs or rejected field/stage values.
//   - ErrUnauthorized when authentication is required.
//   - ErrForbidden when the caller is authenticated but not allowed.
//   - ErrConflict when IfMatchVersion conflicts with Current or storage.
//   - ErrProviderUnavailable when Capabilities.Validate is false.
type ValidationOp struct {
	Operation      ValidationOperation `json:"operation"`
	Kind           Kind                `json:"kind,omitempty"`
	Ref            Ref                 `json:"ref,omitempty"`
	Data           map[string]any      `json:"data,omitempty"`
	Action         string              `json:"action,omitempty"`
	Stage          LifecycleStage      `json:"stage,omitempty"`
	Current        *Record             `json:"current,omitempty"`
	IfMatchVersion string              `json:"if_match_version,omitempty"`
	Extras         map[string]any      `json:"extras,omitempty"`
}

// ValidationIssue is a non-blocking validation observation. Blocking
// validation failures are returned as errors wrapping the package
// sentinels; issues are for warnings and caller guidance.
type ValidationIssue struct {
	Field   string         `json:"field,omitempty"`
	Code    string         `json:"code,omitempty"`
	Message string         `json:"message,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

// ValidationResult reports non-blocking validation output. An empty result
// with a nil error means the provider accepts the operation.
type ValidationResult struct {
	Warnings    []ValidationIssue `json:"warnings,omitempty"`
	Annotations map[string]any    `json:"annotations,omitempty"`
}

// ValidationProvider is the optional Provider extension for plugin-owned
// validation. A Provider that advertises Capabilities.Validate for a Kind
// should also satisfy this interface for that Kind.
type ValidationProvider interface {
	Validate(ctx context.Context, op ValidationOp) (ValidationResult, error)
}
