//go:build unix

package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
)

const fullRangeBaselineWorkflow = `process: {name: opaque-baseline}
initial: alpha
states:
 - {name: alpha, executor_action: transform, prompt_template: baseline alpha work}
 - {name: beta, executor_action: transform, prompt_template: baseline beta work}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [beta]}
 - {from: beta, to: [omega]}
gate_bindings:
 - {transition: {from: alpha, to: beta}, gate: baseline_alpha, auto: true}
 - {transition: {from: alpha, to: beta}, gate: baseline_aux, auto: true}
 - {transition: {from: beta, to: omega}, gate: baseline_beta, auto: true}
gates: {baseline_alpha: {}, baseline_aux: {}, baseline_beta: {}}
`

type fullRangeBaselineGates struct{ calls []string }

func (g *fullRangeBaselineGates) RunGates(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	input, ok := output.Data.(worker.WorkflowGateInput)
	if !ok || !input.WorkspaceManaged || input.WorkspaceSnapshot == nil {
		return nil, errors.New("baseline gate missing managed workflow input")
	}
	result := &gate.RunResult{Accepted: true}
	for _, name := range names {
		switch name {
		case "baseline_alpha", "baseline_aux", "baseline_beta":
		default:
			return nil, fmt.Errorf("unexpected baseline gate %q", name)
		}
		g.calls = append(g.calls, name)
		result.Merge(gate.GateResult{GateName: name, Passed: true})
	}
	return result, nil
}

func TestAdhocFullWorkflowRangeBaseline(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, engine, _, capabilities, deps := adhocFixture(t, true)
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(fullRangeBaselineWorkflow), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "add", ".weft/process.yaml")
	fixtureGit(t, root, "commit", "-qm", "opaque baseline")
	before := fixtureGit(t, root, "rev-parse", "HEAD")
	gates := &fullRangeBaselineGates{}
	capabilities.Capabilities = runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
	if err != nil {
		t.Fatal(err)
	}
	if outcome, code := dispatch.ClassifyOutcome(out, err); outcome != "completed" || code != 0 {
		t.Fatalf("outcome=%s/%d; want completed/0", outcome, code)
	}
	if out.Observation == nil || out.Observation.Mode != "workflow" || !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportComplete {
		t.Fatalf("missing confirmed full workflow outcome: %+v", out)
	}
	var events []string
	for _, receipt := range out.Observation.Events {
		if receipt.Event == nil {
			continue
		}
		e := receipt.Event
		switch e.Kind {
		case "state_ack":
			if !receipt.Accepted {
				t.Fatal("unacknowledged state", receipt)
			}
			var entry executor.TerminalEntry
			if err := json.Unmarshal(e.Payload, &entry); err != nil {
				t.Fatal(err)
			}
			events = append(events, "state:"+entry.From+"->"+entry.State)
		case "gate_evaluation":
			if !receipt.Accepted {
				t.Fatal("unacknowledged gate", receipt)
			}
			var audit executor.GateEvaluationRecord
			if err := json.Unmarshal(e.Payload, &audit); err != nil {
				t.Fatal(err)
			}
			if !audit.Passed {
				t.Fatalf("baseline gate not passed: %+v", audit)
			}
			events = append(events, "gate:"+audit.FromState+"->"+audit.ToState+":"+audit.GateName+":"+audit.Outcome)
		case "terminal_outcome":
			if !receipt.Accepted {
				t.Fatal("unacknowledged terminal", receipt)
			}
			var terminal executor.TerminalPayload
			if err := json.Unmarshal(e.Payload, &terminal); err != nil {
				t.Fatal(err)
			}
			events = append(events, "terminal:"+string(terminal.Kind))
		}
	}
	want := []string{"state:->alpha", "gate:alpha->beta:baseline_alpha:passed", "gate:alpha->beta:baseline_aux:passed", "state:alpha->beta", "gate:beta->omega:baseline_beta:passed", "state:beta->omega", "terminal:complete"}
	if !reflect.DeepEqual(events, want) {
		t.Errorf("full-run event sequence=%q; want %q", events, want)
	}
	if want := []string{"baseline_alpha", "baseline_aux", "baseline_beta"}; !reflect.DeepEqual(gates.calls, want) {
		t.Errorf("full-run gate calls=%q; want %q", gates.calls, want)
	}
	if len(engine.roots) != 2 || engine.roots[0] == root || engine.roots[0] != engine.roots[1] {
		t.Fatalf("full-run engine workspaces=%q; want two calls in one managed workspace", engine.roots)
	}
	if !strings.Contains(engine.prompts[0], "baseline alpha work") || !strings.Contains(engine.prompts[1], "baseline beta work") {
		t.Fatalf("full-run engine order=%q", engine.prompts)
	}
	if out.Result == nil || out.Result.Kind != "git_branch" || out.Result.RepositoryLocator == "" || out.Result.RefName == "" || out.Result.BaseCommit != before || out.Result.HeadCommit == before {
		t.Fatalf("missing validated retained delivery: %+v", out.Result)
	}
	if got := fixtureGit(t, root, "rev-parse", out.Result.RefName); got != out.Result.HeadCommit {
		t.Fatalf("branch head=%s; want %s", got, out.Result.HeadCommit)
	}
	if got := fixtureGit(t, root, "show", out.Result.RefName+":result.txt"); got != "fixture stage\nfixture stage" {
		t.Fatalf("retained content=%q", got)
	}
	if got := fixtureGit(t, root, "rev-parse", "HEAD"); got != before {
		t.Fatalf("live checkout moved to %s", got)
	}
	if _, err := os.Stat(engine.roots[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("confirmed full-run workspace not cleaned: %v", err)
	}
}
