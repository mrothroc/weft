package worker

import (
	"context"
	"errors"
	"sync"

	"wefthq.dev/weft/core/executor"
)

// leaseWorkspaceProvisioner binds the admitted acquisition, not a worker-wide
// provider. Its observation is closed before cleanup and at every run exit.
type leaseWorkspaceProvisioner struct {
	provider  executor.LeaseWorkspaceProvisioner
	handle    *LeaseHandle
	observer  *leaseRenewalObserver
	setupErr  error
	mu        sync.Mutex
	close     func()
	closeErr  error
	closeOnce sync.Once
	holdOnce  sync.Once
	workspace *executor.Workspace
	readiness *workspaceResultReconciliation
}

func (p *leaseWorkspaceProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	if p.setupErr != nil {
		return nil, p.setupErr
	}
	if opts.Lease != p.handle.binding.Lease || opts.TaskID != p.handle.binding.TaskID {
		return nil, errors.New("managed workspace provisioning identity does not match acquisition")
	}
	ws, err := p.provider.Provision(ctx, opts)
	p.mu.Lock()
	p.workspace = ws
	p.mu.Unlock()
	if err != nil {
		return ws, err
	}
	if err := executor.ValidateManagedWorkspaceIdentity(ws, opts.Lease); err != nil {
		return ws, err
	}
	close, err := p.observer.subscribeContext(p.handle.Context(), activityWriteBudget(p.handle.renewal.cadence), opts.Lease, func(recordCtx context.Context, reply LeaseRenewal) error {
		return p.handle.ordinary(recordCtx, func(recordCtx context.Context) error {
			return p.provider.RecordWorkspaceRenewal(recordCtx, ws, opts.Lease, reply.ServerTime)
		})
	})
	if err != nil {
		return ws, err
	}
	p.mu.Lock()
	p.close = close
	p.mu.Unlock()
	return ws, nil
}
func (p *leaseWorkspaceProvisioner) closeObservation() error {
	p.mu.Lock()
	readiness, closeFn := p.readiness, p.close
	p.mu.Unlock()
	if readiness != nil {
		<-readiness.decided
		if readiness.repair {
			return p.joinResultReconciliation(readiness)
		}
	}
	if closeFn != nil {
		p.closeOnce.Do(func() {
			err := p.observer.closeSubscription(context.Background(), p.handle.binding.Lease)
			p.mu.Lock()
			p.close = nil
			p.closeErr = errors.Join(p.closeErr, err)
			p.mu.Unlock()
			if err != nil {
				p.observer.mu.Lock()
				subscription := p.observer.subscriptions[p.handle.binding.Lease]
				p.observer.mu.Unlock()
				p.holdObservation(subscription)
			}
		})
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closeErr
}

// supersededByTerminal drops an observation error that a confirmed terminal
// makes moot. A renewal record that ordinary admission refused only because the
// handle was settling or retired is delayed activity evidence; the confirmed
// terminal supersedes it (the ad hoc store rules the same way), so it must not
// fail the cleanup-ready disposition or the cleanup that follow. The refusal is
// reinterpreted after the fact rather than admitted at the sink: letting the
// record through would reopen an ordinary effect in the window settlement
// closes. Whether the terminal is confirmed is RunFinalizer's decision, so the
// caller passes what the finalizer's own call already states and this type
// never asks the handle. A physical write failure, an unconfirmed drain, a
// refusal joined with anything else, and any error without a confirmed
// terminal are returned unchanged; lease loss is checked separately.
func supersededByTerminal(err error, confirmed bool) error {
	if confirmed && onlySettlementRefusals(err) {
		return nil
	}
	return err
}

// onlySettlementRefusals reports whether err consists of nothing but the
// handle's own settling or retired refusals.
func onlySettlementRefusals(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		parts := joined.Unwrap()
		for _, part := range parts {
			if !onlySettlementRefusals(part) {
				return false
			}
		}
		return len(parts) > 0
	}
	return err == errLeaseSettling || err == errLeaseRetired
}

// Cleanup and disposition writes accept nil material as a no-op. A failed
// binding returns its setup error for non-nil material without using a provider.
func (p *leaseWorkspaceProvisioner) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	// Only RunFinalizer calls Cleanup, and only after its confirmed terminal.
	if err := supersededByTerminal(p.closeObservation(), true); err != nil {
		return err
	}
	if ws == nil {
		return nil
	}
	if p.setupErr != nil {
		return p.setupErr
	}
	if lost := p.handle.LossError(); lost != nil {
		return lost
	}
	if err := p.provider.Cleanup(ctx, ws); err != nil {
		return err
	}
	p.mu.Lock()
	if p.workspace == ws {
		p.workspace = nil
	}
	p.mu.Unlock()
	return nil
}
func (p *leaseWorkspaceProvisioner) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	if ws == nil {
		return nil
	}
	if p.setupErr != nil {
		return p.setupErr
	}
	// A failed physical join also forbids preservation writes: the raw
	// provisioner may still be held by that unjoined writer.
	// RunFinalizer writes cleanup readiness only after its confirmed terminal;
	// every other value can also follow an unconfirmed or refused report.
	confirmed := value == executor.WorktreeCleanupReady
	p.mu.Lock()
	closeErr := p.closeErr
	p.mu.Unlock()
	if closeErr = supersededByTerminal(closeErr, confirmed); closeErr != nil {
		return closeErr
	}
	if lost := p.handle.LossError(); lost != nil {
		return lost
	}
	// Preservation can follow a late validation or checkpoint-clearance refusal.
	// It must join before touching the same raw mutex as a physical recorder.
	if err := supersededByTerminal(p.closeObservation(), confirmed); err != nil {
		return err
	}
	if lost := p.handle.LossError(); lost != nil {
		return lost
	}
	return p.provider.RecordWorkspaceDisposition(ctx, ws, value)
}
func (p *leaseWorkspaceProvisioner) VerifiesTeardown() {}
