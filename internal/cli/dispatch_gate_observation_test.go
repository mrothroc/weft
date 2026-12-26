package cli

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

func TestDispatchConfirmedCompletionEvidenceQuestion(t *testing.T) {
	const topic = "first-use-recipes"
	const heading = "Declare a repository verification command"
	const question = `Declare verification.commands as shown under "` + heading + `" (weft docs get --topic ` + topic + ").\noutcome=completed"
	result := dispatchCompletedFixture()
	result.Result = nil
	result.Observation.Terminal.Kind = executor.TerminalReportEscalate
	payload, err := json.Marshal(executor.TerminalPayload{
		Kind: executor.TerminalReportEscalate,
		Event: executor.EscalationEvent{
			Reason: "NO_EVALUATED_GATE_PASS", Question: question,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	result.Observation.Events = []executor.EventReceipt{
		{Accepted: true, Event: &executor.RunEvent{Kind: "terminal_outcome", Payload: payload}},
	}
	var output bytes.Buffer
	err = renderDispatchOutcome(&output, result, &executor.HandledRunError{Reason: "NO_EVALUATED_GATE_PASS"})
	if !strings.Contains(output.String(), "question="+strconv.Quote(question)) || !strings.Contains(output.String(), "outcome=escalated exit_code=3") || cliTerminalCount(output.String()) != 1 {
		t.Fatalf("confirmed question or terminal outcome missing: %s (%v)", output.String(), err)
	}

	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Chdir(t.TempDir())
	served := captureStdout(t, func() {
		err = docsGetCmd.RunE(docsGetCmd, []string{topic})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains("\n"+served+"\n", "\n### "+heading+"\n") {
		t.Fatalf("served topic %q is missing heading %q", topic, heading)
	}
}

func TestDispatchGateRosterProvenance(t *testing.T) {
	for _, tc := range []struct {
		name, mode, want string
		names            []string
	}{
		{"unobserved workflow", "workflow", "gates=unresolved", nil},
		{"observed workflow", "workflow", `gates=["lint"]`, []string{"lint"}},
		{"configured empty", "no-workflow", "gates=[]", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			result := dispatchCompletedFixture()
			result.Observation.Mode, result.Observation.GateNames = tc.mode, tc.names
			var output bytes.Buffer
			if err := renderDispatchOutcome(&output, result, nil); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), tc.want) {
				t.Fatalf("wrong roster disclosure: %s", output.String())
			}
			if tc.mode == "workflow" && len(tc.names) == 0 && strings.Contains(output.String(), "gates=[]") {
				t.Fatal("unobserved workflow advertised empty roster")
			}
		})
	}
}

func TestDispatchArtifactNilCauseEscalationText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	result := dispatchCompletedFixture()
	result.Result = nil
	result.Observation.Terminal.Kind = executor.TerminalReportEscalate
	var output bytes.Buffer
	err := renderDispatchOutcome(&output, result, executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", nil))
	if err == nil || strings.Contains(err.Error(), "<nil>") {
		t.Fatalf("nil cause leaked: %v", err)
	}
	if !strings.Contains(output.String(), "outcome=escalated exit_code=3") {
		t.Fatal(output.String())
	}
}

// TestDispatchOutcomeNamesGateEvaluationsCommand pins that a stored task run
// (TaskID set) points at the run's gate evaluations in both the text and JSON
// outcomes, and that a taskless prompt run adds neither.
func TestDispatchOutcomeNamesGateEvaluationsCommand(t *testing.T) {
	const taskID = "task-123"
	want := "weft tasks list_gate_evaluations --task-id " + taskID

	result := dispatchCompletedFixture()
	result.TaskID = taskID
	options := dispatchRenderOptions{gateEvaluationsActionDeclared: true}

	var text bytes.Buffer
	if err := renderDispatchOutcome(&text, result, nil, options); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), `gate_evaluations_command="`+want+`"`) {
		t.Fatalf("text outcome missing gate evaluations command:\n%s", text.String())
	}

	var jsonOut bytes.Buffer
	if err := renderDispatchJSON(&jsonOut, result, nil, options); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if got := payload["gate_evaluations_command"]; got != want {
		t.Fatalf("json gate_evaluations_command = %v, want %q", got, want)
	}

	taskless := dispatchCompletedFixture()
	text.Reset()
	if err := renderDispatchOutcome(&text, taskless, nil, options); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text.String(), "list_gate_evaluations") {
		t.Fatalf("taskless text advertised a gate evaluations command:\n%s", text.String())
	}
	jsonOut.Reset()
	if err := renderDispatchJSON(&jsonOut, taskless, nil, options); err != nil {
		t.Fatal(err)
	}
	payload = nil
	if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload["gate_evaluations_command"]; ok {
		t.Fatalf("taskless json advertised gate_evaluations_command: %s", jsonOut.String())
	}
}

// fixtureTaskTool projects a synthetic serving plugin's tasks tool schema into
// the same ActiveBundleTool shape the CLI command surface is generated from.
func fixtureTaskTool(t *testing.T, actions ...string) app.ActiveBundleTool {
	t.Helper()
	enum := make([]any, len(actions))
	for i, action := range actions {
		enum[i] = action
	}
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": enum},
		},
	}
	dp := plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{Name: "fixture-plugin", Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{Name: "tasks", Schema: schema}}}},
		Source:   plugin.SourceBundled,
	}
	tool, ok := app.ProjectBundleToolForHelp(dp, dp.Manifest.Bundle.Tools[0], nil)
	if !ok {
		t.Fatal("failed to project fixture tasks tool")
	}
	return tool
}

// TestGateEvaluationsCommandFollowsServingPlugin pins that the outcome names
// list_gate_evaluations only when the plugin serving tasks declares it. A
// non-declaring plugin gets no command: text points at run inspect for the
// actual run id and JSON omits gate_evaluations_command.
func TestGateEvaluationsCommandFollowsServingPlugin(t *testing.T) {
	const taskID = "task-123"
	const runID = "run-456"
	for _, tc := range []struct {
		name        string
		actions     []string
		declared    bool
		wantCommand string
	}{
		{"declaring plugin", []string{"get", "list_gate_evaluations"}, true, "weft tasks list_gate_evaluations --task-id " + taskID},
		{"non-declaring plugin", []string{"get", "list"}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := fixtureTaskTool(t, tc.actions...)
			declared := taskToolDeclaresAction([]app.ActiveBundleTool{tool}, gateEvaluationsAction)
			if declared != tc.declared {
				t.Fatalf("taskToolDeclaresAction = %t, want %t", declared, tc.declared)
			}
			result := dispatchCompletedFixture()
			result.TaskID, result.RunID = taskID, runID
			options := dispatchRenderOptions{gateEvaluationsActionDeclared: declared}

			var text bytes.Buffer
			if err := renderDispatchOutcome(&text, result, nil, options); err != nil {
				t.Fatal(err)
			}
			var jsonOut bytes.Buffer
			if err := renderDispatchJSON(&jsonOut, result, nil, options); err != nil {
				t.Fatal(err)
			}
			var payload map[string]any
			if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if tc.declared {
				if !strings.Contains(text.String(), `gate_evaluations_command="`+tc.wantCommand+`"`) {
					t.Fatalf("text outcome missing declared command:\n%s", text.String())
				}
				if got := payload["gate_evaluations_command"]; got != tc.wantCommand {
					t.Fatalf("json gate_evaluations_command = %v, want %q", got, tc.wantCommand)
				}
				return
			}
			hint := "gate verdicts are shown by weft run inspect --run-id " + runID
			if strings.Contains(text.String(), "list_gate_evaluations") {
				t.Fatalf("text advertised an undeclared command:\n%s", text.String())
			}
			if !strings.Contains(text.String(), `gate_verdicts_hint="`+hint+`"`) {
				t.Fatalf("text missing run inspect hint %q:\n%s", hint, text.String())
			}
			if _, ok := payload["gate_evaluations_command"]; ok {
				t.Fatalf("json advertised undeclared gate_evaluations_command: %s", jsonOut.String())
			}
		})
	}
}
