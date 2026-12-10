package fleetssh

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
)

type workerClient struct {
	peer      PeerSession
	selection daemonproto.WorkerLeaseParams
	now       func() time.Time
	mu        sync.Mutex
	grants    map[string]*workerGrant
}

type workerGrant struct {
	binding  daemonproto.WorkerExecutionBinding
	taskID   string
	ttl      time.Duration
	deadline time.Time
}

func newWorkerClient(peer PeerSession, selection daemonproto.WorkerLeaseParams, now func() time.Time) *workerClient {
	if now == nil {
		now = worker.FleetElapsedNow
	}
	return &workerClient{peer: peer, selection: selection, now: now, grants: make(map[string]*workerGrant)}
}

func (c *workerClient) FleetElapsedNow() time.Time { return c.now() }

func fleetGrantBinding(lease executor.TaskLease) daemonproto.WorkerExecutionBinding {
	ctx := executor.WithLeaseBinding(context.Background(), executor.LeaseBinding{
		Run: lease.Run, Lease: lease.Run.Lease, ExecutionID: lease.ExecutionID, TaskID: lease.TaskID,
	})
	return daemonproto.BindingFromContext(ctx)
}

func (c *workerClient) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	start := c.now()
	if start.IsZero() {
		return nil, executor.ErrLeaseLost
	}
	raw, err := c.call(ctx, daemonproto.MethodWorkerLease, c.selection)
	if err != nil {
		return nil, err
	}
	result, err := daemonproto.DecodeFleetLeaseResult(raw, c.selection)
	if err != nil {
		return nil, refusalCode(transport.ProtocolCodeInvalid)
	}
	if result.NoWork {
		return nil, executor.ErrNoTasks
	}
	deadline, err := worker.FleetLeaseDeadline(start, c.now(), result.Remaining)
	if err != nil {
		return nil, executor.ErrLeaseLost
	}
	lease := result.Grant.ToTaskLease()
	c.mu.Lock()
	defer c.mu.Unlock()
	if current := c.grants[lease.LeaseToken]; current != nil {
		if !current.binding.MatchesFleetBinding(fleetGrantBinding(lease)) {
			return nil, refusalCode(transport.ProtocolCodeInvalid)
		}
		// A repeated grant reply cannot add time to its original grant.
		if deadline.Before(current.deadline) {
			current.deadline = deadline
		}
	} else {
		c.grants[lease.LeaseToken] = &workerGrant{
			binding: fleetGrantBinding(lease), taskID: lease.TaskID, ttl: lease.LeaseTimeout, deadline: deadline,
		}
	}
	return &lease, nil
}

func (c *workerClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, refusalCode(transport.ProtocolCodeInvalid)
	}
	return c.peer.Call(ctx, method, raw)
}

func (c *workerClient) admit(ctx context.Context, token string, ref *executor.LeaseRef) (daemonproto.WorkerExecutionBinding, *workerGrant, time.Time, time.Time, error) {
	binding := daemonproto.BindingFromContext(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	now, grant := c.now(), c.grants[token]
	if grant == nil || !binding.MatchesFleetBinding(grant.binding) || (ref != nil && *ref != *grant.binding.Lease) {
		return binding, nil, time.Time{}, time.Time{}, executor.ErrLeaseLost
	}
	if now.IsZero() || !now.Before(grant.deadline) {
		delete(c.grants, token)
		return binding, nil, time.Time{}, time.Time{}, executor.ErrLeaseLost
	}
	return binding, grant, now, grant.deadline, nil
}

type fleetEffectKey struct{}

func (c *workerClient) guard(ctx context.Context, token string, grant *workerGrant) context.Context {
	return context.WithValue(ctx, fleetEffectKey{}, func() error {
		c.mu.Lock()
		defer c.mu.Unlock()
		now := c.now()
		if c.grants[token] != grant || now.IsZero() || !now.Before(grant.deadline) {
			return executor.ErrLeaseLost
		}
		return nil
	})
}

func checkFleetEffect(ctx context.Context) error {
	if check, ok := ctx.Value(fleetEffectKey{}).(func() error); ok {
		return check()
	}
	return nil
}

func (c *workerClient) effect(ctx context.Context, method, token string, ref *executor.LeaseRef, params any, settles bool) error {
	binding, grant, _, _, err := c.admit(ctx, token, ref)
	if err != nil {
		return err
	}
	raw, err := c.call(c.guard(ctx, token, grant), method, params)
	if err != nil {
		return c.effectError(token, grant, err)
	}
	if _, err := daemonproto.DecodeFleetWorkerAck(raw, binding); err != nil {
		return refusalCode(transport.ProtocolCodeInvalid)
	}
	if settles {
		c.forget(token, grant)
	}
	return nil
}

func (c *workerClient) forget(token string, grant *workerGrant) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.grants[token] == grant {
		delete(c.grants, token)
	}
}

func (c *workerClient) effectError(token string, grant *workerGrant, err error) error {
	if code := errorCode(err); code != daemonproto.CodeLeaseLost && !errors.Is(err, executor.ErrLeaseLost) {
		return err
	}
	c.forget(token, grant)
	return &executor.LeaseLostError{Loss: executor.LeaseLoss{
		Lease: *grant.binding.Lease, ExecutionID: grant.binding.ExecutionID, TaskID: grant.taskID,
		Reason: executor.LeaseLossRenewalUnavailable, ObservedAt: time.Now().UTC(),
	}, Err: err}
}

func (c *workerClient) AckTask(ctx context.Context, token string) error {
	return c.effect(ctx, host.MethodWorkerAck, token, nil, host.LeaseTokenParams{
		WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token,
	}, false)
}

func (c *workerClient) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	binding, grant, start, prior, err := c.admit(ctx, ref.Token, &ref)
	if err != nil {
		return worker.LeaseRenewal{}, err
	}
	raw, err := c.call(c.guard(ctx, ref.Token, grant), daemonproto.MethodWorkerRenew, binding)
	if err != nil {
		return worker.LeaseRenewal{}, c.effectError(ref.Token, grant, err)
	}
	ack, err := daemonproto.DecodeFleetRenewalAck(raw, binding)
	if err != nil || ack.Remaining > grant.ttl {
		return worker.LeaseRenewal{}, refusalCode(transport.ProtocolCodeInvalid)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	receipt := c.now()
	deadline, err := worker.FleetLeaseDeadline(start, receipt, ack.Remaining)
	if err != nil || !receipt.Before(prior) || c.grants[ref.Token] != grant || !grant.deadline.Equal(prior) {
		return worker.LeaseRenewal{}, executor.ErrLeaseLost
	}
	grant.deadline = deadline
	return worker.LeaseRenewal{Lease: ref, FleetRemaining: ack.Remaining}, nil
}

func (c *workerClient) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	return c.effect(ctx, daemonproto.MethodWorkerDecline, ref.Token, &ref, daemonproto.BindingFromContext(ctx), true)
}

func (c *workerClient) Progress(ctx context.Context, token string, percentage int, message string) error {
	return c.effect(ctx, host.MethodWorkerProgress, token, nil, host.WorkerProgressParams{
		LeaseToken: token, Percentage: percentage, Message: message, WorkerExecutionBinding: daemonproto.BindingFromContext(ctx),
	}, false)
}

func (c *workerClient) Complete(ctx context.Context, token string, result executor.RunResult) error {
	return c.effect(ctx, daemonproto.MethodWorkerComplete, token, nil, daemonproto.WorkerCompleteParams{
		LeaseToken: token, Result: result, WorkerExecutionBinding: daemonproto.BindingFromContext(ctx),
	}, true)
}

func (c *workerClient) Fail(ctx context.Context, token, reason string) error {
	return c.FailWithDrain(ctx, token, reason, executor.ProcessDrainEvidenceFromContext(ctx))
}

func (c *workerClient) FailWithDrain(ctx context.Context, token, reason string, drain executor.DrainEvidence) error {
	return c.effect(ctx, daemonproto.MethodWorkerFail, token, nil, daemonproto.WorkerFailParams{
		LeaseToken: token, Reason: reason, WorkerExecutionBinding: daemonproto.BindingFromContext(ctx),
		ProcessDrain: wireFleetDrain(drain),
	}, true)
}

func (c *workerClient) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	return c.EscalateWithDrain(ctx, token, event, executor.ProcessDrainEvidenceFromContext(ctx))
}

func (c *workerClient) EscalateWithDrain(ctx context.Context, token string, event executor.EscalationEvent, drain executor.DrainEvidence) error {
	return c.effect(ctx, daemonproto.MethodWorkerEscalate, token, nil, daemonproto.WorkerEscalateParams{
		LeaseToken: token, Event: event, WorkerExecutionBinding: daemonproto.BindingFromContext(ctx),
		ProcessDrain: wireFleetDrain(drain),
	}, true)
}

func wireFleetDrain(drain executor.DrainEvidence) *daemonproto.ProcessDrain {
	if drain.State == "" {
		return nil
	}
	return &daemonproto.ProcessDrain{State: drain.State, Evidence: drain.Evidence, Reason: drain.Reason}
}
