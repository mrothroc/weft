//go:build unix

package dispatch_test

import (
	"context"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestPoolExecutionQueuePreservesVersionedSettings(t *testing.T) {
	defaults := executor.ExecutionSettingsSnapshot{"author": {Adapter: "codex", Model: "frozen-author", Options: map[string]string{"effort": "high"}}, "reviewer": {Adapter: "pi", Model: "review:medium"}}
	request := dispatch.EnqueueRequest{TaskID: "task", RequiredEngine: "author", Contract: daemonproto.EnqueueContract{ExecutionTimeout: "1m", ExecutionSettingsVersion: 1, ExecutorOptions: map[string]string{"effort": "medium"}, ExecutorDefaults: defaults}}
	spec, err := dispatch.LocalQueueSpecFromRequest(request)
	if err != nil {
		t.Fatalf("supported pool execution contract refused: %v", err)
	}
	request.Contract.ExecutorOptions["effort"] = "low"
	defaults["author"].Options["effort"] = "low"
	if spec.Contract.ExecutionSettingsVersion != 1 || spec.Contract.ExecutorOptions["effort"] != "medium" || spec.Contract.ExecutorDefaults["author"].Options["effort"] != "high" || spec.Contract.ExecutorDefaults["reviewer"].Model != "review:medium" {
		t.Fatalf("pool contract lost or aliased frozen execution settings: %+v", spec.Contract)
	}
}

type capablePoolEnqueuer struct{ *collaborators }

func (c capablePoolEnqueuer) ValidateExecutionContract(_ context.Context, r dispatch.EnqueueRequest) error {
	return dispatch.ValidatePoolExecutionSupport(r, 1, 1, 1)
}

func TestPoolExecutionPreparationFreezesSettings(t *testing.T) {
	root := t.TempDir()
	c := &collaborators{}
	deps := dispatch.Deps{ProjectRoot: root, ProcessResolver: executionResolver(t, root, "{model: stage-model, options: {effort: high}}"), Enqueuer: capablePoolEnqueuer{c}, WorkSessionBeginner: c, TaskCreator: poolExecutionTaskCreator{c}}
	defaults := executor.ExecutionSettingsSnapshot{"engine": {Adapter: "codex", Model: "frozen-model", Options: map[string]string{"effort": "low"}}}
	cfg := dispatch.ConfigSnapshot{ExecutorDefaults: defaults}
	input := dispatch.EnqueueInput{AdmissionKey: "pool-settings", Prompt: "fixture", ProjectID: "project", Executor: "engine", Workflow: "simple-pipeline", ExecutorOptions: map[string]string{"effort": "medium"}}
	svc := dispatch.NewService(deps)
	p, err := svc.PrepareEnqueue(t.Context(), input, cfg)
	if err != nil {
		t.Fatalf("supported pool preparation lost execution contract: %v", err)
	}
	defer p.FinalizeSession(t.Context())
	defaults["engine"].Options["effort"] = "changed"
	if _, err = p.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(c.requests) != 1 {
		t.Fatalf("queue submissions=%d", len(c.requests))
	}
	contract := c.requests[0].Contract
	if contract.ExecutionSettingsVersion != 1 || contract.ExecutorOptions["effort"] != "medium" || contract.ExecutorDefaults["engine"].Options["effort"] != "low" {
		t.Fatalf("preparation dropped/refreshed snapshot: %+v", contract)
	}
	replay, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, cfg)
	if err != nil {
		t.Fatalf("frozen settings replay refused: %v", err)
	}
	defer replay.FinalizeSession(t.Context())
	if _, err = replay.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(c.requests) != 1 {
		t.Fatal("replay re-enqueued frozen run")
	}
}
