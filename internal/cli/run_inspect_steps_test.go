//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/testutil/clifixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const inspectStepsWorkflow = `process: {name: cli-fixture}
initial: first
states:
 - {name: first, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: first, to: [done]}
gate_bindings:
 - {transition: {from: first, to: done}, gate: gate_one, auto: true, on_unavailable: fail}
 - {transition: {from: first, to: done}, gate: gate_two, auto: true, on_unavailable: fail}
gates: {gate_one: {}, gate_two: {}}
`

type inspectTwoGateRunner struct{}

func (*inspectTwoGateRunner) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	result := &gate.RunResult{Accepted: true}
	for _, name := range names {
		result.Merge(gate.GateResult{GateName: name, Passed: true})
	}
	return result, nil
}

func runInspectStepsFixture(t *testing.T) (root, runID string) {
	t.Helper()
	singleShotCommandFixture(t)
	engine := &cliFixtureEngine{}
	root, adhoc, deps := clifixture.SetupWorkflow(t, engine, &inspectTwoGateRunner{})
	if err := writeInspectWorkflow(root); err != nil {
		t.Fatal(err)
	}
	cliFixtureGit(t, root, "add", ".weft/process.yaml")
	cliFixtureGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "two gate workflow")
	adhoc.WrapRunOnce = func(next dispatch.RunOnceFunc) dispatch.RunOnceFunc {
		return func(ctx context.Context, in worker.RunInput) (worker.RunObservation, error) {
			runID = in.Lease.Run.RunID
			return next(ctx, in)
		}
	}
	installCLIFixtureTool(t, deps)
	var out bytes.Buffer
	tasksDispatchCmd.SetContext(t.Context())
	tasksDispatchCmd.SetOut(&out)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture work", "--placement", "adhoc", "--executor", "fixture", "--root", root})
	if err := tasksDispatchCmd.Execute(); err != nil {
		t.Fatalf("dispatch: %v\n%s", err, out.String())
	}
	if runID == "" {
		t.Fatalf("dispatch reported no run id: %s", out.String())
	}
	return root, runID
}

func writeInspectWorkflow(root string) error {
	return os.WriteFile(root+"/.weft/process.yaml", []byte(inspectStepsWorkflow), 0600)
}

type inspectStep struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
}

type inspectStepsReport struct {
	RunID             string `json:"run_id"`
	TerminalConfirmed bool   `json:"terminal_confirmed"`
	GateEvaluations   []struct {
		GateName   string `json:"gate_name"`
		StartedAt  string `json:"started_at"`
		FinishedAt string `json:"finished_at"`
	} `json:"gate_evaluations"`
	Steps []inspectStep `json:"steps"`
}

func inspectSteps(t *testing.T, root, runID, format string) (string, inspectStepsReport) {
	t.Helper()
	var output bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	cmd.SetOut(&output)
	cmd.Flags().String("root", root, "")
	cmd.Flags().String("run-id", runID, "")
	if format != "" {
		cmd.Flags().String("output-format", format, "")
	}
	if err := runInspect(cmd, nil, runtimepath.CaptureProcess()); err != nil {
		t.Fatalf("run inspect (%s): %v", format, err)
	}
	report := inspectStepsReport{}
	if format == "" || format == "json" {
		if err := json.Unmarshal(output.Bytes(), &report); err != nil {
			t.Fatalf("decode run inspect: %v\n%s", err, output.String())
		}
	}
	return output.String(), report
}

func assertStepTiming(t *testing.T, step inspectStep, notBefore time.Time) (time.Time, time.Time) {
	t.Helper()
	if step.Name == "" || step.Kind == "" || step.StartedAt == "" || step.FinishedAt == "" {
		t.Fatalf("incomplete step timing: %+v", step)
	}
	start, err := timefmt.Parse(step.StartedAt)
	if err != nil {
		t.Fatalf("step %s started_at %q is not timefmt: %v", step.Name, step.StartedAt, err)
	}
	finish, err := timefmt.Parse(step.FinishedAt)
	if err != nil {
		t.Fatalf("step %s finished_at %q is not timefmt: %v", step.Name, step.FinishedAt, err)
	}
	if start.Before(notBefore) || finish.Before(notBefore) {
		t.Fatalf("step %s timestamp was not observed during this run: %s..%s", step.Name, step.StartedAt, step.FinishedAt)
	}
	if start.After(finish) {
		t.Fatalf("step %s started after it finished: %s > %s", step.Name, step.StartedAt, step.FinishedAt)
	}
	return start, finish
}

func TestRunInspectReportsPerGateStartAndEnd(t *testing.T) {
	notBefore := time.Now().UTC().Add(-time.Second)
	root, runID := runInspectStepsFixture(t)
	jsonText, report := inspectSteps(t, root, runID, "")
	text, _ := inspectSteps(t, root, runID, "text")
	if report.RunID != runID || !report.TerminalConfirmed {
		t.Fatalf("inspect report missing terminal: %+v", report)
	}
	if len(report.GateEvaluations) != 2 {
		t.Fatalf("gate evaluations = %d, want 2", len(report.GateEvaluations))
	}
	for i, evaluation := range report.GateEvaluations {
		if evaluation.GateName != []string{"gate_one", "gate_two"}[i] {
			t.Fatalf("gate evaluation %d = %q, want execution order", i, evaluation.GateName)
		}
		start, err := timefmt.Parse(evaluation.StartedAt)
		if err != nil || start.Before(notBefore) {
			t.Fatalf("gate %s started_at %q: %v", evaluation.GateName, evaluation.StartedAt, err)
		}
		finish, err := timefmt.Parse(evaluation.FinishedAt)
		if err != nil || finish.Before(notBefore) || start.After(finish) {
			t.Fatalf("gate %s finished_at %q: %v", evaluation.GateName, evaluation.FinishedAt, err)
		}
	}
	var gates []inspectStep
	for _, step := range report.Steps {
		if step.Kind == "gate" {
			gates = append(gates, step)
		}
		assertStepTiming(t, step, notBefore)
	}
	if len(gates) != 2 || gates[0].Name != "gate_one" || gates[1].Name != "gate_two" {
		t.Fatalf("gate steps = %+v, want gate_one then gate_two", gates)
	}
	for _, step := range gates {
		if !strings.Contains(jsonText, `"name":"`+step.Name+`"`) {
			t.Errorf("JSON inspect omitted gate %s: %s", step.Name, jsonText)
		}
		if !strings.Contains(text, "step="+step.Name+" ") {
			t.Errorf("text inspect omitted gate %s: %s", step.Name, text)
		}
	}
}

func TestRunInspectReportsPostcheckTiming(t *testing.T) {
	notBefore := time.Now().UTC().Add(-time.Second)
	root, runID := runInspectStepsFixture(t)
	_, report := inspectSteps(t, root, runID, "")
	found := false
	for _, step := range report.Steps {
		if step.Kind == "postcheck" || step.Name == "external_effect_postcheck" {
			found = true
			if step.Name != "external_effect_postcheck" {
				t.Fatalf("postcheck step name = %q", step.Name)
			}
			assertStepTiming(t, step, notBefore)
		}
	}
	if !found {
		t.Fatalf("run inspect did not report the external-effect postcheck: %+v", report.Steps)
	}
}

func TestRunInspectReportsPrecheckAndDrainTiming(t *testing.T) {
	notBefore := time.Now().UTC().Add(-time.Second)
	root, runID := runInspectStepsFixture(t)
	jsonText, report := inspectSteps(t, root, runID, "")
	textOutput, _ := inspectSteps(t, root, runID, "text")
	index := map[string]int{}
	jsonSteps := map[string]inspectStep{}
	for i, step := range report.Steps {
		assertStepTiming(t, step, notBefore)
		index[step.Name] = i
		jsonSteps[step.Name] = step
	}
	precheck, preOK := index["external_effect_precheck"]
	drain, drainOK := index["process_drain"]
	gateOne, gateOK := index["gate_one"]
	postcheck, postOK := index["external_effect_postcheck"]
	if !preOK || !drainOK || !gateOK || !postOK {
		t.Fatalf("missing step timings: %+v", report.Steps)
	}
	if !(precheck < drain && drain < postcheck && postcheck < gateOne) {
		t.Fatalf("steps out of execution order: precheck=%d drain=%d postcheck=%d gate=%d (%+v)", precheck, drain, postcheck, gateOne, report.Steps)
	}
	for _, name := range []string{"external_effect_precheck", "process_drain", "gate_one", "gate_two", "external_effect_postcheck"} {
		if !strings.Contains(jsonText, name) || !strings.Contains(textOutput, name) {
			t.Errorf("missing %q in JSON or text output:\njson=%s\ntext=%s", name, jsonText, textOutput)
		}
	}
	textLines := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(textOutput), "\n") {
		if strings.HasPrefix(line, "step=") {
			name, _, _ := strings.Cut(strings.TrimPrefix(line, "step="), " ")
			textLines[name] = line
			for _, field := range []string{"kind=", "started_at=", "finished_at="} {
				if !strings.Contains(line, field) {
					t.Errorf("step line missing %s: %q", field, line)
				}
			}
		}
	}
	for name, step := range jsonSteps {
		line := textLines[name]
		if !strings.Contains(line, "started_at="+step.StartedAt) || !strings.Contains(line, "finished_at="+step.FinishedAt) {
			t.Errorf("text output differs from JSON for %s: line=%q step=%+v", name, line, step)
		}
	}
}
