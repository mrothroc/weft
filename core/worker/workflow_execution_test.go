package worker

import (
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func TestWorkflowExecutionSettingsTwoStates(t *testing.T) {
	base := &executor.TaskLease{RequiredEngine: "primary", Contract: executor.TaskContract{Model: "requested", ExecutorOptions: map[string]string{"effort": "low", "request": "value"}, ExecutorDefaults: executor.ExecutionSettingsSnapshot{
		"primary": {Adapter: "fixture", Model: "default", Options: map[string]string{"effort": "default", "default": "value"}},
		"other":   {Adapter: "other-fixture", Model: "other-model", Options: map[string]string{"own": "value"}},
	}}}
	for _, effort := range []string{"high", "medium"} {
		state := &process.ExecutionSettings{Options: map[string]string{"effort": effort}}
		stage, err := resolvedStageSettings(base, state)
		if err != nil {
			t.Fatal(err)
		}
		if stage.Model != "requested" || stage.Options["effort"] != effort || stage.Options["request"] != "value" || stage.Options["default"] != "value" {
			t.Fatal(stage)
		}
		stage.Options["default"] = "mutated"
		if base.Contract.ExecutorDefaults["primary"].Options["default"] != "value" {
			t.Fatal("stage mutated frozen defaults")
		}
	}
	other, err := resolvedStageSettings(base, &process.ExecutionSettings{Engine: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if other.Model != "other-model" || len(other.Options) != 1 || other.Options["own"] != "value" {
		t.Fatalf("baseline overrides leaked to selected engine: %+v", other)
	}
	empty, err := resolvedStageSettings(base, &process.ExecutionSettings{ModelSet: true})
	if err != nil || empty.Model != "" {
		t.Fatal("explicit empty model lost", empty, err)
	}
	if _, err = resolvedStageSettings(base, &process.ExecutionSettings{Engine: "missing"}); err == nil {
		t.Fatal("unknown engine accepted")
	}
}
