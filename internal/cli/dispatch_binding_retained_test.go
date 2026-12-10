package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// TestRetainedTaskBindingDispatchDiagnostic pins that both foreground outputs
// carry the typed retained-binding fields and never the raw SQLite text.
func TestRetainedTaskBindingDispatchDiagnostic(t *testing.T) {
	retained := &adhoclease.TaskBindingRetainedError{
		BindingID: "99506948-dc49-4cf6-adb3-0648fff73de5",
		RunID:     "84a0e1aa",
		TaskRef:   "fixture-task-ref",
		Command: []string{
			"weft", "adhoc", "recover-binding", "99506948-dc49-4cf6-adb3-0648fff73de5",
			"--root", "/fixture root", "--expected-record", "deadbeef", "--reason", "<reason>",
		},
	}
	result := dispatch.DispatchOutcome{Placement: "adhoc", TaskID: retained.TaskRef}
	t.Run("text", func(t *testing.T) {
		var out bytes.Buffer
		_ = renderDispatchAs("text", &out, result, retained)
		got := out.String()
		for _, want := range []string{
			`error_kind="adhoc_task_binding_retained"`,
			retained.BindingID,
			retained.RunID,
			"recover-binding " + retained.BindingID,
			"--expected-record",
			"--reason",
			"task has a retained ad hoc binding from an earlier run",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("text refusal missing %q:\n%s", want, got)
			}
		}
		if strings.Contains(got, "UNIQUE constraint") {
			t.Errorf("text refusal leaked SQLite text:\n%s", got)
		}
	})
	t.Run("json", func(t *testing.T) {
		var out bytes.Buffer
		_ = renderDispatchAs("json", &out, result, retained)
		var summary struct {
			ErrorKind string         `json:"error_kind"`
			Message   string         `json:"message"`
			NextStep  string         `json:"next_step"`
			Details   map[string]any `json:"details"`
		}
		if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
			t.Fatalf("invalid json: %v\n%s", err, &out)
		}
		if summary.ErrorKind != adhoclease.ErrorKindTaskBindingRetained ||
			summary.Message != "task has a retained ad hoc binding from an earlier run" {
			t.Fatalf("json refusal kind/message: %+v", summary)
		}
		if summary.Details["binding_id"] != retained.BindingID ||
			summary.Details["run_id"] != retained.RunID ||
			summary.Details["task_ref"] != retained.TaskRef {
			t.Fatalf("json refusal details: %+v", summary.Details)
		}
		command, _ := summary.Details["recover_binding_command"].(string)
		if !strings.Contains(command, "recover-binding "+retained.BindingID) || !strings.Contains(command, "--root /fixture root") {
			t.Fatalf("json refusal command: %q", command)
		}
		if !strings.Contains(summary.NextStep, "recover-binding "+retained.BindingID) {
			t.Fatalf("json refusal next_step: %q", summary.NextStep)
		}
		if strings.Contains(out.String(), "UNIQUE constraint") {
			t.Fatalf("json refusal leaked SQLite text:\n%s", &out)
		}
	})
}
