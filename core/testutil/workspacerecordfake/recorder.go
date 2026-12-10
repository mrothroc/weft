// Package workspacerecordfake decorates real managed recorders with per-acquisition
// barriers. Hooks run outside metadata locks and can model already-admitted I/O.
package workspacerecordfake

import (
	"context"
	"sync/atomic"
	"time"

	"wefthq.dev/weft/core/executor"
)

// Call describes a single physical recording attempt, not a renewal RPC.
type Call struct {
	Context   context.Context
	Workspace *executor.Workspace
	Lease     executor.LeaseRef
	Anchor    time.Time
	Ordinal   uint64
}

// Hooks can substitute an expired context or park a callback. After runs after
// the real recorder has returned, including publication of its stale marker.
type Hooks struct {
	Before func(Call) context.Context
	After  func(Call, error)
}

// Provider preserves the managed contract. Every ScopeManagedLease creates a new
// decorator, counters and hooks; concurrent acquisitions never share mutable state.
type Provider struct {
	executor.LeaseWorkspaceProvisioner
	factory func(executor.LeaseRef) Hooks
	hooks   Hooks
	calls   atomic.Uint64
	active  atomic.Int32
	maximum atomic.Int32
}

func New(provider executor.LeaseWorkspaceProvisioner, factory func(executor.LeaseRef) Hooks) *Provider {
	return &Provider{LeaseWorkspaceProvisioner: provider, factory: factory}
}
func (p *Provider) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, cadence, anchor)
	if err != nil {
		return nil, err
	}
	result := New(scoped, p.factory)
	if p.factory != nil {
		result.hooks = p.factory(ref)
	}
	return result, nil
}
func (p *Provider) RecordWorkspaceRenewal(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef, anchor time.Time) error {
	active := p.active.Add(1)
	defer p.active.Add(-1)
	for previous := p.maximum.Load(); active > previous; previous = p.maximum.Load() {
		if p.maximum.CompareAndSwap(previous, active) {
			break
		}
	}
	call := Call{ctx, ws, ref, anchor, p.calls.Add(1)}
	recordCtx := ctx
	if p.hooks.Before != nil {
		if replacement := p.hooks.Before(call); replacement != nil {
			recordCtx = replacement
		}
	}
	err := p.LeaseWorkspaceProvisioner.RecordWorkspaceRenewal(recordCtx, ws, ref, anchor)
	if p.hooks.After != nil {
		p.hooks.After(call, err)
	}
	return err
}
func (p *Provider) Calls() uint64            { return p.calls.Load() }
func (p *Provider) MaximumConcurrent() int32 { return p.maximum.Load() }
