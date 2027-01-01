package taskcoord

import (
	"context"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// TaskBindingRecoveryError retains an uncertain operation and its binding for
// exact receipt recovery. It never authorizes replay or physical lock release.
type TaskBindingRecoveryError struct {
	BindingID   string
	OperationID string
	Owner       string
	Err         error
	publicError *transport.ProtocolError
}

// PublicAdhocError exposes only the envelope decoded at the provider boundary.
func (e *TaskBindingRecoveryError) PublicAdhocError() *transport.ProtocolError { return e.publicError }

// PluginOwner names the provider that owns the retained binding, so failure
// diagnostics can attribute the refusal without changing the error text.
func (e *TaskBindingRecoveryError) PluginOwner() string { return e.Owner }

func (e *TaskBindingRecoveryError) Error() string {
	return fmt.Sprintf("task binding %s requires receipt recovery for operation %s: %v", e.BindingID, e.OperationID, e.Err)
}
func (e *TaskBindingRecoveryError) Unwrap() error    { return e.Err }
func (e *TaskBindingRecoveryError) GoString() string { return e.Error() }
func (e *TaskBindingRecoveryError) DaemonRestartRequired() bool {
	// Join may contain several sanitized causes; inspect all of them rather
	// than stopping at the first classifier whose answer happens to be false.
	safe, _ := sanitizeDiagnostic(e.Err).(*safeDiagnostic)
	return safe != nil && safe.restartRequired
}
func (*TaskBindingRecoveryError) TaskBindingRecoveryRequired() bool { return true }

func (a *Adapter) retainAfterTransportFailure(ctx context.Context, p daemonproto.AdhocEffectParams, cause error, publicError *transport.ProtocolError) error {
	cause = sanitizeDiagnostic(cause)
	budget := executor.TerminalDrainBudget
	if a.SettlementBudget > 0 {
		budget = min(budget, a.SettlementBudget)
	}
	_, scheduled := executor.TerminalPreparationDeadline(ctx)
	deadline := time.Now().Add(budget)
	if limit, ok := ctx.Deadline(); ok && scheduled && limit.Before(deadline) {
		deadline = limit
	}
	failure := &TaskBindingRecoveryError{BindingID: a.Binding.ID, OperationID: p.Operation.OperationID, Owner: a.Binding.PluginOwner, publicError: publicError, Err: cause}
	if scheduled && !time.Now().Before(deadline) {
		a.deferredHold.Store(failure)
		return failure
	}
	cleanup, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	// Deny new effects without waiting for a plugin's native gate. An effect
	// already admitted may settle, but neither its uncertainty nor a timed-out
	// hold permits replay or release. Hard fencing remains a recovery operation.
	revoked := a.Authority.RequestRevocation(cleanup, a.Grant)
	held := a.Authority.HoldTaskBinding(cleanup, a.Grant, a.Binding, cause.Error())
	failure.Err = errors.Join(cause, sanitizeDiagnostic(revoked), sanitizeDiagnostic(held))
	if scheduled && held != nil && cleanup.Err() != nil {
		a.deferredHold.Store(failure)
	}
	return failure
}
