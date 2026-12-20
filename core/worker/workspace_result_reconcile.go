package worker

import (
	"context"
	"errors"
	"sync"
	"time"

	"wefthq.dev/weft/core/executor"
)

type workspaceResultReconciliation struct {
	once         sync.Once
	decision     sync.Once
	decided      chan struct{}
	repair       bool
	workspace    *executor.Workspace
	ctx          context.Context
	caller       context.Context
	cancel       func()
	subscription *renewalSubscription
	err          error
}

func (p *leaseWorkspaceProvisioner) ReconcileWorkspaceResult(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef) error {
	if executor.WorkspaceActivityReconciliationRequested(ctx) {
		return p.reconcileWorkspaceActivity(ctx, ws, ref)
	}
	join, err := p.beginResultReconciliation(ctx, ws, ref)
	if err != nil {
		return err
	}
	return join()
}

// beginResultReconciliation closes physical admission and captures one finite
// frontier before waiting. It never closes authority renewal admission.
func (p *leaseWorkspaceProvisioner) beginResultReconciliation(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef) (func() error, error) {
	r, err := p.captureResultReconciliation(ctx, ws, ref)
	if err != nil {
		return nil, err
	}
	r.decision.Do(func() {
		// The real latch can precede callback error metadata. Never probe disk under
		// controller, observer or provisioner metadata locks.
		stale := executor.WorktreeRecordActivityStale(ws.RootDir)
		p.observer.mu.Lock()
		s := r.subscription
		r.repair = s.err != nil || stale
		r.err = context.Cause(r.ctx)
		s.repair = r.repair && r.err == nil
		s.forceReplay = stale
		s.deciding = false
		select {
		case s.cue <- struct{}{}:
		default:
		}
		p.observer.mu.Unlock()
		if r.err != nil {
			s.cancel()
		}
		if !r.repair {
			r.cancel()
		}
		close(r.decided)
	})
	return func() error { return p.joinResultReconciliation(r) }, nil
}

func (p *leaseWorkspaceProvisioner) captureResultReconciliation(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef) (*workspaceResultReconciliation, error) {
	caller := ctx
	ctx, limitCancel := context.WithTimeout(ctx, executor.TerminalDrainBudget)
	transferred := false
	defer func() {
		if !transferred {
			limitCancel()
		}
	}()
	if err := p.handle.Check(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.checkRecordingWorkspaceLocked(ws, ref); err != nil {
		return nil, err
	}
	if p.readiness != nil {
		return p.readiness, nil
	}
	if p.closeErr != nil {
		return nil, p.closeErr
	}
	var readiness *workspaceResultReconciliation
	err := p.withWorkspaceRecordingAuthority(ctx, ref, func(s *renewalSubscription, frontier renewalRecord, remaining time.Duration) error {
		if s.live != nil && !s.live.finished {
			return errors.New("workspace activity reconciliation is still in progress")
		}
		bound, unbind := p.handle.boundCall(ctx)
		recordCtx, cancel := context.WithTimeout(bound, remaining)
		readiness = &workspaceResultReconciliation{ctx: recordCtx, cancel: func() { cancel(); unbind(); limitCancel() }, subscription: s, decided: make(chan struct{}), workspace: ws, caller: caller}
		p.readiness = readiness
		transferred = true
		s.closing = true
		s.deciding = true
		s.frontier = &frontier
		s.frontierContext = recordCtx
		s.frontierAttempts = 2
		if !s.working && s.lastAttempt == frontier.epoch && s.err != nil {
			s.frontierAttempts = 1
		}
		s.pending = nil
		select {
		case s.cue <- struct{}{}:
		default:
		}
		return nil
	})
	return readiness, err
}

func (p *leaseWorkspaceProvisioner) checkRecordingWorkspaceLocked(ws *executor.Workspace, ref executor.LeaseRef) error {
	if p.setupErr != nil {
		return p.setupErr
	}
	if ws == nil || ws != p.workspace || ref != p.handle.binding.Lease || ws.RunID != p.handle.binding.Run.RunID || ws.TaskID != p.handle.binding.TaskID {
		return errors.New("workspace result reconciliation identity does not match acquisition")
	}
	return nil
}

// withWorkspaceRecordingAuthority runs a metadata-only capture under p.mu and
// the controller and observer locks, in renewal publication order.
func (p *leaseWorkspaceProvisioner) withWorkspaceRecordingAuthority(ctx context.Context, ref executor.LeaseRef, capture func(*renewalSubscription, renewalRecord, time.Duration) error) error {
	c := p.handle.renewal
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handle.mu.Lock()
	remaining := c.deadline.Sub(c.now())
	active := !c.stopped && c.handle.checkLocked() == nil && remaining > 0
	c.handle.mu.Unlock()
	if !active {
		return errors.New("workspace result reconciliation requires active confirmed authority")
	}
	p.observer.mu.Lock()
	defer p.observer.mu.Unlock()
	s := p.observer.subscriptions[ref]
	reply, known := p.observer.replies[ref]
	if !known || s == nil || s.closing || c.epoch != p.observer.epochs[ref] || p.close == nil {
		return errors.New("workspace result reconciliation lacks accepted published activity")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return capture(s, renewalRecord{reply, c.epoch}, min(remaining, executor.TerminalDrainBudget))
}

func (p *leaseWorkspaceProvisioner) reconcileWorkspaceActivity(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef) error {
	ctx, cancel := context.WithTimeout(ctx, executor.TerminalDrainBudget)
	defer cancel()
	if err := p.handle.Check(); err != nil {
		return err
	}
	subscription, request, cancelReplay, err := p.captureWorkspaceActivity(ctx, ws, ref)
	if err != nil {
		return err
	}
	if cancelReplay != nil {
		defer cancelReplay()
	}
	select {
	case <-request.done:
	case <-subscription.done:
	case <-request.ctx.Done():
	case <-ctx.Done():
	}
	return p.joinWorkspaceActivity(ctx, subscription, request, cancelReplay != nil)
}

func (p *leaseWorkspaceProvisioner) captureWorkspaceActivity(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef) (*renewalSubscription, *workspaceActivityReplay, func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.checkRecordingWorkspaceLocked(ws, ref); err != nil {
		return nil, nil, nil, err
	}
	if p.closeErr != nil {
		return nil, nil, nil, p.closeErr
	}
	var subscription *renewalSubscription
	var request *workspaceActivityReplay
	var cancelReplay func()
	err := p.withWorkspaceRecordingAuthority(ctx, ref, func(s *renewalSubscription, frontier renewalRecord, remaining time.Duration) error {
		subscription = s
		if s.live != nil && (!s.live.finished || s.live.record.epoch == frontier.epoch) {
			request = s.live
			return nil
		}
		bound, unbind := p.handle.boundCall(ctx)
		recordCtx, cancel := context.WithTimeout(bound, remaining)
		cancelReplay = func() { cancel(); unbind() }
		request = &workspaceActivityReplay{record: frontier, ctx: recordCtx, done: make(chan struct{})}
		s.live = request
		select {
		case s.cue <- struct{}{}:
		default:
		}
		return nil
	})
	return subscription, request, cancelReplay, err
}

func (p *leaseWorkspaceProvisioner) joinWorkspaceActivity(ctx context.Context, s *renewalSubscription, request *workspaceActivityReplay, owner bool) error {
	p.mu.Lock()
	p.observer.mu.Lock()
	err := request.err
	abandon := false
	if !request.finished {
		err = errors.Join(ctx.Err(), context.Cause(request.ctx))
		// An owner whose own wait ended because its caller context is done must
		// treat the request as cancelled even when cancellation has not yet
		// propagated to the derived request context. Otherwise the reader returns
		// with a working writer unjoined, and a physical write that completes
		// anyway can clear the stale marker without an observation hold.
		if owner && (request.ctx.Err() != nil || ctx.Err() != nil) {
			request.finish(err)
			if s.working {
				abandon = true
				s.closing = true
				s.pending = nil
				p.close = nil
				p.closeErr = errors.Join(p.closeErr, err)
			}
		}
	}
	if s.closing {
		err = errors.Join(err, errors.New("workspace activity recording is closed"))
	}
	p.observer.mu.Unlock()
	p.mu.Unlock()
	if abandon {
		p.holdObservation(s)
		s.cancel()
	}
	return errors.Join(err, ctx.Err(), p.handle.Check())
}

func (p *leaseWorkspaceProvisioner) joinResultReconciliation(r *workspaceResultReconciliation) error {
	<-r.decided
	if !r.repair {
		// Readiness never certifies physical drain. A later invalidation is recovery,
		// not permission to reopen this consumer or start a fresh repair budget.
		if err := errors.Join(r.err, r.caller.Err(), p.handle.Check()); err != nil {
			return p.failHealthyReadiness(r, err)
		}
		p.observer.mu.Lock()
		failed := r.subscription.err != nil
		p.observer.mu.Unlock()
		if failed || executor.WorktreeRecordActivityStale(r.workspace.RootDir) {
			return p.failHealthyReadiness(r, errors.New("workspace activity became stale after recording cutoff"))
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.closeErr
	}
	r.once.Do(func() {
		defer r.cancel()
		select {
		case <-r.subscription.done:
			p.observer.mu.Lock()
			r.err = r.subscription.err
			p.observer.mu.Unlock()
		case <-r.ctx.Done():
			r.err = context.Cause(r.ctx)
			r.subscription.cancel()
		}
		if r.err == nil && r.ctx.Err() != nil {
			r.err = context.Cause(r.ctx)
		}
		if err := p.handle.Check(); err != nil {
			r.err = errors.Join(r.err, err)
		}
		p.mu.Lock()
		p.close = nil
		p.closeErr = errors.Join(p.closeErr, r.err)
		p.mu.Unlock()
		if r.err != nil {
			p.holdObservation(r.subscription)
		}
	})
	return r.err
}

// A repeated healthy decision cannot hide late invalidation or reopen repair.
func (p *leaseWorkspaceProvisioner) failHealthyReadiness(r *workspaceResultReconciliation, err error) error {
	p.mu.Lock()
	if p.closeErr == nil {
		p.closeErr = err
	}
	result := p.closeErr
	p.mu.Unlock()
	p.holdObservation(r.subscription)
	return result
}

// A deadline bounds waiting, not physical I/O. Late join only releases the local
// observation hold; a failed closure remains cached and never permits cleanup.
func (p *leaseWorkspaceProvisioner) holdObservation(s *renewalSubscription) {
	p.mu.Lock()
	ws := p.workspace
	p.mu.Unlock()
	if ws == nil || s == nil {
		return
	}
	p.holdOnce.Do(func() {
		release := executor.HoldWorkspaceObservation(ws.RootDir)
		go func() { <-s.done; release() }()
	})
}
