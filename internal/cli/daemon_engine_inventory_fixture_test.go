package cli

import (
	"context"

	"wefthq.dev/weft/core/executor"
)

type inventoryLeaseProvisioner struct{ root string }

func (p inventoryLeaseProvisioner) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{RootDir: p.root}, nil
}
func (inventoryLeaseProvisioner) Cleanup(context.Context, *executor.Workspace) error { return nil }
