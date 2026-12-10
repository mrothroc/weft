package executor

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"wefthq.dev/weft/core/process"
)

func TestResolveExecutionPrecedence(t *testing.T) {
	base := TaskLease{RequiredEngine: "author", Contract: TaskContract{Model: "requested", ExecutorOptions: map[string]string{"effort": "low"}, ExecutorDefaults: ExecutionSettingsSnapshot{
		"author": {Adapter: "fixture", Model: "configured", Options: map[string]string{"effort": "medium", "inherited": "yes"}},
		"other":  {Adapter: "other-adapter", Model: "other-model", Options: map[string]string{"own": "yes"}},
	}}}
	stage, err := ResolveExecution(base, &process.ExecutionSettings{Options: map[string]string{"effort": "high"}})
	if err != nil || stage.Model != "requested" || stage.Options["effort"] != "high" || stage.Options["inherited"] != "yes" {
		t.Fatalf("layering: %+v %v", stage, err)
	}
	stage.Options["inherited"] = "changed"
	if base.Contract.ExecutorDefaults["author"].Options["inherited"] != "yes" {
		t.Fatal("resolver mutated admission snapshot")
	}
	other, err := ResolveExecution(base, &process.ExecutionSettings{Engine: "other"})
	if err != nil || other.Model != "other-model" || !reflect.DeepEqual(other.Options, map[string]string{"own": "yes"}) {
		t.Fatalf("baseline leaked to another engine: %+v %v", other, err)
	}
	empty, err := ResolveExecution(base, &process.ExecutionSettings{ModelSet: true, Options: map[string]string{"effort": ""}})
	if err != nil || empty.Model != "" || empty.Options["effort"] != "" {
		t.Fatalf("explicit empties lost: %+v %v", empty, err)
	}
	_, err = ResolveExecution(base, &process.ExecutionSettings{Engine: "missing"})
	var unavailable *EngineUnavailableError
	if !errors.As(err, &unavailable) || unavailable.ReasonCode() != StageEngineUnavailable {
		t.Fatalf("unknown selected engine: %v", err)
	}
	base.RequiredEngine = ""
	_, err = ResolveExecution(base, nil)
	var required *ExecutorRequiredError
	if !errors.As(err, &required) || required.ReasonCode() != ExecutorRequired || !reflect.DeepEqual(required.Available, []string{"author", "other"}) {
		t.Fatalf("empty selection: %v", err)
	}
}

func TestCheckStageModelsRefusesModelLessNativeSessions(t *testing.T) {
	def, err := process.ParseProcessYAML([]byte(`process: {name: stage-models}
initial: queued
states:
 - {name: queued}
 - {name: design, executor_action: design, execution: {session_affinity: design}}
 - {name: review, executor_action: review, execution: {engine: reviewer, independent_of: design}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: queued, to: [design]}
 - {from: design, to: [review]}
 - {from: review, to: [done]}
`))
	if err != nil {
		t.Fatal(err)
	}
	base := func(model, configured, reviewer string) TaskLease {
		return TaskLease{RequiredEngine: "codex", Contract: TaskContract{Model: model, ExecutorDefaults: ExecutionSettingsSnapshot{
			"codex":    {Adapter: "codex", Model: configured},
			"reviewer": {Adapter: "pi", Model: reviewer},
		}}}
	}
	err = CheckStageModels(def, "", "", base("", "", "reviewer-model"))
	var required *StageModelRequiredError
	if !errors.As(err, &required) || required.ReasonCode() != StageModelRequired || required.State != "design" || required.Engine != "codex" || required.Adapter != "codex" {
		t.Fatalf("model-less author session: %v", err)
	}
	for _, want := range []string{`stage "design"`, "requires a resolved model", "--model", "daemon.yaml", "execution.model"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q lacks %q", err, want)
		}
	}
	if err := CheckStageModels(def, "", "", base("requested", "", "reviewer-model")); err != nil {
		t.Fatalf("--model resolves the author stages: %v", err)
	}
	if err := CheckStageModels(def, "", "", base("", "configured", "reviewer-model")); err != nil {
		t.Fatalf("an executor default resolves the author stages: %v", err)
	}
	err = CheckStageModels(def, "", "", base("requested", "", ""))
	if !errors.As(err, &required) || required.State != "review" || required.Engine != "reviewer" || required.Adapter != "pi" {
		t.Fatalf("a stage engine resolves its own default, not the request model: %v", err)
	}
	if err := CheckStageModels(def, "design", "design", base("requested", "", "")); err != nil {
		t.Fatalf("a single-stage run checked stages past its end: %v", err)
	}
	if err := CheckStageModels(def, "", "review", base("requested", "", "")); err != nil {
		t.Fatalf("the arrival boundary was checked as an executed stage: %v", err)
	}
	if err := CheckStageModels(def, "review", "", base("", "", "reviewer-model")); err != nil {
		t.Fatalf("a run starting past the model-less stage is not refused: %v", err)
	}
	legacy := base("", "", "")
	legacy.Contract.ExecutorDefaults = ExecutionSettingsSnapshot{"codex": {Adapter: "fixture"}, "reviewer": {Adapter: "fixture"}}
	if err := CheckStageModels(def, "", "", legacy); err != nil {
		t.Fatalf("an adapter without native sessions needs no model: %v", err)
	}
}
