package dispatch

import (
	"errors"
	"fmt"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

// SchedulerRecoveryError identifies a retained operation without bearer authority.
// The cause keeps the existing safe provider diagnostic and typed classification.
type SchedulerRecoveryError struct {
	Method, ProviderNamespace, RepoRoot string
	ReservationID, AdmissionKey, RunID  string
	cause                               error
}

func (e *SchedulerRecoveryError) Error() string {
	return fmt.Sprintf("scheduler recovery pending: method=%s provider=%s root=%s reservation=%s run=%s: %v", e.Method, e.ProviderNamespace, e.RepoRoot, e.ReservationID, e.RunID, e.cause)
}
func (e *SchedulerRecoveryError) Unwrap() error        { return e.cause }
func (e *SchedulerRecoveryError) Is(target error) bool { return target == ErrSchedulerRecoveryPending }
func schedulerRecoveryFailure(method, namespace, root string, slot *admissionstore.SchedulerCapacityRecord, cause error) error {
	if cause == nil {
		return nil
	}
	var existing *SchedulerRecoveryError
	if errors.As(cause, &existing) {
		return cause
	}
	out := &SchedulerRecoveryError{Method: method, ProviderNamespace: namespace, RepoRoot: root, cause: cause}
	var busy *SchedulerPreparationInProgressError
	if errors.As(cause, &busy) {
		out.ProviderNamespace, out.RepoRoot = busy.ProviderNamespace, busy.RepoRoot
		out.ReservationID = busy.ReservationID
		if slot != nil && slot.Request.ReservationID != busy.ReservationID {
			slot = nil
		}
	}
	if slot != nil {
		out.ReservationID = slot.Request.ReservationID
		out.AdmissionKey = slot.Key
		out.RunID = slot.RunID
	}

	return out
}

// SchedulerPreparationInProgressError identifies the exact locally owned
// invocation that reconciliation must leave counted while discovering other work.
type SchedulerPreparationInProgressError struct {
	ProviderNamespace, RepoRoot, ReservationID, PreparationID string
	cause                                                     error
}

func (e *SchedulerPreparationInProgressError) Error() string {
	return fmt.Sprintf("scheduler preparation in progress: provider=%s root=%s reservation=%s preparation=%s", e.ProviderNamespace, e.RepoRoot, e.ReservationID, e.PreparationID)
}
func (e *SchedulerPreparationInProgressError) Unwrap() error               { return e.cause }
func (e *SchedulerPreparationInProgressError) PreparationInProgress() bool { return true }
func (e *SchedulerPreparationInProgressError) Is(target error) bool {
	return target == ErrSchedulerRecoveryPending
}
func schedulerPreparationBusy(r admissionstore.SchedulerCapacityRecord, id string, cause error) error {
	return &SchedulerPreparationInProgressError{ProviderNamespace: r.Request.ProviderNamespace, RepoRoot: r.Request.RepoRoot, ReservationID: r.Request.ReservationID, PreparationID: id, cause: cause}
}

// schedulerDiscoveryComplete retains per-occurrence pending attribution while
// allowing the controller to retire a consumed due wake after a complete scan.
type schedulerDiscoveryComplete struct{ error }

func (e *schedulerDiscoveryComplete) Unwrap() error                    { return e.error }
func (e *schedulerDiscoveryComplete) SchedulerDiscoveryComplete() bool { return true }
