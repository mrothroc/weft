package pluginserver

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// These tests pin the frozen daemon.prompt_* wire shapes (contract) and assert
// the handlers reproduce the in-process workflow.PromptContextExtractor
// (handler-level parity). The cross-process parity test that proves the HOST
// backend reproduces the in-process extractor lives in internal/cli.

func TestPromptContract_ExtractParamsShape(t *testing.T) {
	t.Parallel()
	p := daemonproto.PromptExtractParams{TaskSpec: json.RawMessage(`{"task":{}}`)}
	assertKeySet(t, jsonKeySet(t, p), []string{"task_spec"})
}

func TestPromptContract_ExtractResultShape(t *testing.T) {
	t.Parallel()
	r := daemonproto.PromptExtractResult{Title: "t", Description: "d", Acceptance: "a", AcceptanceBlock: "b"}
	assertKeySet(t, jsonKeySet(t, r), []string{"title", "description", "acceptance", "acceptance_block"})
}

func TestPromptContract_AugmentParamsShape(t *testing.T) {
	t.Parallel()
	p := daemonproto.PromptAugmentParams{TaskSpec: json.RawMessage(`{"task":{}}`), TaskID: "T1", Title: "t", AugmentedDescription: "d"}
	assertKeySet(t, jsonKeySet(t, p), []string{"task_spec", "task_id", "title", "augmented_description"})
}

func TestPromptContract_AugmentResultShape(t *testing.T) {
	t.Parallel()
	r := daemonproto.PromptAugmentResult{TaskSpec: json.RawMessage(`{"task":{}}`)}
	assertKeySet(t, jsonKeySet(t, r), []string{"task_spec"})
}

func TestHandlePromptExtract_ReproducesInProcess(t *testing.T) {
	t.Parallel()
	b := &daemonPromptBackend{extractor: workflow.NewPromptContextExtractor()}
	spec := json.RawMessage(`{"task":{"title":"QT","description":"QB","acceptance_criteria":"  AC  "}}`)

	params, _ := json.Marshal(daemonproto.PromptExtractParams{TaskSpec: spec})
	raw, err := b.handlePromptExtract(context.Background(), params)
	if err != nil {
		t.Fatalf("handlePromptExtract: %v", err)
	}
	var got daemonproto.PromptExtractResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	want := workflow.NewPromptContextExtractor().Extract([]byte(spec))
	if got.Title != want.Title || got.Description != want.Description || got.Acceptance != want.Acceptance || got.AcceptanceBlock != want.AcceptanceBlock {
		t.Errorf("handler = %+v, in-process = %+v", got, want)
	}
	if got.Acceptance != "  AC  " {
		t.Errorf("raw acceptance = %q, want %q", got.Acceptance, "  AC  ")
	}
	if got.AcceptanceBlock != "## Acceptance Criteria\nAC" {
		t.Errorf("acceptance block = %q", got.AcceptanceBlock)
	}
}

func TestHandlePromptAugment_ReproducesInProcess(t *testing.T) {
	t.Parallel()
	b := &daemonPromptBackend{extractor: workflow.NewPromptContextExtractor()}
	spec := json.RawMessage(`{"task_description":"old"}`)

	params, _ := json.Marshal(daemonproto.PromptAugmentParams{TaskSpec: spec, TaskID: "T1", Title: "Ti", AugmentedDescription: "NEW"})
	raw, err := b.handlePromptAugment(context.Background(), params)
	if err != nil {
		t.Fatalf("handlePromptAugment: %v", err)
	}
	var got daemonproto.PromptAugmentResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	want := workflow.NewPromptContextExtractor().Augment([]byte(spec), "T1", "Ti", "NEW")
	if string(got.TaskSpec) != string(want) {
		t.Errorf("handler spec = %s, in-process = %s", got.TaskSpec, want)
	}
}

func TestRegisterDaemonPromptHandlers_RegistersBothMethods(t *testing.T) {
	t.Parallel()
	r := NewRegistry()
	components := RegisterDaemonPromptHandlers(r, nil)
	if !reflect.DeepEqual(components, []string{daemonproto.ComponentDaemon}) {
		t.Fatalf("components = %v, want [%q]", components, daemonproto.ComponentDaemon)
	}
	eparams, _ := json.Marshal(daemonproto.PromptExtractParams{TaskSpec: json.RawMessage(`{"task":{}}`)})
	if _, err := r.HandleRequest(context.Background(), "req-1", daemonproto.ComponentDaemon, daemonproto.MethodPromptExtract, eparams); err != nil {
		t.Errorf("prompt_extract not registered: %v", err)
	}
	aparams, _ := json.Marshal(daemonproto.PromptAugmentParams{TaskSpec: json.RawMessage(`{"task":{}}`), TaskID: "T1"})
	if _, err := r.HandleRequest(context.Background(), "req-2", daemonproto.ComponentDaemon, daemonproto.MethodPromptAugment, aparams); err != nil {
		t.Errorf("prompt_augment not registered: %v", err)
	}
}
