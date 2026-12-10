//go:build unix

package poolexecution_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"wefthq.dev/weft/core/executor"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	iexecutor "wefthq.dev/weft/internal/executor"
)

type poolOptionsExecutor struct {
	question string
	options  []string
	calls    int
}

func (e *poolOptionsExecutor) Execute(_ context.Context, _ string, quest *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	e.calls++
	events := make(chan iexecutor.Event, 1)
	events <- iexecutor.EscalateEvent{Action: iexecutor.ActionEscalate, TaskID: quest.Task.ID, Question: e.question, Options: slices.Clone(e.options)}
	close(events)
	return events, nil
}

func TestPoolEngineEscalationPreservesOptions(t *testing.T) {
	const question = "Choose the next step"
	options := []string{"Continue", "continue", "Continue", "Stop: preserve files"}
	engine := &poolOptionsExecutor{question: question, options: slices.Clone(options)}
	const workflow = `process: {name: pool-escalation-options, version: "1"}
initial: working
states:
 - {name: working, executor_action: compose, execution: {}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [done]}
`
	f := newPoolExecutionFixtureWith(t, &poolExecutionFixture{preEnqueue: func(f *poolExecutionFixture) {
		f.registry.RegisterAdapter("escalation-options", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return engine, nil })
		if err := f.registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "native", Adapter: "escalation-options", MaxConcurrent: 1}}); err != nil {
			t.Fatal(err)
		}
	}}, workflow, poolCodexEngines, executor.ExecutionSettingsSnapshot{"native": {Adapter: "escalation-options"}}, nil)
	reports := f.reportEscalationsOverProtocol()
	err := f.run(t)
	if len(*reports) != 1 {
		t.Fatalf("expected one protocol escalation, got %d (run error: %v)", len(*reports), err)
	}
	event := (*reports)[0].Event
	if event.Question != question {
		t.Fatalf("pool escalation question lost: got %q, want %q", event.Question, question)
	}
	if !slices.Equal(event.Options, options) {
		t.Fatalf("pool escalation options lost or changed: got %q, want %q", event.Options, options)
	}
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || f.observed.Terminal.Kind != executor.TerminalReportEscalate || !f.observed.Terminal.Confirmed || engine.calls != 1 || f.source.completes != 0 || len(f.source.failures) != 0 {
		t.Fatalf("expected one confirmed pool escalation: outcome=%+v calls=%d completes=%d failures=%v err=%v", f.observed.Terminal, engine.calls, f.source.completes, f.source.failures, err)
	}
	store, err := daemonesc.NewStore(filepath.Join(f.root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	rows, err := store.ListAllEscalations(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantProvider := append(slices.Clone(options), "investigate manually")
	matches := 0
	for _, row := range rows {
		if row.TaskID != f.taskID {
			continue
		}
		matches++
		if row.Question != question || !slices.Equal(row.Options, wantProvider) {
			t.Fatalf("provider escalation lost supplied choices: question=%q options=%q, want %q / %q", row.Question, row.Options, question, wantProvider)
		}
	}
	if matches != 1 {
		t.Fatalf("provider created %d escalations for the pool task, want 1", matches)
	}
}
