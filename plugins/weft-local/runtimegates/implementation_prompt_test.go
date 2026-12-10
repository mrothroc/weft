package runtimegates_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/runevidence"
	"wefthq.dev/weft/plugins/weft-local/workflow"
	"wefthq.dev/weft/plugins/weft-local/workflows"
	"wefthq.dev/weft/sdlc-contract/workflowprompt"
)

type implementationPromptEngine struct {
	calls   int
	spec    json.RawMessage
	managed bool
}

func (e *implementationPromptEngine) Execute(_ context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	e.spec = append(json.RawMessage(nil), lease.TaskSpec...)
	e.managed = ws.ManagedIdentity != nil
	return gate.StageOutput{}, nil
}

func TestStockImplementationPromptRequiresLocalCommit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// Read the same embedded canonical definition the bundled plugin dispatches.
	raw, err := workflows.Read("software-engineering")
	if err != nil {
		t.Fatal(err)
	}
	def, err := process.ParseProcessYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	if def.States["in_progress"].ExecutorAction != "implement" {
		t.Fatal("stock implementation state was not loaded")
	}
	spec := json.RawMessage(`{"task":{"id":"fixture","title":"Preserve payload","description":"Keep pkg/widget.go behavior intact.","acceptance_criteria":"Preserve the fixture behavior."},"agent_guide":"keep existing guide"}`)
	backend := newVerificationWorkflowBackend(spec, "fixture", "fixture", "completed")
	backend.leases[0].Workflow.ProcessYAML = string(runtimeGateFixtureWorkflow(raw))
	engine := &implementationPromptEngine{}
	runner := coreworker.NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, promptManagedProvisioner(t, backend.leases[0]), &promptCapabilityGates{capabilities: promptGateDeclarations(t, map[string][]string{"verification": {workflowprompt.NoChange}, "acceptance_check": {workflowprompt.NoChange}})})
	runner.SetPromptContextExtractor(workflow.NewPromptContextExtractor())
	if err := runner.RunWorkflow(withPromptFixtureGrant(t.Context(), backend.leases[0]), backend.leases[0]); err != nil {
		t.Fatal(err)
	}
	if engine.calls != 1 || len(backend.getCompleted()) != 1 || !engine.managed {
		t.Fatalf("implementation executions=%d completed=%v managed=%v", engine.calls, backend.getCompleted(), engine.managed)
	}
	var received struct {
		Task       struct{ Title, Description string }
		AgentGuide string `json:"agent_guide"`
	}
	if err := json.Unmarshal(engine.spec, &received); err != nil {
		t.Fatal(err)
	}
	prompt := cliexec.PrependNamedResultInstruction(received.Task.Description)
	const directive = "commit your changes locally on the current branch; do not push"
	lower := strings.ToLower(prompt)
	if !strings.Contains(lower, directive) {
		t.Errorf("executor implementation prompt omitted local-commit/no-push directive: %s", prompt)
	}
	if strings.Contains(strings.ReplaceAll(lower, "do not push", ""), "push") {
		t.Errorf("executor prompt contains a push instruction: %s", prompt)
	}
	for _, guidance := range []string{
		"If you changed the task's files, summarize the committed result and checks performed, and do not print a no-change block.",
		"If the task legitimately needs no changes", "final stdout block shown below", "Use exactly one block at the end of completed stdout.",
		"marker must be on a line by itself with nothing else on that line, including",
		"no leading or trailing spaces or tabs. Only whitespace may follow the block.",
		"<weft-no-change>", "</weft-no-change>", `"version":1`, `"reason":`, `"checks":`, `"name":`, `"result":`,
	} {
		if !strings.Contains(prompt, guidance) {
			t.Errorf("delivered stock implementation prompt omitted no-change guidance %q: %s", guidance, prompt)
		}
	}
	// The actual delivered example must obey the same grammar the gate enforces.
	start := strings.Index(prompt, gatecatalog.NoChangeOpen+"\n")
	end := strings.Index(prompt, "\n"+gatecatalog.NoChangeClose)
	if start < 0 || end < start {
		t.Fatal("delivered prompt has no standalone no-change example")
	}
	example := prompt[start : end+1+len(gatecatalog.NoChangeClose)]
	for _, tc := range []struct {
		name, output string
		wantError    bool
	}{
		{"exact example", example, false},
		{"CRLF", strings.ReplaceAll(example, "\n", "\r\n"), false},
		{"whitespace after block", example + "\n \t", false},
		{"leading marker space", " " + example, true},
		{"trailing marker tab", strings.Replace(example, gatecatalog.NoChangeOpen, gatecatalog.NoChangeOpen+"\t", 1), true},
		{"closing marker space", example + " ", true},
		{"repeated block", example + "\n" + example, true},
		{"nonterminal block", example + "\nSummary", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := runevidence.ParseArtifact(tc.output)
			if tc.wantError {
				if err == nil {
					t.Fatal("parser accepted output forbidden by the prompt's block instruction")
				}
			} else if err != nil || payload == nil {
				t.Fatalf("parser refused output allowed by the prompt: payload=%v err=%v", payload, err)
			}
		})
	}
	for _, existing := range []string{"# Task: Preserve payload", "Keep pkg/widget.go behavior intact.", "Preserve the fixture behavior.", "SCOPE:", "Assigned Task ID: fixture", "Likely In-Scope Files/Packages:", "pkg/widget.go"} {
		if !strings.Contains(prompt, existing) {
			t.Errorf("executor prompt dropped existing content %q: %s", existing, prompt)
		}
	}
	if received.Task.Title != "Preserve payload" || received.AgentGuide != "keep existing guide" {
		t.Fatalf("augmentation changed unrelated payload: %s", engine.spec)
	}
}

func TestStockImplementationPromptNonManagedNeutral(t *testing.T) {
	ct := promptTestT{t}
	for _, c := range workflowprompt.Cases() {
		if c.ID == "local-nonmanaged/in_progress" {
			workflowprompt.AssertCase(ct, c.ID, promptRuntimeAdapter{}.Observe(ct, c.Scenario))
			return
		}
	}
	t.Fatal("missing non-managed contract case")
}
