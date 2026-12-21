package dispatch

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

const adviceWorkflow = `process: {name: different}
initial: entry
states:
 - {name: entry, executor_action: work, execution: {session_affinity: entry}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: entry, to: [done]}
`

func TestMissingInputsPreservePrimary(t *testing.T) {
	missing := &executor.ExecutorRequiredError{Available: []string{"alpha", "beta"}}
	absent := &WorkflowRequiredError{}
	p := PreparedDispatch{config: ConfigSnapshot{ExecutorDefaults: executor.ExecutionSettingsSnapshot{"alpha": {Adapter: "codex"}, "beta": {Adapter: "pi", Model: "default"}}}}
	failed := &WorkflowRequiredError{cause: errors.New("lookup failed")}
	if got := p.missingInputs(missing, nil, failed); got != failed {
		t.Fatalf("masked lookup failure: %v", got)
	}
	p.input.Executor = "beta"
	if got := p.missingInputs(nil, nil, absent); got != absent {
		t.Fatalf("configured model: %v", got)
	}
	p.input.Executor = "alpha"
	err := p.missingInputs(nil, nil, absent)
	if !errors.Is(err, absent) || !strings.Contains(err.Error(), "--model") || strings.Contains(err.Error(), "--executor") {
		t.Fatal(err)
	}
	p.input.Executor = ""
	for _, model := range []string{"", ", model: stage-default"} {
		wf := &executor.WorkflowSpec{ProcessYAML: strings.Replace(adviceWorkflow, "session_affinity: entry", "session_affinity: entry"+model, 1)}
		err = p.missingInputs(missing, wf, nil)
		if !errors.Is(err, missing) || strings.Contains(err.Error(), "--model") != (model == "") || strings.Contains(err.Error(), "--workflow") {
			t.Fatal(err)
		}
	}
}

func TestRecoveredDispatchAdviceUsesSubmittedRun(t *testing.T) {
	root := t.TempDir()
	ctx := t.Context()
	journal := NewService(Deps{ProjectRoot: root}).journal()
	result := adhoclease.BindingRecoveryResult{State: "confirmed", GuardAbsent: true, RunID: "run", TaskRef: "task", Receipt: adhoclease.Receipt{RunID: "run"}}
	advice := func() string { return RecoveredDispatchAdvice(ctx, root, root, result) }
	input := DispatchInput{Placement: "adhoc", EnqueueInput: EnqueueInput{TaskID: "task", Root: root, Executor: "named", Workflow: "alias", Force: true, AdmissionKey: "old-key"}}
	raw, err := json.Marshal(map[string]any{
		"Input":    input,
		"Workflow": executor.WorkflowSpec{ProcessName: "different", ProcessYAML: adviceWorkflow},
		"Execution": executor.TaskContract{
			ExecutionSettingsVersion: executor.ExecutionSettingsVersion,
			ExecutorDefaults:         executor.ExecutionSettingsSnapshot{"named": {Adapter: "codex", Model: "model's name"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := journal.Resolve(ctx, admissionstore.Candidate{Scope: "fixture", Kind: "enqueue", Key: "old-key", Digest: "test", Placement: "adhoc", FrozenRequest: raw}, func() string { return result.RunID })
	if err != nil {
		t.Fatal(err)
	}
	if got := advice(); strings.Contains(got, "weft tasks dispatch") {
		t.Fatal(got)
	}
	if _, err = journal.Stamp(ctx, record, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := advice(); !strings.Contains(got, `--executor named --workflow alias --model 'model'"'"'s name'`) || strings.Contains(got, "--force") || strings.Contains(got, "old-key") {
		t.Fatal(got)
	}
	result.TaskRef = "different"
	if got := advice(); strings.Contains(got, "weft tasks dispatch") {
		t.Fatal(got)
	}
}
