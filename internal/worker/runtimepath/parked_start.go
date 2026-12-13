//go:build darwin || linux

package runtimepath

import "wefthq.dev/weft/core/executor"

// WithManagedStart preserves owner registration and snapshot capabilities
// while deriving a private start for a single acquisition.
func (p *ownedProvisioner) WithManagedStart(ref executor.WorkspaceResultRef) (executor.LeaseWorkspaceProvisioner, error) {
	factory, ok := p.provider.(executor.ManagedStartProvisioner)
	if !ok {
		return nil, executor.ErrContinuityHandoffUnavailable
	}
	next, err := factory.WithManagedStart(ref)
	if err != nil {
		return nil, err
	}
	return ownScopedProvisioner(&ownedProvisioner{layout: p.layout, provider: next, registry: p.registry}), nil
}
