package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/sqliteguard"
)

func atomicSettlementError(err error) error {
	var restart interface{ DaemonRestartRequired() bool }
	if errors.As(err, &restart) && restart.DaemonRestartRequired() {
		return err
	}
	// Write contention on the journal or the escalation store is transient: the
	// same admission key settles once it clears, so it stays the typed busy
	// refusal (as admissionstore's withFileEffect classifies it) and the effect
	// lock loop retries it. Operator recovery is for a state retry cannot settle.
	if sqliteguard.IsContention(err) || errors.Is(err, admissionstore.ErrEffectBusy) {
		return errors.Join(admissionstore.ErrEffectBusy, fmt.Errorf("escalation resolution contended: %w", SafeLifecycleDiagnostic(err)))
	}
	return errors.Join(ErrOccurrenceNeedsRecovery, fmt.Errorf("escalation resolution unavailable: %w", SafeLifecycleDiagnostic(err)))
}

// Reasons for a resolution refused before this attempt journaled its resolve
// intent. Each names a precondition, not an uncertain effect.
const (
	ResolutionAtomicUnavailable      = "atomic_resolution_unavailable"
	ResolutionDatabaseMismatch       = "escalation_database_mismatch"
	ResolutionFrozenRequestMismatch  = "frozen_request_inconsistent"
	ResolutionPreconditionUnverified = "resolution_precondition_unavailable"
)

var resolutionRemedies = map[string]string{
	ResolutionAtomicUnavailable:      "The escalation owner does not provide atomic escalation settlement. Restart the daemon on a host whose escalation owner provides it, then repeat the redispatch with the same admission_key; do not start another redispatch.",
	ResolutionDatabaseMismatch:       "The escalation owner and the dispatch journal must use the same daemon.db. Restart the daemon from this project root so both open the same daemon.db, then repeat the redispatch with the same admission_key; do not start another redispatch.",
	ResolutionFrozenRequestMismatch:  "The accepted admission's frozen request does not describe a redispatch of its escalation, so its resolution cannot be derived and repeating cannot settle it. Report the admission_key and run ID as a defect; the escalation stays pending.",
	ResolutionPreconditionUnverified: "Correct the reported cause, then repeat the redispatch with the same admission_key; do not start another redispatch.",
}

// ResolutionPreconditionError refuses an accepted redispatch's escalation
// resolution before any resolve intent exists. Operator recovery adjudicates an
// uncertain effect (docs/architecture/dispatch-submission-journal.md, "Recovery
// command"), and here there is none, so recovery's begin step would refuse. The
// refusal names the precondition and the remedy that settles it instead.
type ResolutionPreconditionError struct {
	Reason string
	cause  error
}

func (e *ResolutionPreconditionError) Error() string {
	return fmt.Sprintf("escalation resolution not started (%s): %v. %s", e.Reason, e.cause, e.ResolutionRemedy())
}
func (e *ResolutionPreconditionError) Unwrap() error            { return e.cause }
func (e *ResolutionPreconditionError) ResolutionReason() string { return e.Reason }
func (e *ResolutionPreconditionError) ResolutionRemedy() string { return resolutionRemedies[e.Reason] }

// preIntentSettlementError classifies a failure raised before this attempt's
// GrantAtomicResolution. Restart, contention and a recovery state the journal
// itself reports keep their classification. A resolve intent left by an earlier
// attempt is uncertain, so it stays operator recovery, which can act on it.
// Anything else is a precondition refusal.
func (s *Service) preIntentSettlementError(ctx context.Context, r admissionstore.Record, reason string, err error) error {
	var restart interface{ DaemonRestartRequired() bool }
	if errors.As(err, &restart) && restart.DaemonRestartRequired() ||
		sqliteguard.IsContention(err) || errors.Is(err, admissionstore.ErrEffectBusy) || errors.Is(err, admissionstore.ErrRecovery) {
		return atomicSettlementError(err)
	}
	if v, readErr := s.journal().ReadSubmission(ctx, r); readErr == nil && v.Effects["resolve"].State == "intent" {
		return atomicSettlementError(err)
	}
	return &ResolutionPreconditionError{Reason: reason, cause: SafeLifecycleDiagnostic(err)}
}

// journalAtomicResolution runs under the existing effect lock. The resolution
// command comes only from the frozen admission, and its acknowledgement borrows
// the escalation owner's transaction on the same physical daemon database.
func (s *Service) journalAtomicResolution(ctx context.Context, r admissionstore.Record) error {
	var frozen redispatchAdmissionSnapshot
	if err := json.Unmarshal(r.FrozenRequest, &frozen); err != nil {
		return s.preIntentSettlementError(ctx, r, ResolutionFrozenRequestMismatch, err)
	}
	if r.Kind != "redispatch" || frozen.Esc == nil || frozen.Esc.TaskID != frozen.Request.TaskID {
		return s.preIntentSettlementError(ctx, r, ResolutionFrozenRequestMismatch, admissionstore.ErrConflict)
	}
	answer, actor := fmt.Sprintf("redispatched with model %s", frozen.Outcome.Model), "daemon:redispatch"
	acknowledged, err := s.journal().AtomicResolutionAcknowledged(ctx, r, frozen.Esc.ID, answer, actor)
	if err != nil {
		return s.preIntentSettlementError(ctx, r, ResolutionPreconditionUnverified, err)
	}
	if acknowledged {
		return nil
	}
	resolver, ok := s.deps.EscalationProvider.(escalation.AtomicResolver)
	if !ok {
		return s.preIntentSettlementError(ctx, r, ResolutionAtomicUnavailable, dispatcherrors.ErrAtomicResolutionUnavailable)
	}
	path, err := resolver.DatabasePath(ctx)
	if err != nil {
		reason := ResolutionPreconditionUnverified
		if errors.Is(err, dispatcherrors.ErrAtomicResolutionUnavailable) {
			reason = ResolutionAtomicUnavailable
		}
		return s.preIntentSettlementError(ctx, r, reason, err)
	}
	if err = s.journal().CheckDatabasePath(path); err != nil {
		return s.preIntentSettlementError(ctx, r, ResolutionDatabaseMismatch, err)
	}
	epoch, err := s.journal().AcceptedProviderEpoch(ctx, r)
	if err != nil {
		return s.preIntentSettlementError(ctx, r, ResolutionPreconditionUnverified, err)
	}
	// From here the resolve intent may be durable, so a failure is uncertain.
	effect, own, err := s.journal().GrantAtomicResolution(ctx, r, epoch, frozen.Esc.ID, answer, actor)
	if err != nil {
		return atomicSettlementError(err)
	}
	if own {
		_, err = resolver.ResolveEscalationAndAcknowledge(ctx, frozen.Esc.ID, answer, actor, func(c context.Context, tx *sql.Tx) error {
			return s.journal().AckEffectInTx(c, tx, r, epoch, effect.ID, effect.Digest)
		})
		if err != nil {
			return atomicSettlementError(err)
		}
	}
	return nil
}
