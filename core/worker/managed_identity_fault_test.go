//go:build unix

package worker

import (
	"context"
	"sync"
	"time"

	"wefthq.dev/weft/core/executor"
)

// managedIdentityFault injects a missing ManagedIdentity into a live workspace
// without racing the acquisition's renewal recorder. The recorder reads the same
// field from the subscription goroutine, so the fault and the restore take one
// shared lock, and the scoped provider the recorder runs through shares that
// lock. Each test keeps its meaning: the consumer under test still observes the
// workspace without its managed identity, while the recorder observes the
// faulted value (nil) after the fault and the restored value after cleanup,
// never a torn interleaving.
type managedIdentityFault struct {
	provider executor.LeaseWorkspaceProvisioner
	mu       *sync.Mutex
}

func newManagedIdentityFault(provider executor.LeaseWorkspaceProvisioner) *managedIdentityFault {
	return &managedIdentityFault{provider: provider, mu: &sync.Mutex{}}
}

func (f *managedIdentityFault) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	return f.provider.Provision(ctx, opts)
}

func (f *managedIdentityFault) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	return f.provider.Cleanup(ctx, ws)
}

func (f *managedIdentityFault) RecordWorkspaceRenewal(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef, anchor time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.provider.RecordWorkspaceRenewal(ctx, ws, ref, anchor)
}

func (f *managedIdentityFault) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	return f.provider.RecordWorkspaceDisposition(ctx, ws, value)
}

func (f *managedIdentityFault) VerifiesTeardown() {}

func (f *managedIdentityFault) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := f.provider.ScopeManagedLease(ref, cadence, anchor)
	if err != nil {
		return nil, err
	}
	return &managedIdentityFault{provider: scoped, mu: f.mu}, nil
}

// HideIdentity clears the managed identity under the recorder's lock.
func (f *managedIdentityFault) HideIdentity(ws *executor.Workspace) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ws.ManagedIdentity = nil
}

// RestoreIdentity restores the captured identity under the recorder's lock.
func (f *managedIdentityFault) RestoreIdentity(ws *executor.Workspace, identity *executor.ManagedWorkspaceIdentity) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ws.ManagedIdentity = identity
}
