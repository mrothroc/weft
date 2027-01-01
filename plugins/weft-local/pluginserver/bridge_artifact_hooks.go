package pluginserver

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func artifactHookContract(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
	return hostproto.MarshalResult(daemonproto.ArtifactHookContract{Version: 1, Supported: true, Handlers: []string{"design.store_review", "design.attest", executor.StageInputHandler}, Extensions: append([]string{daemonproto.ArtifactFindingsExtension, daemonproto.ArtifactFindingIdentityExtension}, daemonproto.ArtifactDistinctActorExtensions()...)}, "artifact hook contract")
}

func newArtifactTaskService(store storage.Store, root string, opts ...service.TaskServiceOption) *service.TaskService {
	opts = append(opts, service.WithUpdateAndTransitionPolicyFactory(func(tx storage.Store) service.PreconditionEvaluator {
		definitions := service.NewWorkflowProcessDefinitionLookup(tx, root)
		return runtimeinit.NewTaskPreconditionEvaluator(tx, definitions)
	}))
	return newRootTaskService(store, root, opts...)
}
