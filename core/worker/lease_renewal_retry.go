package worker

import (
	"context"
	"errors"
	"sync"
	"time"
	"wefthq.dev/weft/core/executor"
)

type renewalReply struct {
	ack       LeaseRenewal
	err       error
	completed time.Time
}

var errRenewalAbandoned = errors.New("renewal attempt abandoned")
var errRenewalYieldedToEntry = errors.New("heartbeat retry yielded to managed entry")

type renewalRequest struct {
	mu                 sync.Mutex
	ctx                context.Context
	cancel             context.CancelCauseFunc
	returned           bool
	settlementCanceled bool
}

func (r *renewalRequest) abandon() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.returned && r.ctx.Err() == nil {
		r.settlementCanceled = true
		r.cancel(errRenewalAbandoned)
	}
}

func (r *renewalRequest) completed(err error) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.returned = true
	return r.settlementCanceled && context.Cause(r.ctx) == errRenewalAbandoned &&
		(errors.Is(err, errRenewalAbandoned) || errors.Is(err, context.Canceled))
}

// requestRenewal permits no overlapping replacement of a cancelled call. An
// uncooperative provider can leave one goroutine, but never a retry swarm. A
// rolling campaign retains its original confirmed deadline and watchdog.
func (c *renewalController) requestRenewal(initial, resume bool, entryRequested <-chan struct{}) (renewalReply, time.Time, error) {
	const maxRetries = 3
	for retry := 0; retry <= maxRetries; retry++ {
		reply, start, deadline, err := c.requestRenewalAttempt(initial, resume)
		if err != nil {
			return renewalReply{}, start, err
		}
		if reply.err == nil && !reply.completed.Before(deadline) {
			reply.err = &executor.RenewalTransientError{Binding: c.handle.binding, Category: "deadline_exceeded", Phase: "renewal_update", Err: errors.New("renewal reply arrived after its RPC deadline")}
		}
		if reply.err == nil || initial || retry == maxRetries || !executor.IsRenewalTransient(reply.err, c.handle.binding) {
			return reply, start, nil
		}
		if err := c.handle.Check(); err != nil {
			if c.handle.LossError() == nil {
				err = errRenewalAbandoned
			}
			return renewalReply{}, start, err
		}
		delay := min((10*time.Millisecond)<<retry, c.cadence/4)
		if delay <= 0 || !c.now().Add(delay).Before(deadline) {
			return reply, start, nil
		}
		if err := c.waitRenewal(delay, entryRequested); errors.Is(err, errRenewalYieldedToEntry) {
			return reply, start, nil
		} else if err != nil {
			return renewalReply{}, start, err
		}
	}
	return renewalReply{}, time.Time{}, errors.New("renewal retry budget exhausted")
}

func (c *renewalController) requestRenewalAttempt(initial, resume bool) (renewalReply, time.Time, time.Time, error) {
	if err := c.handle.Check(); err != nil {
		if c.handle.LossError() == nil {
			err = errRenewalAbandoned
		}
		return renewalReply{}, time.Time{}, time.Time{}, err
	}
	c.mu.Lock()
	start, deadline := c.now(), c.deadline
	if initial {
		deadline = start.Add(initialRenewalTimeout(c.cadence, c.validity, resume))
	}
	c.mu.Unlock()
	if (c.fleet && start.IsZero()) || !start.Before(deadline) {
		return renewalReply{}, start, deadline, c.expiredRenewal()
	}
	requestDeadline := deadline
	if initial || c.fleet {
		requestDeadline = time.Now().Add(deadline.Sub(start))
	}
	deadlineCtx, cancel := c.requestContext(c.handle.Context(), requestDeadline)
	defer cancel()
	ctx, cancelRequest := context.WithCancelCause(deadlineCtx)
	defer cancelRequest(context.Canceled)
	request := &renewalRequest{ctx: ctx, cancel: cancelRequest}
	replies := make(chan renewalReply, 1)
	c.handle.mu.Lock()
	active := c.handle.state == leaseActive && !c.handle.outcome.Accepted()
	if active {
		go c.publishRenewal(request, replies)
	}
	c.handle.mu.Unlock()
	if !active {
		return renewalReply{}, start, deadline, errRenewalAbandoned
	}
	reply, returned, abandoned := c.awaitRenewal(request, replies)
	if abandoned || reply.err == errRenewalAbandoned {
		return renewalReply{}, start, deadline, errRenewalAbandoned
	}
	if !initial && !c.now().Before(deadline) {
		return renewalReply{}, start, deadline, c.expiredRenewal()
	}
	if !returned {
		return renewalReply{}, start, deadline, c.unavailable(context.Cause(ctx))
	}
	return reply, start, deadline, nil
}

func (c *renewalController) publishRenewal(request *renewalRequest, replies chan<- renewalReply) {
	ack, err := c.renewer.RenewLease(request.ctx, c.handle.binding.Lease)
	settlementCancellation := request.completed(err)
	if loss := c.matchingLoss(err); loss != nil {
		// Transports can return the local loss through context.Cause, even
		// wrapped. Only a distinct refusal is new evidence from the provider.
		if loss == c.handle.outcome.LossError() || errors.Is(context.Cause(request.ctx), loss) {
			err = errRenewalAbandoned
		} else if !settlementCancellation || loss.Loss.Reason != executor.LeaseLossRenewalUnavailable {
			c.handle.loseRenewalRefusal(loss, err)
		}
	}
	replies <- renewalReply{ack, err, c.now()}
}

func (c *renewalController) awaitRenewal(request *renewalRequest, replies <-chan renewalReply) (renewalReply, bool, bool) {
	var reply renewalReply
	returned := false
	select {
	case reply = <-replies:
		returned = true
	case <-c.settlement:
		request.abandon()
		return reply, false, true
	case <-request.ctx.Done():
		select {
		case reply = <-replies:
			returned = true
		default:
		}
	}
	// Local settlement/cancellation never substitutes for authority loss.
	if !c.handle.Active() {
		return reply, returned, true
	}
	return reply, returned, false
}

func (c *renewalController) waitRenewal(delay time.Duration, entryRequested <-chan struct{}) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		// Prefer an already-waiting entry when both signals are ready.
		select {
		case <-entryRequested:
			return errRenewalYieldedToEntry
		default:
			return nil
		}
	case <-entryRequested:
		return errRenewalYieldedToEntry
	case <-c.settlement:
		return errRenewalAbandoned
	case <-c.handle.Context().Done():
		return errRenewalAbandoned
	}
}

func (c *renewalController) expiredRenewal() error {
	c.handle.loseRenewal(executor.LeaseLossExpired, errors.New("confirmed renewal deadline expired"))
	return c.handle.LossError()
}
