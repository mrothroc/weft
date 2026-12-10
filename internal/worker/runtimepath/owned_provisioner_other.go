//go:build !darwin && !linux

package runtimepath

import (
	"context"
	"os"

	"wefthq.dev/weft/core/executor"
)

// OwnManagedProvisioner preserves execution where process attribution is not
// supported. No owner metadata is published, so no exclusion can be granted.
func OwnManagedProvisioner(_ Layout, provider executor.LeaseWorkspaceProvisioner) executor.LeaseWorkspaceProvisioner {
	return provider
}

// RegisterEffectLockOwner leaves native fencing unchanged on platforms without
// process identity support. The unregistered lock remains checked by the guard.
func RegisterEffectLockOwner(context.Context, Layout, string, *os.File) error {
	return nil
}
