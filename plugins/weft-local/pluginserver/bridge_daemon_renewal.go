package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func (b *daemonWorkerBackend) handleRenew(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	var p daemonproto.WorkerExecutionBinding
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.ExecutionID == "" || p.Lease == nil {
		return nil, workerProtocolError("INVALID_PARAMS", "worker_renew requires execution and full lease")
	}
	b.mu.Lock()
	capture, known := b.executions[p.ExecutionID]
	owner, root, registered, leaser := fixed.workerID, fixed.acquisitionRoot, b.registered, fixed.leaser
	b.mu.Unlock()
	if !registered {
		return nil, workerProtocolError(hostproto.CodeNotRegistered, "worker_renew requires registration")
	}
	if known {
		ctx, _, err := b.executionTokenContext(ctx, p, p.Lease.Token)
		if err != nil {
			return nil, encodeRenewalAttemptError(ctx, "authority_read", err)
		}
		if err := b.checkTaskOwner(ctx, capture.binding.TaskID); err != nil {
			return nil, encodeRenewalAttemptError(ctx, "task_owner_read", err)
		}
		if capture.settled {
			return nil, daemonproto.LeaseLossError(executor.LeaseLoss{ExecutionID: p.ExecutionID, TaskID: capture.binding.TaskID, Lease: *p.Lease, Reason: executor.LeaseLossRenewalRefused})
		}
		ack, err := leaser.RenewLease(ctx, *p.Lease)
		if err != nil {
			return nil, encodeRenewalAttemptError(ctx, "renewal_update", err)
		}
		return marshalWorkerResult(ack)
	}
	var run executor.RunBinding
	if p.Run != nil {
		if p.Run.Validate() != nil || p.Run.Lease != *p.Lease {
			return nil, workerProtocolError("INVALID_PARAMS", "invalid saved run binding")
		}
		run = *p.Run
	}
	// The server cannot learn the task before the rebind succeeds; always
	// publish the execution and exact grant so a transient keeps its identity.
	ctx = executor.WithLeaseBinding(ctx, executor.LeaseBinding{Run: run, ExecutionID: p.ExecutionID, Lease: *p.Lease})
	ack, durable, held, err := leaser.RebindLeaseWithCompletionLock(ctx, *p.Lease, p.ExecutionID)
	if err != nil {
		return nil, encodeRenewalAttemptError(ctx, "renewal_rebind", err)
	}
	if b.renewalRebound != nil {
		b.renewalRebound()
	}
	binding := executor.LeaseBinding{Run: durable.Run, ExecutionID: p.ExecutionID, TaskID: durable.TaskID, Lease: *p.Lease}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.binding != fixed || !b.registered {
		return nil, daemonproto.LeaseLossError(executor.LeaseLoss{ExecutionID: p.ExecutionID, TaskID: durable.TaskID, Lease: *p.Lease, Reason: executor.LeaseLossOwnerMismatch})
	}
	if existing, ok := b.executions[p.ExecutionID]; ok {
		if !existing.binding.Equal(binding) || existing.lost != "" || existing.settled {
			return nil, daemonproto.LeaseLossError(executor.LeaseLoss{ExecutionID: p.ExecutionID, TaskID: durable.TaskID, Lease: *p.Lease, Reason: executor.LeaseLossRenewalRefused})
		}
	} else {
		if b.executions == nil {
			b.executions = map[string]workerExecution{}
		}
		b.executions[p.ExecutionID] = workerExecution{binding: binding, sessionID: durable.SessionID, rowID: p.Lease.Token, storageRef: *p.Lease, root: root, workerID: owner, lockHeld: held}
		b.executionBindingsRequired = true
	}
	return marshalWorkerResult(ack)
}

func (b *daemonWorkerBackend) handleDecline(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	var p daemonproto.WorkerExecutionBinding
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	b.mu.Lock()
	capture, known := b.executions[p.ExecutionID]
	owner, root, registered, leaser := fixed.workerID, fixed.acquisitionRoot, b.registered, fixed.leaser
	b.mu.Unlock()
	// Compensation may run after local loss, but never against a replacement.
	if !registered || !known || p.Lease == nil || capture.binding.Lease != *p.Lease || (p.Run != nil && !p.Run.Equal(capture.binding.Run)) || capture.workerID != owner || capture.root != root {
		return nil, workerProtocolError("INVALID_PARAMS", "worker_decline requires exact registered capture")
	}
	ctx = executor.WithLeaseBinding(ctx, capture.binding)
	if err := leaser.DeclineLease(ctx, *p.Lease); err != nil {
		return nil, encodeRenewalLoss("worker_decline", err)
	}
	return nil, nil
}

func (b *daemonWorkerBackend) handleHoldWorkspaceRecovery(ctx context.Context, p daemonproto.WorkerHoldWorkspaceRecoveryParams) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	b.mu.Lock()
	capture, known := b.executions[p.ExecutionID]
	owner, root, registered, leaser := fixed.workerID, fixed.acquisitionRoot, b.registered, fixed.leaser
	b.mu.Unlock()
	if !registered || !known || p.Lease == nil || capture.binding.Lease != *p.Lease || (p.Run != nil && !p.Run.Equal(capture.binding.Run)) || capture.workerID != owner || capture.root != root {
		return nil, workerProtocolError("INVALID_PARAMS", "worker_hold_workspace_recovery requires exact registered capture")
	}
	ctx = executor.WithLeaseBinding(ctx, capture.binding)
	if err := leaser.HoldWorkspaceRecovery(ctx, *p.Lease, p.Reason, p.RuntimeLocator); err != nil {
		return nil, encodeRenewalLoss(daemonproto.MethodWorkerHoldWorkspaceRecovery, err)
	}
	return nil, nil
}

func encodeRenewalLoss(caller string, err error) error {
	var protocol *transport.ProtocolError
	if errors.As(err, &protocol) {
		if protocol == nil {
			return daemonproto.Error(hostproto.CodeInternal, "cannot confirm lease renewal")
		}
		return err
	}
	var identity *sqlite.RunIdentityRequiredError
	if errors.As(err, &identity) {
		if identity == nil {
			return daemonproto.Error(hostproto.CodeInternal, "cannot confirm lease renewal")
		}
		refusal := daemonproto.ErrorWithKind("INVALID_PARAMS", identity.Error(), identity.Reason())
		refusal.Details["task_id"] = identity.TaskID
		refusal.Details["lease_id"] = identity.LeaseID
		return refusal
	}
	var loss *executor.LeaseLostError
	if errors.As(err, &loss) {
		if loss == nil {
			return daemonproto.Error(hostproto.CodeInternal, "cannot confirm lease renewal")
		}
		if loss.Err == nil {
			return daemonproto.LeaseLossError(loss.Loss)
		}
		return retainWorkerProtocolCause(daemonproto.LeaseLossError(loss.Loss), err)
	}
	nilCause := err == nil
	if !nilCause {
		value := reflect.ValueOf(err)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			nilCause = value.IsNil()
		}
	}
	if nilCause {
		slog.Warn("worker lease provider unavailable", "phase", "renewal_provider", "caller", caller)
		return daemonproto.Error("INTERNAL", "cannot confirm lease renewal")
	}
	// Sanitize before either sink sees provider text. Keep the public message
	// stable and the original cause private for in-process classification.
	class, message := redaction.DiagnosticUnavailable, redaction.DiagnosticUnavailable
	if matcher, admissionErr := redaction.Environment(os.Environ()); admissionErr == nil {
		// A Go type name contains no provider text; only exact inventory
		// collisions need masking. The complete message also needs patterns.
		class = matcher.Replace(fmt.Sprintf("%T", err))
		message = matcher.ReplaceWithPolicy(err.Error())
	}
	slog.Warn("worker lease provider unavailable", "phase", "renewal_provider", "caller", caller, "cause_class", class, "cause", message)
	wire := daemonproto.Error("INTERNAL", "cannot confirm lease renewal")
	wire.Details = map[string]any{"cause_class": class, "cause": message}
	return retainWorkerProtocolCause(wire, err)
}

// Only worker_renew normalizes proven transient store causes. Shared mutation
// and progress refusal paths retain their required-acknowledgment policy.
func encodeRenewalAttemptError(ctx context.Context, phase string, err error) error {
	var loss *executor.LeaseLostError
	if errors.As(err, &loss) {
		if loss == nil {
			return daemonproto.Error(hostproto.CodeInternal, "cannot confirm lease renewal")
		}
		if loss.Loss.Reason != executor.LeaseLossRenewalUnavailable {
			return encodeRenewalLoss("renewal_attempt/"+phase, err)
		}
	}
	var transient executor.RenewalTransientFacts
	if errors.As(err, &transient) {
		wire := daemonproto.RenewalTransientError(transient)
		if wire.Code != daemonproto.CodeRenewalTransient {
			return wire
		}
		return retainWorkerProtocolCause(wire, err)
	}
	if category := sqlite.RenewalStoreCategory(err); category != "" {
		binding, _ := executor.LeaseBindingFromContext(ctx)
		attempt := &executor.RenewalTransientError{Binding: binding, Category: category, Phase: phase, Err: err}
		return retainWorkerProtocolCause(daemonproto.RenewalTransientError(attempt), err)
	}
	return encodeRenewalLoss("renewal_attempt/"+phase, err)
}
