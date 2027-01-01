package adhoclease

import (
	"context"
	"errors"
	"time"
	"wefthq.dev/weft/core/executor"
)

// GuardWorkspace keeps physical workspace writes under current core authority.
// Settling allows only finalizer cleanup after its exact report was confirmed;
// retirement, expiry and an uncertain terminal never authorize cleanup.
func (s *Store) GuardWorkspace(g Grant, p executor.LeaseWorkspaceProvisioner) executor.LeaseWorkspaceProvisioner {
	guard := &workspaceGuard{store: s, grant: g, provider: p}
	if writer, ok := p.(executor.WorkspaceSnapshotWriter); ok {
		return struct {
			*workspaceGuard
			executor.WorkspaceSnapshotWriter
		}{guard, workspaceSnapshotGuard{guard, writer}}
	}
	return guard
}

type workspaceGuard struct {
	store    *Store
	grant    Grant
	provider executor.LeaseWorkspaceProvisioner
}

func (p *workspaceGuard) effect(ctx context.Context, settling bool, fn func(settled bool) error) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || !binding.Equal(p.grant.Binding()) {
		return executor.ErrInvalidRunBinding
	}
	return p.store.withGate(ctx, p.grant.Run.RunID, false, func() error {
		settled := false
		if err := p.store.check(ctx, p.grant, Active); err != nil {
			var lost *executor.LeaseLostError
			if !settling || !errors.As(err, &lost) || lost.Loss.Reason != executor.LeaseLossRenewalRefused {
				return err
			}
			if err := p.store.check(ctx, p.grant, Settling); err != nil {
				return err
			}
			var count int
			if err := p.store.db.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_operations o JOIN adhoc_grants g ON g.terminal_operation_id=o.operation_id WHERE g.lease_token=? AND o.state='confirmed'`, p.grant.Run.Lease.Token).Scan(&count); err != nil {
				return err
			}
			if count != 1 {
				return ErrConflict
			}
			settled = true
		}
		return fn(settled)
	})
}
func (p *workspaceGuard) VerifiesTeardown() {}
func (p *workspaceGuard) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, now time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	if ref != p.grant.Run.Lease || cadence != p.grant.Cadence {
		return nil, ErrConflict
	}
	scoped, err := p.provider.ScopeManagedLease(ref, cadence, now)
	if err != nil {
		return nil, err
	}
	return p.store.GuardWorkspace(p.grant, scoped), nil
}
func (p *workspaceGuard) Provision(ctx context.Context, opts executor.ProvisionOpts) (ws *executor.Workspace, err error) {
	err = p.effect(ctx, false, func(_ bool) error { var e error; ws, e = p.provider.Provision(ctx, opts); return e })
	if err == nil {
		ws.BindPrivateDelivery(func(ctx context.Context, fn func(context.Context) error) error {
			return p.effect(ctx, false, func(bool) error {
				deadline, e := p.store.checkGrant(ctx, p.store.db, p.grant, Active)
				if e != nil {
					return e
				}
				bounded, cancel := context.WithDeadline(ctx, deadline)
				defer cancel()
				return fn(bounded)
			})
		})
	}
	return ws, err
}
func (p *workspaceGuard) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	return p.effect(ctx, true, func(_ bool) error { return p.provider.Cleanup(ctx, ws) })
}
func (p *workspaceGuard) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	return p.effect(ctx, true, func(_ bool) error { return p.provider.RecordWorkspaceDisposition(ctx, ws, value) })
}

// This observer is outside Renew: no work is added to the renewal ack path.
func (p *workspaceGuard) RecordWorkspaceRenewal(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef, now time.Time) error {
	if ref != p.grant.Run.Lease {
		return ErrConflict
	}
	// The core workspace observer deliberately owns a detached context, not the
	// engine's context. This private, already captured adapter restores identity;
	// the authority is still rechecked under the native gate.
	ctx = executor.WithLeaseBinding(ctx, p.grant.Binding())
	return p.effect(ctx, true, func(settled bool) error {
		if settled {
			// The exact confirmed terminal supersedes delayed activity evidence.
			// Drain this observation without another physical write or renewal;
			// ordinary effects remain closed. Fence and expiry checks still apply.
			return nil
		}
		return p.provider.RecordWorkspaceRenewal(ctx, ws, ref, now)
	})
}
