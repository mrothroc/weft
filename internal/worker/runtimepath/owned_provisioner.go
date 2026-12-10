//go:build darwin || linux

package runtimepath

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"time"

	"wefthq.dev/weft/core/executor"
)

// OwnManagedProvisioner observes an already managed provider. It does not grant
// teardown to arbitrary provisioners or change lease/effect authority.
func OwnManagedProvisioner(layout Layout, provider executor.LeaseWorkspaceProvisioner) executor.LeaseWorkspaceProvisioner {
	return ownScopedProvisioner(&ownedProvisioner{layout: layout, provider: provider, registry: &ownerRegistrations{entries: make(map[string]*OwnerRegistration)}})
}

type ownedProvisioner struct {
	layout   Layout
	provider executor.LeaseWorkspaceProvisioner
	registry *ownerRegistrations
}

type ownerRegistrations struct {
	mu      sync.Mutex
	entries map[string]*OwnerRegistration
}

func (p *ownedProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, provisionErr := p.provider.Provision(ctx, opts)
	if ws == nil {
		return nil, provisionErr
	}
	if filepath.Base(ws.RootDir) != "tree" {
		return ws, errors.Join(provisionErr, errors.New("managed workspace root must name its tree"))
	}
	layout, err := ownerWriterLayout(p.layout)
	if err != nil {
		return ws, errors.Join(provisionErr, err)
	}
	relative, err := filepath.Rel(layout.Root, filepath.Dir(ws.RootDir))
	if err != nil {
		return ws, errors.Join(provisionErr, err)
	}
	registration, err := RegisterOwner(ctx, layout, OwnerTarget{Kind: OwnerWorkspace, Path: filepath.ToSlash(relative)})
	if err != nil {
		return ws, errors.Join(provisionErr, err)
	}
	p.registry.mu.Lock()
	defer p.registry.mu.Unlock()
	if _, exists := p.registry.entries[ws.RootDir]; exists {
		return ws, errors.Join(provisionErr, errors.New("workspace already has an owner registration"), registration.Remove())
	}
	p.registry.entries[ws.RootDir] = registration
	return ws, provisionErr
}

func (p *ownedProvisioner) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	if err := p.provider.Cleanup(ctx, ws); err != nil {
		return err
	}
	if ws == nil {
		return nil
	}
	p.registry.mu.Lock()
	defer p.registry.mu.Unlock()
	registration := p.registry.entries[ws.RootDir]
	if registration == nil {
		return nil
	}
	if err := registration.Remove(); err != nil {
		return err
	}
	delete(p.registry.entries, ws.RootDir)
	return nil
}

func (*ownedProvisioner) VerifiesTeardown() {}
func (p *ownedProvisioner) RequiresFleetPublication() bool {
	return executor.RequiresFleetPublication(p.provider)
}
func (p *ownedProvisioner) ReconcileFleetCheckpoint(ctx context.Context, cp *executor.GateCheckpoint) (*executor.Workspace, executor.RunResult, error) {
	return executor.ReconcileFleetCheckpoint(ctx, p.provider, cp)
}
func (p *ownedProvisioner) ManagedWorktreeBase() string {
	if managed, ok := p.provider.(interface{ ManagedWorktreeBase() string }); ok {
		return managed.ManagedWorktreeBase()
	}
	return ""
}
func (p *ownedProvisioner) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.provider.ScopeManagedLease(ref, cadence, anchor)
	if err != nil {
		return nil, err
	}
	return ownScopedProvisioner(&ownedProvisioner{layout: p.layout, provider: scoped, registry: p.registry}), nil
}
func (p *ownedProvisioner) RecordWorkspaceRenewal(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef, now time.Time) error {
	return p.provider.RecordWorkspaceRenewal(ctx, ws, ref, now)
}
func (p *ownedProvisioner) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	return p.provider.RecordWorkspaceDisposition(ctx, ws, value)
}

func ownScopedProvisioner(p *ownedProvisioner) executor.LeaseWorkspaceProvisioner {
	if writer, ok := p.provider.(executor.WorkspaceSnapshotWriter); ok {
		return struct {
			*ownedProvisioner
			executor.WorkspaceSnapshotWriter
		}{p, writer}
	}
	return p
}
