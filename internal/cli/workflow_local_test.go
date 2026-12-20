package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestWorkflowShowLocalExecutionSources(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir(".weft", 0700); err != nil {
		t.Fatal(err)
	}
	base := "process: {name: test}\ninitial: draft\nstates: [{name: draft, executor_action: compose}, {name: inspect, executor_action: inspect}, {name: in_progress}, {name: done, terminal: true, terminal_kind: success}]\ntransitions: [{from: draft, to: [inspect]}, {from: inspect, to: [in_progress]}, {from: in_progress, to: [done]}]\n"
	for k, v := range map[string]string{"process.yaml": base, "execution.local.yaml": "stages: {inspect: {model: provider/model:variant, engine: reviewer}, draft: {options: {effort: high}}}"} {
		if err := os.WriteFile(".weft/"+k, []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := &cobra.Command{}
	var out, diag strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&diag)
	if err := runWorkflowShow(cmd, nil); err != nil {
		t.Fatal(err)
	}
	if out.String() != base || diag.String() != `workflow=".weft/process.yaml" tier=1
state="draft" execution.options["effort"]="high" source=".weft/execution.local.yaml"
state="inspect" execution.engine="reviewer" source=".weft/execution.local.yaml"
state="inspect" execution.model="provider/model:variant" source=".weft/execution.local.yaml"
` {
		t.Fatalf("stdout=%q stderr=%q", out.String(), diag.String())
	}
}

func TestWorkflowShowLocalExecutionReload(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(".weft/workflows", 0700); err != nil {
		t.Fatal(err)
	}
	base := `process: {name: sample}
initial: work
states: [{name: work, executor_action: run, execution: {model: base}}, {name: in_progress}, {name: done, terminal: true, terminal_kind: success}]
transitions: [{from: work, to: [in_progress]}, {from: in_progress, to: [done]}]
`
	if err := os.WriteFile(".weft/workflows/default.yaml", []byte(base), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	cmd.Flags().Bool("project", true, "")
	var out, diag strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&diag)
	if err := runWorkflowShow(cmd, nil); err != nil || diag.Len() != 0 {
		t.Fatalf("initial: %v %s", err, diag.String())
	}
	original := out.String()
	out.Reset()
	const local = ".weft/execution.local.yaml"
	if err := os.WriteFile(local, []byte("stages: {work: {model: base}}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runWorkflowShow(cmd, nil); err != nil || out.String() != original || diag.String() != `workflow=".weft/workflows/default.yaml" tier=2
state="work" execution.model="base" source=".weft/execution.local.yaml"
` {
		t.Fatalf("project: %v %s %s", err, out.String(), diag.String())
	}
	out.Reset()
	if err := os.WriteFile(local, []byte("stages: {work: {gates: []}}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runWorkflowShow(cmd, nil); err == nil || !strings.Contains(err.Error(), local) || out.Len() != 0 {
		t.Fatalf("invalid file: %v %s", err, out.String())
	}
}

func TestWorkflowShowStoredTaskMappingReload(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(".weft/workflows", 0700); err != nil {
		t.Fatal(err)
	}
	const path = ".weft/workflows/default.yaml"
	const invalid = `process: {name: sample}
initial: working
states: [{name: working, executor_action: implement}, {name: delivered, terminal: true, terminal_kind: success}]
transitions: [{from: working, to: [delivered]}]
`
	valid := strings.ReplaceAll(invalid, "working", "in_progress")
	for _, yaml := range []string{valid, invalid, valid} {
		if err := os.WriteFile(path, []byte(yaml), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := &cobra.Command{}
		var out strings.Builder
		cmd.SetOut(&out)
		err := runWorkflowShow(cmd, nil)
		if yaml == invalid {
			if err == nil || !strings.Contains(err.Error(), "workflow_status_unmappable") || !strings.Contains(err.Error(), "in_progress") || out.Len() != 0 {
				t.Fatalf("invalid show: %v %q", err, out.String())
			}
		} else if err != nil || out.String() != yaml {
			t.Fatalf("valid show: %v %q", err, out.String())
		}
		if _, err := os.Stat(".weft/sdlc.db"); !os.IsNotExist(err) {
			t.Fatalf("inspection opened a task store: %v", err)
		}
	}
}
