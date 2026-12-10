package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
)

var _ worker.LeaseRenewer = (*pluginWorkerBackend)(nil)
var _ worker.LeaseDecliner = (*pluginWorkerBackend)(nil)
var _ worker.WorkspaceRecoveryHolder = (*pluginWorkerBackend)(nil)
var _ worker.LeaseRenewer = (*pluginWorkerCredentialBackend)(nil)
var _ worker.LeaseDecliner = (*pluginWorkerCredentialBackend)(nil)
var _ worker.WorkspaceRecoveryHolder = (*pluginWorkerCredentialBackend)(nil)

func (b *pluginWorkerBackend) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.ExecutionID == "" || binding.TaskID == "" || binding.Lease != ref || ref.Token == "" || ref.Generation == "" {
		return worker.LeaseRenewal{}, fmt.Errorf("worker_renew requires the bound complete acquisition reference")
	}
	var ack worker.LeaseRenewal
	if err := b.route(ctx, daemonproto.MethodWorkerRenew, daemonproto.BindingFromContext(ctx), &ack); err != nil {
		err = daemonproto.DecodeRenewalError(ctx, err)
		var transient executor.RenewalTransientFacts
		if errors.As(err, &transient) {
			return worker.LeaseRenewal{}, err
		}
		provider := "none configured"
		if b.router != nil && b.router.DaemonProviderName() != "" {
			provider = b.router.DaemonProviderName()
		}
		// Definitive loss reports its reason. Unavailability, including a renewal_unavailable loss, reports its cause.
		var lost *executor.LeaseLostError
		if errors.As(err, &lost) && lost != nil && lost.Loss.Reason != executor.LeaseLossRenewalUnavailable {
			slog.Warn("worker refuses execution: lease lost",
				"method", daemonproto.MethodWorkerRenew, "provider", provider,
				"reason", string(lost.Loss.Reason), "task_id", lost.Loss.TaskID, "execution_id", lost.Loss.ExecutionID)
		} else {
			slog.Warn("worker refuses execution: renewal unavailable",
				"method", daemonproto.MethodWorkerRenew, "provider", provider, "cause", err.Error())
		}
		return worker.LeaseRenewal{}, fmt.Errorf("worker_renew refused or unavailable from provider %s: %w", provider, err)
	}
	validity := ack.ExpiresAt.Sub(ack.ServerTime)
	if ack.Lease != ref || ack.ServerTime.IsZero() || ack.ExpiresAt.IsZero() || validity <= 0 || !ack.ServerTime.Add(validity).Equal(ack.ExpiresAt) {
		return worker.LeaseRenewal{}, fmt.Errorf("worker_renew returned no matching finite authority")
	}
	return ack, nil
}

func (b *pluginWorkerBackend) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.ExecutionID == "" || binding.TaskID == "" || binding.Lease != ref || ref.Token == "" || ref.Generation == "" {
		return fmt.Errorf("worker_decline requires the bound complete acquisition reference")
	}
	return b.route(ctx, daemonproto.MethodWorkerDecline, daemonproto.BindingFromContext(ctx), nil)
}

func (b *pluginWorkerBackend) HoldWorkspaceRecovery(ctx context.Context, ref executor.LeaseRef, reason, locator string) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.TaskID == "" || binding.Lease != ref {
		return daemonproto.Error(daemonproto.CodeInvalidParams, "worker_hold_workspace_recovery requires the bound acquisition reference")
	}
	params := daemonproto.WorkerHoldWorkspaceRecoveryParams{
		WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), Reason: reason, RuntimeLocator: locator,
	}
	raw, err := marshalPluginWorkerParams(params)
	if err != nil {
		return err
	}
	if _, err := daemonproto.DecodeWorkerHoldWorkspaceRecoveryParams(raw); err != nil {
		return err
	}
	return b.route(ctx, daemonproto.MethodWorkerHoldWorkspaceRecovery, params, nil)
}
