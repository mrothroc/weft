package daemonqueue_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/queuecontract"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/fixture"
	"wefthq.dev/weft/internal/testutil/fixture/daemonqueue"
	fixturertexecutor "wefthq.dev/weft/internal/testutil/fixture/runtimeexecutor"
)

// This independent neutral queue/hydration fixture feeds the existing worker
// runner. Service admission and public WorkItem transport have their separate
// TestSchedulerProducer_WorkflowOnWorker/widget proof; no daemon executor remains.
func runWidgetThroughFixtureDaemon(t *testing.T, widget fixture.Widget) (*iexecutor.Quest, *fixture.QueueProvider) {
	t.Helper()
	home := t.TempDir()
	for k, v := range map[string]string{"HOME": home, "USERPROFILE": home, "WEFT_HOME": filepath.Join(home, ".weft"), "WEFT_RUNTIME_DIR": filepath.Join(home, "runtime"), "WEFT_BUNDLED_PLUGIN_CACHE": filepath.Join(home, "cache")} {
		t.Setenv(k, v)
	}
	provider := fixture.NewQueueProvider(widget)
	queue := daemonqueue.New(provider)
	selected, err := queue.Lease(t.Context(), queuecontract.FrontierWindow{})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := fixturertexecutor.NewHydrator().Hydrate(t.Context(), map[string]any{"work_item_kind": selected.Item.Kind, "work_item_payload": selected.Item.Payload})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	engine := &widgetWorkerEngine{}
	backend := &widgetWorkerReporter{queue: queue, token: selected.LeaseToken}
	runner := worker.NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, widgetWorkspace{t.TempDir()}, nil)
	lease := executor.TaskLease{TaskID: widget.ID, LeaseToken: selected.LeaseToken, LeaseGeneration: "1", TaskSpec: spec, RequiredEngine: "fixture", Workflow: &executor.WorkflowSpec{ProcessYAML: "process: {name: widget}\ninitial: pending\nstates:\n - {name: pending, executor_action: execute}\n - {name: archived, terminal: true, terminal_kind: success}\ntransitions:\n - {from: pending, to: [archived]}\n", StartState: "pending", TargetState: "archived"}}
	if err = runner.RunWorkflow(t.Context(), &lease); err != nil {
		t.Fatal(err)
	}
	if engine.quest == nil {
		t.Fatal("worker did not execute hydrated widget")
	}
	if backend.terminals != 1 || len(backend.states) != 2 || backend.states[0] != "pending" || backend.states[1] != "archived" {
		t.Fatalf("worker state/settlement trace=%v terminals=%d", backend.states, backend.terminals)
	}
	return engine.quest, provider
}

type widgetWorkerEngine struct{ quest *iexecutor.Quest }

func (e *widgetWorkerEngine) Execute(_ context.Context, l executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	var q iexecutor.Quest
	if err := json.Unmarshal(l.TaskSpec, &q); err != nil {
		return gate.StageOutput{}, err
	}
	e.quest = &q
	return gate.StageOutput{Data: "widget processed"}, nil
}

type widgetWorkspace struct{ root string }

func (w widgetWorkspace) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{RootDir: w.root}, nil
}
func (w widgetWorkspace) Cleanup(context.Context, *executor.Workspace) error { return nil }

type widgetWorkerReporter struct {
	token     string
	states    []string
	terminals int
	queue     interface {
		Ack(context.Context, string) error
		Fail(context.Context, string, string) error
	}
}

func (b *widgetWorkerReporter) AckTask(context.Context, string) error               { return nil }
func (b *widgetWorkerReporter) Progress(context.Context, string, int, string) error { return nil }
func (b *widgetWorkerReporter) Complete(ctx context.Context, token string, _ executor.RunResult) error {
	if token != b.token || len(b.states) != 2 || b.states[1] != "archived" {
		return fmt.Errorf("widget completion before terminal entry: %v", b.states)
	}
	if err := b.queue.Ack(ctx, token); err != nil {
		return err
	}
	b.terminals++
	return nil
}
func (b *widgetWorkerReporter) Fail(ctx context.Context, token, reason string) error {
	return b.queue.Fail(ctx, token, reason)
}
func (b *widgetWorkerReporter) Escalate(_ context.Context, _ string, e executor.EscalationEvent) error {
	return fmt.Errorf("unexpected widget escalation: %+v", e)
}

func (b *widgetWorkerReporter) EnterWorkflowState(ctx context.Context, token, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if token != b.token {
		return fmt.Errorf("foreign widget token")
	}
	switch len(b.states) {
	case 0:
		if from != "" || to != "pending" {
			return fmt.Errorf("invalid initial widget state: %s -> %s", from, to)
		}
	case 1:
		if from != "pending" || to != "archived" {
			return fmt.Errorf("invalid widget edge: %s -> %s", from, to)
		}
	default:
		return fmt.Errorf("duplicate widget entry")
	}
	b.states = append(b.states, to)
	return nil
}
