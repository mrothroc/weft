package dispatch

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

// SchedulerDispatchTransferer is the selected provider's transfer effect. The
// producer negotiates the complete roster before its first capacity reservation.
type SchedulerDispatchTransferer interface {
	TransferSchedulerDispatch(context.Context, daemonproto.SchedulerDispatchTransferParams) (daemonproto.SchedulerDispatchTransferResult, error)
}

func (s *Service) transferScheduler(ctx context.Context, r admissionstore.Record, q TaskEnqueuer, b daemonproto.DispatchLifecycleBackend, e daemonproto.DispatchLifecycleReadParams) error {
	intent, err := s.journal().SchedulerTransferIntent(ctx, r, e)
	if err != nil {
		return err
	}
	snapshot, err := readSchedulerTarget(ctx, q, b, e)
	if err != nil {
		return SafeLifecycleDiagnostic(err)
	}
	if receipt := snapshot.transfer; receipt != nil {
		if receipt.Origin != intent.Origin || receipt.Source != intent.Source || receipt.Binding != e.Binding {
			return admissionstore.ErrConflict
		}
		stopSchedulerRenewal(ctx)
		return nil
	}
	port, ok := q.(SchedulerDispatchTransferer)
	if !ok {
		return NewProviderLifecycleUnavailable("selected daemon provider", "scheduler transfer", nil)
	}
	raw, err := json.Marshal(intent)
	if err != nil {
		return err
	}
	if _, err = daemonproto.DecodeSchedulerDispatchTransferParams(raw); err != nil {
		return err
	}
	// Once transfer may have reached the provider, unresolved delivery must
	// expire instead of being prolonged by selection maintenance.
	// Stop and join before publishing the transfer: a concurrent extension
	// must not cancel preparation after the transfer consumes its source.
	stopSchedulerRenewal(ctx)
	result, err := port.TransferSchedulerDispatch(ctx, intent)
	if err != nil {
		return SafeLifecycleDiagnostic(err)
	}
	raw, err = json.Marshal(result)
	if err != nil {
		return err
	}
	if _, err = daemonproto.DecodeSchedulerLifecycleResponse(daemonproto.MethodSchedulerDispatchTransfer, intent, raw); err != nil {
		return err
	}
	// A reply is correlated evidence, but the current target snapshot is the
	// source of truth for subsequent retries and guarded acceptance.
	snapshot, err = readSchedulerTarget(ctx, q, b, e)
	if err != nil {
		return SafeLifecycleDiagnostic(err)
	}
	if snapshot.transfer == nil || snapshot.transfer.Origin != intent.Origin || snapshot.transfer.Source != intent.Source {
		return admissionstore.ErrRecovery
	}
	return nil
}

func (s *Service) retireRejectedScheduler(ctx context.Context, r admissionstore.Record, q TaskEnqueuer, b daemonproto.DispatchLifecycleBackend, e daemonproto.DispatchLifecycleReadParams) error {
	slot, err := s.journal().SchedulerCapacityForAdmission(ctx, r)
	if err != nil {
		return err
	}
	if slot.RetiredAt != nil {
		if slot.Settlement == nil || slot.Settlement.Rejected == nil {
			return admissionstore.ErrSchedulerCapacityFence
		}
		return nil
	}
	snapshot, err := readSchedulerTarget(ctx, q, b, e)
	if err != nil {
		return err
	}
	if snapshot.transfer == nil {
		// The compensated candidate never consumed its selection. Its exact
		// source release/resolution, not this candidate alone, retires quota.
		return nil
	}
	_, err = s.journal().RetireSchedulerCapacity(ctx, slot, admissionstore.SchedulerCapacitySettlement{Rejected: &admissionstore.SchedulerRejectionProof{Snapshot: snapshot.DispatchLifecycleReadResult, Transfer: *snapshot.transfer}})
	return err
}

type schedulerTargetSnapshot struct {
	daemonproto.DispatchLifecycleReadResult
	transfer *daemonproto.SchedulerDispatchTransferReceipt
}

func readSchedulerTarget(ctx context.Context, q TaskEnqueuer, b daemonproto.DispatchLifecycleBackend, p daemonproto.DispatchLifecycleReadParams) (out schedulerTargetSnapshot, err error) {
	result, err := b.Read(ctx, p)
	if err != nil {
		return out, SafeLifecycleDiagnostic(err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return out, err
	}
	decoded, err := daemonproto.DecodeDispatchLifecycleResponse(p, raw)
	if err != nil {
		return out, err
	}
	out.DispatchLifecycleReadResult = decoded.(daemonproto.DispatchLifecycleReadResult)
	port, ok := q.(SchedulerBackend)
	if !ok {
		return out, NewProviderLifecycleUnavailable("selected daemon provider", "scheduler projection", nil)
	}
	request := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: p.ExpectedProviderNamespace, RepoRoot: p.Binding.RepoRoot, RunID: p.Binding.RunID, Limit: 1}
	projection, err := schedulerCall(ctx, daemonproto.MethodSchedulerDispatchReconcile, request, port.ReconcileSchedulerDispatch)
	if err != nil {
		return out, err
	}
	for _, observation := range projection.Observations {
		if observation.Lifecycle.Binding != p.Binding || observation.Lifecycle.Handle != p.Handle {
			return out, admissionstore.ErrConflict
		}
		receipt := observation.Transfer
		out.transfer = &receipt
	}
	return out, nil
}
