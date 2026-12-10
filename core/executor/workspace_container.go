package executor

import (
	"context"
	"errors"
)

// --- container provisioner (interface defined, Docker integration stubbed) ---

type containerProvisioner struct{}

func (p *containerProvisioner) Provision(ctx context.Context, opts ProvisionOpts) (*Workspace, error) {
	// Container provisioning requires Docker integration.
	// This provisioner defines the interface; Docker calls will be added
	// when the container runtime is integrated.
	return nil, errors.New("container provisioner requires Docker integration (not yet available)")
}

func (p *containerProvisioner) Cleanup(ctx context.Context, ws *Workspace) error {
	if ws == nil {
		return nil
	}
	// Container cleanup will stop and remove the Docker container.
	return errors.New("container provisioner requires Docker integration (not yet available)")
}
