package dispatch

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/sqliteguard"
)

const ProviderLifecycleRequired = daemonproto.ErrorKindLifecycleRequired

// PoolAdmissionChecker implements the optional, read-only preparation check.
type PoolAdmissionChecker interface {
	CheckPoolAdmission(context.Context, daemonproto.PoolAdmissionCheckParams) (reason string, err error)
}

func checkPoolAdmission(ctx context.Context, q TaskEnqueuer, p daemonproto.PoolAdmissionCheckParams) error {
	checker, ok := q.(PoolAdmissionChecker)
	if !ok {
		return nil
	}
	reason, err := checker.CheckPoolAdmission(ctx, p)
	if err != nil {
		return SafeLifecycleDiagnostic(err)
	}
	if reason == "" {
		return nil
	}
	if !daemonproto.ValidDispatchAdmissionPolicyReason(reason) {
		return SafeLifecycleDiagnostic(daemonproto.LifecycleInvalid("pool_admission_reason"))
	}
	return &admissionPolicyDiagnostic{reason: reason}
}

// LifecycleContractProvider must negotiate before any affected pool effect.
type LifecycleContractProvider interface{ ValidateLifecycleContract(context.Context) error }

// ProviderLifecycleUnavailableError never renders untrusted provider messages.
// Retained identifiers are public journal identities, never bearer tokens.
type ProviderLifecycleUnavailableError struct {
	Provider, Missing, AdmissionKey, RunID, SessionID string
	Retained                                          bool
	refusal                                           *providerRefusal
	cause                                             error
}

func (e *ProviderLifecycleUnavailableError) Reason() string { return ProviderLifecycleRequired }
func (e *ProviderLifecycleUnavailableError) Error() string {
	if e.refusal != nil {
		text := e.refusal.Error(e.Provider, e.Missing)
		if e.Retained {
			return fmt.Sprintf("occurrence_needs_operator_recovery: %s, admission %s run %s session %s; use weft dispatch-recovery inspect|begin|complete", text, e.AdmissionKey, e.RunID, e.SessionID)
		}
		return text + "; no new occurrence was submitted"
	}
	if e.Retained {
		return fmt.Sprintf("occurrence_needs_operator_recovery: provider %s requires %s (%s), admission %s run %s session %s; upgrade/restart and use weft dispatch-recovery inspect|begin|complete", e.Provider, ProviderLifecycleRequired, e.Missing, e.AdmissionKey, e.RunID, e.SessionID)
	}
	return fmt.Sprintf("provider %s requires %s (%s); upgrade/restart before retrying. No new occurrence was submitted. Recovery for retained occurrences uses weft dispatch-recovery", e.Provider, ProviderLifecycleRequired, e.Missing)
}
func (e *ProviderLifecycleUnavailableError) Unwrap() error { return e.cause }
func (e *ProviderLifecycleUnavailableError) Is(target error) bool {
	return e.Retained && target == ErrOccurrenceNeedsRecovery
}
func (e *ProviderLifecycleUnavailableError) GoString() string { return e.Error() }

// Fixed lead segments. None carries untrusted provider text, so a deadline or
// contention can lead without widening what the diagnostic exposes.
const (
	lifecycleUnavailable        = "provider lifecycle capability unavailable"
	lifecycleDeadline           = "deadline exceeded"
	sourceReservationContention = "source reservation busy until deadline"
)

// The opaque diagnostic preserves internal Is/As classification without a raw
// cause in the unwrap chain, JSON, verbose formatting or rendered diagnostics.
type lifecycleDiagnostic struct {
	original error
	lead     string
}

// SafeLifecycleDiagnostic hides provider text while preserving internal typed
// classification. It deliberately exposes no raw cause through Unwrap. A typed
// source-reservation contention leads with its own fixed segment; any other
// deadline leads with a neutral one that names no particular boundary.
func SafeLifecycleDiagnostic(cause error) error {
	return newLifecycleDiagnostic(cause, reserveDeadlineLead(cause))
}

func safeLifecycleDiagnostic(cause error, preparationDeadline bool) error {
	return newLifecycleDiagnostic(cause, submissionDeadlineLead(cause, preparationDeadline))
}

// reserveDeadlineLead names a typed source-reservation contention, which only
// the source reservation produces. A bare or wrapped deadline that could come
// from any caller leads with a neutral segment, never a boundary the diagnostic
// cannot prove; a capability absence has no lead and keeps the capability lead.
func reserveDeadlineLead(cause error) string {
	switch {
	case isReservationContention(cause):
		return sourceReservationContention
	case errors.Is(cause, context.DeadlineExceeded):
		return lifecycleDeadline
	default:
		return ""
	}
}

// submissionDeadlineLead names only a deadline the submission path proved host
// owned. A provider's or caller's bare expiry stays behind the capability lead.
func submissionDeadlineLead(cause error, preparationDeadline bool) string {
	switch {
	case isReservationContention(cause):
		return sourceReservationContention
	case preparationDeadline && errors.Is(cause, context.DeadlineExceeded):
		return errPreparationDeadline.Error()
	default:
		return ""
	}
}

func isReservationContention(cause error) bool {
	var contended *sqliteguard.ReservationContentionError
	return errors.As(cause, &contended)
}

func newLifecycleDiagnostic(cause error, lead string) error {
	if cause == nil {
		return nil
	}
	var restart interface{ DaemonRestartRequired() bool }
	if errors.As(cause, &restart) && restart.DaemonRestartRequired() {
		return cause
	}
	var options *guardedRefusalDiagnostic
	if errors.As(cause, &options) && options.reason != "" {
		return options
	}
	var policy *admissionPolicyDiagnostic
	if errors.As(cause, &policy) {
		return policy
	}
	// A provider's typed guarded-dispatch refusal is a definite pre-admission
	// rejection, not a missing lifecycle capability.
	if guarded := guardedRefusalFromError(cause); guarded != nil {
		return guarded
	}
	return &lifecycleDiagnostic{original: cause, lead: lead}
}

func (e *lifecycleDiagnostic) Error() string {
	if e.lead != "" {
		return e.lead + " (" + lifecycleUnavailable + ")"
	}
	var fenced *daemonproto.SchedulerAcquisitionFencedError
	if errors.As(e.original, &fenced) && fenced != nil {
		return lifecycleUnavailable + " (refused: " + daemonproto.ErrorKindLifecycleFenced + ")"
	}
	var protocol *transport.ProtocolError
	if errors.As(e.original, &protocol) && protocol != nil && hostproto.IsKnownProtocolCode(protocol.Code) {
		return lifecycleUnavailable + " (refused: " + protocol.Code + ")"
	}
	return lifecycleUnavailable
}
func (e *lifecycleDiagnostic) GoString() string     { return e.Error() }
func (e *lifecycleDiagnostic) Is(target error) bool { return errors.Is(e.original, target) }
func (e *lifecycleDiagnostic) As(target any) bool   { return errors.As(e.original, target) }

func NewProviderLifecycleUnavailable(provider, missing string, cause error) error {
	var restart interface{ DaemonRestartRequired() bool }
	if errors.As(cause, &restart) && restart.DaemonRestartRequired() {
		return cause
	}
	var existing *ProviderLifecycleUnavailableError
	if errors.As(cause, &existing) && existing != nil && existing.refusal != nil {
		return cause
	}
	return &ProviderLifecycleUnavailableError{Provider: provider, Missing: missing, refusal: typedProviderRefusalFromError(cause), cause: &lifecycleDiagnostic{original: cause}}
}
func lifecycleProviderName(q TaskEnqueuer) string {
	if named, ok := q.(interface{ ProviderName() string }); ok {
		if name := named.ProviderName(); name != "" {
			return name
		}
	}
	return "selected daemon provider"
}

func requireLifecycleContract(ctx context.Context, q TaskEnqueuer) error {
	provider := lifecycleProviderName(q)
	p, ok := q.(LifecycleContractProvider)
	if !ok {
		return NewProviderLifecycleUnavailable(provider, "lifecycle contract", nil)
	}
	err := p.ValidateLifecycleContract(ctx)
	if err == nil {
		return nil
	}
	var typed *ProviderLifecycleUnavailableError
	if errors.As(err, &typed) {
		return err
	}
	return NewProviderLifecycleUnavailable(provider, "lifecycle contract", err)
}
func retainedLifecycleRefusal(err error, r admissionstore.Record) error {
	var original *ProviderLifecycleUnavailableError
	if !errors.As(err, &original) {
		return err
	}
	copy := *original
	copy.Retained, copy.AdmissionKey, copy.RunID, copy.SessionID = true, r.Key, r.Run.RunID, r.SessionRef
	return &copy
}
func (e *LocalEnqueuer) ValidateLifecycleContract(ctx context.Context) error {
	if e == nil || e.backend == nil {
		return NewProviderLifecycleUnavailable("local", "lifecycle backend", nil)
	}
	p, ok := e.backend.(LifecycleContractProvider)
	if !ok {
		return NewProviderLifecycleUnavailable("local", "lifecycle backend", nil)
	}
	return p.ValidateLifecycleContract(ctx)
}
