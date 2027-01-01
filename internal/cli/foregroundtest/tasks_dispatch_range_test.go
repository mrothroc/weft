//go:build darwin || linux

package foregroundtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

const noRangeCLIWorkflow = `process: {name: opaque-baseline}
initial: alpha
states:
 - {name: alpha, executor_action: transform}
 - {name: beta, executor_action: transform}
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

type noRangeCLIGates struct{ calls []string }

func (g *noRangeCLIGates) RunGates(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	input, ok := output.Data.(worker.WorkflowGateInput)
	if !ok || !input.WorkspaceManaged || input.WorkspaceSnapshot == nil {
		return nil, errors.New("baseline gate missing managed input")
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

func TestTasksDispatchNoRangeBaseline(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root, engine, _, capabilities, deps := cliWorkflowFixture(t)
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(noRangeCLIWorkflow), 0600); err != nil {
		t.Fatal(err)
	}
	clifixture.Git(t, root, "add", ".weft/process.yaml")
	clifixture.Git(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "opaque baseline")
	before := clifixture.Git(t, root, "rev-parse", "HEAD")
	gates := &noRangeCLIGates{}
	capabilities.Capabilities = runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}
	installCLIFixtureTool(t, deps)
	var out bytes.Buffer
	tasksDispatchCmd.SetOut(&out)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "baseline work", "--placement", "adhoc", "--executor", "fixture", "--model", "baseline-model", "--root", root})
	if err := tasksDispatchCmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var sequence []string
	var resultFields map[string]string
	for _, line := range strings.Split(out.String(), "\n") {
		switch {
		case strings.Contains(line, " state="):
			sequence = append(sequence, line[strings.Index(line, "state="):])
		case strings.Contains(line, " gate="):
			sequence = append(sequence, line[strings.Index(line, "gate="):])
		case strings.HasPrefix(line, "mode="):
			sequence = append(sequence, line)
		case strings.HasPrefix(line, "outcome="):
			prefix, suffix, ok := strings.Cut(line, " run=")
			if !ok {
				t.Fatalf("terminal line missing run identity: %q", line)
			}
			_, suffix, ok = strings.Cut(suffix, " placement=")
			if !ok {
				t.Fatalf("terminal line missing placement: %q", line)
			}
			sequence = append(sequence, prefix+" placement="+suffix)
		case strings.HasPrefix(line, "result="):
			var status, repository, ref, base, head string
			if n, err := fmt.Sscanf(line, "result=%s repository=%q ref=%q base=%q head=%q", &status, &repository, &ref, &base, &head); err != nil || n != 5 {
				t.Fatalf("malformed result line %q: fields=%d error=%v", line, n, err)
			}
			resultFields = map[string]string{"result": status, "repository": repository, "ref": ref, "base": base, "head": head}
		}
	}
	want := []string{
		`state="alpha" from="" visit=1 ack=confirmed`,
		`gate="baseline_alpha" provider="" edge="alpha->beta" evaluation_attempt=1 outcome=passed policy=none audit=confirmed class="" error_class="" reason="" diagnostic="" gate_reason=""`,
		`gate="baseline_aux" provider="" edge="alpha->beta" evaluation_attempt=1 outcome=passed policy=none audit=confirmed class="" error_class="" reason="" diagnostic="" gate_reason=""`,
		`state="beta" from="alpha" visit=2 ack=confirmed`,
		`gate="baseline_beta" provider="" edge="beta->omega" evaluation_attempt=1 outcome=passed policy=none audit=confirmed class="" error_class="" reason="" diagnostic="" gate_reason=""`,
		`state="omega" from="beta" visit=3 ack=confirmed`,
		`mode="workflow" gates=["baseline_alpha","baseline_aux","baseline_beta"] gate_roster_source=evaluations`,
		`outcome=completed exit_code=0 placement=adhoc provider_terminal=confirmed report_kind="complete"`,
	}
	if !reflect.DeepEqual(sequence, want) {
		t.Errorf("full-run CLI sequence=%q; want %q\n%s", sequence, want, out.String())
	}
	if want := []string{"baseline_alpha", "baseline_aux", "baseline_beta"}; !reflect.DeepEqual(gates.calls, want) {
		t.Errorf("full-run gate calls=%q; want %q", gates.calls, want)
	}
	if clifixture.TerminalCount(out.String()) != 1 || engine.Calls != 2 || !reflect.DeepEqual(engine.Models, []string{"baseline-model", "baseline-model"}) {
		t.Fatalf("full-run invocation/terminal changed: engine=%+v\n%s", engine, out.String())
	}
	if len(engine.Roots) != 2 || engine.Roots[0] == root || engine.Roots[0] != engine.Roots[1] {
		t.Fatalf("wrong managed engine roots: %q", engine.Roots)
	}
	if resultFields["result"] != "validated" || resultFields["repository"] == "" || resultFields["ref"] == "" || resultFields["base"] != before || resultFields["head"] == "" || resultFields["head"] == before {
		t.Fatalf("missing validated full-run result: %v", resultFields)
	}
	if got := clifixture.Git(t, root, "rev-parse", resultFields["ref"]); got != resultFields["head"] {
		t.Fatalf("retained branch head=%s; want %s", got, resultFields["head"])
	}
	if got := clifixture.Git(t, root, "show", resultFields["ref"]+":result.txt"); got != "fixture stage\nfixture stage" {
		t.Fatalf("retained result=%q", got)
	}
	if got := clifixture.Git(t, root, "rev-parse", "HEAD"); got != before {
		t.Fatalf("source HEAD changed: %s", got)
	}
	if _, err := os.Stat(engine.Roots[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("full-run workspace not cleaned: %v", err)
	}
}
