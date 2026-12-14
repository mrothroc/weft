package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"wefthq.dev/weft/internal/daemon/escalation"
	weftlocal "wefthq.dev/weft/plugins/weft-local"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func schedulerResult(method string, request, result any) (json.RawMessage, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if _, err = daemonproto.DecodeSchedulerLifecycleResponse(method, request, raw); err != nil {
		return nil, err
	}
	return raw, nil
}
func schedulerError(a daemonproto.SchedulerAcquisition, err error) error {
	var pe *transport.ProtocolError
	if errors.As(err, &pe) && pe.ErrorKind() == daemonproto.ErrorKindLifecycleFenced {
		return daemonproto.EncodeSchedulerAcquisitionFencingError(a, "unknown")
	}
	return lifecycleBridgeError(err)
}
func (b *daemonSchedulerBackend) handleLifecycleContract(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeSchedulerLifecycleContractParams(raw)
	if err != nil {
		return nil, err
	}
	port, ok := b.store.(storage.SchedulerLifecycleStore)
	if !ok {
		return nil, lifecycleBridgeUnavailable()
	}
	r, err := port.SchedulerLifecycleContract(ctx)
	if err != nil {
		return nil, lifecycleBridgeUnavailable()
	}
	return schedulerResult(daemonproto.MethodSchedulerLifecycleContract, p, r)
}
func (b *daemonSchedulerBackend) handleLifecycleApply(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeSchedulerLifecycleApplyParams(raw)
	if err != nil {
		return nil, err
	}
	port, ok := b.store.(storage.SchedulerLifecycleStore)
	if !ok {
		return nil, lifecycleBridgeUnavailable()
	}
	r, err := b.taskSvc.ApplySchedulerLifecycle(ctx, port, p, b.queue.AdmissionTime)
	if err != nil {
		var fenced *transport.ProtocolError
		if errors.As(err, &fenced) && fenced.ErrorKind() == daemonproto.ErrorKindLifecycleFenced {
			return nil, schedulerError(p.Acquisition, err)
		}
		if p.Command.Kind == "progress" || p.Command.Kind == "workflow_state" {
			var report error
			message := "workflow state report"
			percentage := 0
			if p.Command.Kind == "progress" {
				message = *p.Command.Notes
				percentage = *p.Command.Percentage
			}
			cleanup, cancel := detachedRequestTimeout(ctx, 10*time.Second)
			defer cancel()
			diagnosticErr := port.WithSchedulerDiagnostic(cleanup, p.Acquisition, b.queue.AdmissionTime, func(tx storage.Store) error {
				report = b.taskSvc.InTransaction(tx).RecordProgressFailure(cleanup, p.Acquisition.TaskID, percentage, message, err)
				return nil
			})
			if diagnosticErr != nil {
				return nil, schedulerError(p.Acquisition, diagnosticErr)
			}
			return nil, hostproto.EncodeProgressReportError(ctx, report)
		}
		return nil, schedulerError(p.Acquisition, err)
	}
	if r.Receipt.PauseID != nil {
		outbox, ok := b.store.(storage.EscalationOutboxStore)
		if !ok {
			return nil, lifecycleBridgeUnavailable()
		}
		if e := deliverPendingSchedulerEscalation(ctx, outbox, *r.Receipt.PauseID); e != nil {
			if busy := weftlocal.InboxBusyProtocol(e); busy != nil {
				return nil, busy
			}
			return nil, lifecycleBridgeError(e)
		}
	}
	return schedulerResult(daemonproto.MethodSchedulerLifecycleApply, p, r)
}
func deliverPendingSchedulerEscalation(ctx context.Context, outbox storage.EscalationOutboxStore, id string) error {
	ctx, cancel := escalation.WithInboxBudget(ctx)
	defer cancel()
	return visitPendingEscalations(ctx, outbox, func(p storage.PendingEscalation) error {
		if p.PauseID != id {
			return nil
		}
		return deliverWorkerEscalation(ctx, outbox, p)
	})
}

func (b *daemonSchedulerBackend) handleLeaseLost(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeSchedulerLeaseLostParams(raw)
	if err != nil {
		return nil, err
	}
	if _, err = b.queue.UpdateAcquisition(ctx, p.Acquisition, daemonproto.MethodSchedulerLeaseLost, 0); err != nil {
		return nil, schedulerError(p.Acquisition, err)
	}
	return schedulerResult(daemonproto.MethodSchedulerLeaseLost, p, daemonproto.SchedulerAcquisitionAckResult{Version: 1, Acquisition: p.Acquisition, Operation: daemonproto.MethodSchedulerLeaseLost, Result: "revoked"})
}
