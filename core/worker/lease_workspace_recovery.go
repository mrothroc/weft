package worker

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

func holdRunWorkspaceRecovery(ctx context.Context, h *LeaseHandle, authority TaskLeaser, runErr error) {
	holder, ok := authority.(WorkspaceRecoveryHolder)
	var recovery *executor.WorkspaceResultRecoveryError
	if !ok || !errors.As(runErr, &recovery) || recovery == nil || recovery.Allocation == "" {
		return
	}
	binding := h.Binding()
	log := slog.With("task_id", binding.TaskID, "run_id", binding.Run.RunID,
		"lease_fingerprint", LeaseID(binding.Lease), "allocation", recovery.Allocation)
	retryWorkspaceRecoveryHold(ctx, log, h.LeaseRootValidity, func(attempt context.Context) error {
		return holder.HoldWorkspaceRecovery(attempt, binding.Lease, daemonproto.TmpdirRecoveryHoldReason, recovery.Allocation)
	})
}

// retryWorkspaceRecoveryHold repeats unconfirmed hold attempts with bounded
// backoff while validity reports a live ordinary-effect budget.
func retryWorkspaceRecoveryHold(ctx context.Context, log *slog.Logger, validity func() (time.Duration, <-chan struct{}, error), hold func(context.Context) error) {
	for delay := 100 * time.Millisecond; ; delay = min(2*delay, 2*time.Second) {
		// This is the ordinary-effect budget from the latest confirmed renewal.
		remaining, revoked, err := validity()
		if err != nil {
			log.ErrorContext(ctx, "workspace recovery hold could not be confirmed", "error", err)
			return
		}
		attempt, cancel := context.WithTimeout(ctx, remaining)
		err = hold(attempt)
		cancel()
		if err == nil {
			return
		}
		if workspaceRecoveryHoldRefused(err) {
			log.ErrorContext(ctx, "workspace recovery hold refused", "error", err)
			return
		}
		log.WarnContext(ctx, "workspace recovery hold attempt unconfirmed", "error", err)
		timer := time.NewTimer(min(delay, remaining))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			log.ErrorContext(ctx, "workspace recovery hold unconfirmed when the run ended", "error", errors.Join(err, context.Cause(ctx)))
			return
		case <-revoked:
			timer.Stop()
			log.ErrorContext(ctx, "workspace recovery hold unconfirmed when the lease was revoked", "error", err)
			return
		}
	}
}

func workspaceRecoveryHoldRefused(err error) bool {
	if errors.Is(err, executor.ErrLeaseLost) || errors.Is(err, executor.ErrLeaseExpired) ||
		errors.Is(err, executor.ErrLeaseNotFound) || errors.Is(err, executor.ErrNotRegistered) {
		return true
	}
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol == nil {
		return false
	}
	switch protocol.Code {
	case daemonproto.CodeInvalidParams, "METHOD_NOT_SUPPORTED", "METHOD_NOT_FOUND", "NOT_FOUND", "UNAUTHORIZED", "FORBIDDEN":
		return true
	default:
		return false
	}
}
