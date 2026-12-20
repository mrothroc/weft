//go:build darwin || linux

package singleshot

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdhocCustomWorkflowWithoutStatusMappingIsCaughtBeforeEngine(t *testing.T) {
	const workflow = `process: {name: integration-scratch}
initial: working
states:
 - {name: working, executor_action: implement}
 - {name: delivered, terminal: true, terminal_kind: success}
 - {name: blocked, terminal: true, terminal_kind: failure}
transitions:
 - {from: working, to: [delivered, blocked]}
gate_bindings:
 - {transition: {from: working, to: delivered}, gate: acceptance_check, auto: true}
gates: {acceptance_check: {}}
`
	f := newSingleShotScenario(t, "commit", workflow)
	f.env = append(f.env, "SS_RESULT_PATH=output/result.txt")
	f.must(t, "tasks", "update", "--task-id", f.task, "--update-fields", `{"acceptance_criteria":"output/result.txt records the fixture result"}`)
	singleShotWrite(t, filepath.Join(f.evidence, "modes"), "", 0600)
	before := f.taskStatus(t)
	yaml, diag, show := f.run(t, "workflow", "show")
	out, stderr, code := f.run(t, f.dispatchArgs()...)
	modes := f.engineModes(t)
	if show == 0 || yaml != "" || code != 2 || len(modes) != 0 {
		t.Errorf("show=%d %s dispatch=%d invocations=%v\n%s\n%s", show, diag, code, modes, out, stderr)
	}
	for _, want := range []string{"workflow_status_unmappable", "integration-scratch", "working", "in_progress", "weft-local", "Rename"} {
		if !strings.Contains(diag, want) || !strings.Contains(stderr+out, want) {
			t.Errorf("missing %q in show %s or dispatch %s %s", want, diag, out, stderr)
			break
		}
	}
	if got := f.taskStatus(t); got != before {
		t.Errorf("task changed from %s to %s", before, got)
	}
	var history struct {
		Rows []json.RawMessage `json:"gate_evaluations"`
	}
	raw := f.must(t, "tasks", "list_gate_evaluations", "--task-id", f.task)
	if err := json.Unmarshal([]byte(raw), &history); err != nil || len(history.Rows) != 0 {
		t.Fatalf("expected no gate evaluations: %s (%v)", raw, err)
	}
}
