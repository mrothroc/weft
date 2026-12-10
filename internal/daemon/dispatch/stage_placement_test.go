//go:build unix

package dispatch_test

import (
	"context"
	"errors"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/process"
)

func TestPoolPromptSettingsCorridorCapability(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := []byte(`process: {name: opaque}
initial: entry
states:
 - {name: entry, executor_action: compose}
 - {name: inspect, executor_action: inspect, execution: {}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: entry, to: [inspect]}
 - {from: inspect, to: [done]}
`)
	root := t.TempDir()
	resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"opaque": raw}))
	if err != nil {
		t.Fatal(err)
	}
	// A provider that does not attest pool execution refuses before effects.
	effects := &collaborators{}
	creator := &stagePlacementCreator{}
	service := dispatch.NewService(dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Enqueuer: effects, WorkSessionBeginner: effects, TaskCreator: creator})
	prepared, err := service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: "native", Workflow: "opaque"}, dispatch.ConfigSnapshot{})
	var refusal *executor.ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != executor.ExecutionContractUnsupported || refusal.State != "inspect" || prepared != nil || len(effects.effects) != 0 || creator.count != 0 {
		t.Fatalf("unsupported provider was not refused before effects: %v effects=%v created=%d", err, effects.effects, creator.count)
	}
	// A capable provider prepares exactly the prompt task, with the v1 contract.
	effects = &collaborators{}
	creator = &stagePlacementCreator{}
	service = dispatch.NewService(dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Enqueuer: capablePoolEnqueuer{effects}, WorkSessionBeginner: effects, TaskCreator: creator})
	prepared, err = service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: "native", Workflow: "opaque"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatalf("supported settings corridor refused: %v", err)
	}
	defer prepared.FinalizeSession(t.Context())
	if _, err = prepared.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if creator.count != 1 || len(effects.requests) != 1 || effects.requests[0].Contract.ExecutionSettingsVersion != executor.ExecutionSettingsVersion {
		t.Fatalf("supported corridor: created=%d requests=%+v", creator.count, effects.requests)
	}
}

type stagePlacementCreator struct{ count int }

func (c *stagePlacementCreator) CreateTask(context.Context, string, string, string, string) (string, error) {
	c.count++
	return "created", nil
}
