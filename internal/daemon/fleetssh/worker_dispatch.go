package fleetssh

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
)

type workerOperation struct {
	selection daemonproto.WorkerLeaseParams
	binding   daemonproto.WorkerExecutionBinding
	token     string
	settles   bool
}

func decodeWorkerOperation(method string, raw json.RawMessage) (op workerOperation, code string) {
	var err error
	switch method {
	case host.MethodWorkerHeartbeat:
		err = decodeParams(raw, &struct{}{}, "fleet heartbeat")
	case daemonproto.MethodWorkerLease:
		op.selection, err = daemonproto.DecodeWorkerLeaseParamsForRecovery(raw)
	case daemonproto.MethodWorkerRenew:
		op.binding, err = daemonproto.DecodeWorkerRenewParams(raw)
	case daemonproto.MethodWorkerDecline:
		op.binding, err = daemonproto.DecodeWorkerDeclineParams(raw)
		op.settles = true
	case host.MethodWorkerAck:
		p, decodeErr := host.DecodeWorkerAckParams(raw)
		op.binding, op.token, err = p.WorkerExecutionBinding, p.LeaseToken, decodeErr
	case host.MethodWorkerProgress:
		p, decodeErr := host.DecodeWorkerProgressParams(raw)
		op.binding, op.token, err = p.WorkerExecutionBinding, p.LeaseToken, decodeErr
	case daemonproto.MethodWorkerComplete:
		p, decodeErr := daemonproto.DecodeWorkerCompleteParams(raw)
		op.binding, op.token, err = p.WorkerExecutionBinding, p.LeaseToken, decodeErr
		op.settles = true
	case daemonproto.MethodWorkerFail:
		p, decodeErr := daemonproto.DecodeWorkerFailParams(raw)
		op.binding, op.token, err = p.WorkerExecutionBinding, p.LeaseToken, decodeErr
		op.settles = true
	case daemonproto.MethodWorkerEscalate:
		p, decodeErr := daemonproto.DecodeWorkerEscalateParams(raw)
		op.binding, op.token, err = p.WorkerExecutionBinding, p.LeaseToken, decodeErr
		op.settles = true
	default:
		return op, codeMethodNotSupported
	}
	if err != nil {
		return op, transport.ProtocolCodeInvalid
	}
	return op, ""
}

type workerDispatch struct {
	authority Authority
	session   SessionBinding
	mu        sync.Mutex
	grants    map[string]issuedGrant
}

type issuedGrant struct {
	binding     daemonproto.WorkerExecutionBinding
	retainUntil time.Time
}

func safeWorkerRefusal(code string) *transport.ProtocolError {
	switch code {
	case daemonproto.CodeLeaseLost, transport.ProtocolCodeConflict:
		return refusalCode(code)
	default:
		return safeRefusal(code)
	}
}

func (d *workerDispatch) checkGrant(op workerOperation) bool {
	if op.binding.Lease == nil || (op.token != "" && op.token != op.binding.Lease.Token) {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return op.binding.MatchesFleetBinding(d.grants[op.binding.Lease.Token].binding)
}

// The channel-local grant set gates admission. The authority still owns atomic
// effect fencing, expiry, and races between an admitted call and Disconnect.
func (d *workerDispatch) request(ctx context.Context, request transport.Request, op workerOperation) (json.RawMessage, error) {
	if request.Method != daemonproto.MethodWorkerLease && request.Method != host.MethodWorkerHeartbeat && !d.checkGrant(op) {
		return nil, refusalCode(daemonproto.CodeLeaseLost)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := d.authority.Request(ctx, d.session, request)
	if err != nil {
		return nil, safeWorkerRefusal(errorCode(err))
	}
	switch request.Method {
	case host.MethodWorkerHeartbeat:
		if !validPollResult(raw) {
			return nil, refusalCode(transport.ProtocolCodeInternal)
		}
	case daemonproto.MethodWorkerLease:
		result, err := daemonproto.DecodeFleetLeaseResult(raw, op.selection)
		if err != nil || (result.Grant != nil && !d.captureGrant(*result.Grant, result.Remaining)) {
			return nil, refusalCode(transport.ProtocolCodeInternal)
		}
	case daemonproto.MethodWorkerRenew:
		ack, err := daemonproto.DecodeFleetRenewalAck(raw, op.binding)
		if err != nil {
			return nil, refusalCode(transport.ProtocolCodeInternal)
		}
		d.retainRenewedGrant(op.binding, ack.Remaining)
	default:
		if _, err := daemonproto.DecodeFleetWorkerAck(raw, op.binding); err != nil {
			return nil, refusalCode(transport.ProtocolCodeInternal)
		}
		if op.settles {
			d.mu.Lock()
			if op.binding.MatchesFleetBinding(d.grants[op.binding.Lease.Token].binding) {
				delete(d.grants, op.binding.Lease.Token)
			}
			d.mu.Unlock()
		}
	}
	return raw, nil
}

// Retention samples after an acknowledgment, so pruning an old binding
// cannot preempt the coordinator's advertised validity. The authority decides
// whether a retained binding still has permission to act.
func (d *workerDispatch) captureGrant(grant daemonproto.WorkerLeaseResult, remaining time.Duration) bool {
	binding := fleetGrantBinding(grant.ToTaskLease())
	d.mu.Lock()
	defer d.mu.Unlock()
	now := worker.FleetElapsedNow()
	for token, old := range d.grants {
		if !now.IsZero() && !now.Before(old.retainUntil) {
			delete(d.grants, token)
		}
	}
	if previous, exists := d.grants[grant.LeaseToken]; exists {
		return binding.MatchesFleetBinding(previous.binding)
	}
	d.grants[grant.LeaseToken] = issuedGrant{binding: binding, retainUntil: now.Add(remaining)}
	return true
}

func (d *workerDispatch) retainRenewedGrant(binding daemonproto.WorkerExecutionBinding, remaining time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	token := binding.Lease.Token
	grant := d.grants[token]
	if binding.MatchesFleetBinding(grant.binding) {
		now := worker.FleetElapsedNow()
		if candidate := now.Add(remaining); candidate.After(grant.retainUntil) {
			grant.retainUntil = candidate
			d.grants[token] = grant
		}
	}
}
