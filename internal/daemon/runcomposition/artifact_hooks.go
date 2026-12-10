package runcomposition

import (
	"context"
	"slices"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func artifactDeclaration(router DaemonRouter) func(context.Context) error {
	observer := &pluginPromptContextBackend{router: router}
	return func(ctx context.Context) error {
		declarations, validate, err := observer.ObservePromptCapabilities(ctx, []string{"daemon"})
		if err != nil {
			return err
		}
		if !slices.Contains(declarations["daemon"], daemonproto.ArtifactHookCapability) || validate == nil {
			return executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", nil)
		}
		return validate(ctx)
	}
}

func (c Capabilities) ArtifactDeclaration(ctx context.Context) error {
	if c.ArtifactContract == nil {
		return executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", nil)
	}
	return c.ArtifactContract(ctx)
}
