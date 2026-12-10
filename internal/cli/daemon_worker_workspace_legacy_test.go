package cli

import (
	"context"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/workerlabels"
)

// Preserve the existing shared-mode tests through the production matrix. No
// shape-only selection remains in production.
func provisionerForShape(shape, root string, supplied ...runtimepath.ProcessInputs) (executor.Provisioner, error) {
	kind, err := resolveWorkerWorkspacePolicy(daemon.WorkspacePolicyShared, shape, 3)
	if err != nil {
		return nil, err
	}
	return buildWorkerProvisioner(context.Background(), workerWorkspacePlan{kind: kind, policy: daemon.WorkspacePolicyShared, labels: map[string]string{workerlabels.LabelShape: shape, worker.ProjectRootLabel: root}}, supplied...)
}

func validateWorkerProvisioner(ctx context.Context, shape, source string, provider executor.Provisioner) error {
	kind, err := resolveWorkerWorkspacePolicy(daemon.WorkspacePolicyShared, shape, 3)
	if err != nil || kind != workspaceManaged {
		return err
	}
	_, err = validateManagedWorkerProvisioner(ctx, source, provider)
	return err
}
