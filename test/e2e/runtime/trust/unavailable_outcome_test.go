//go:build unix

package trust

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestUnavailableGateOutcome(t *testing.T) {
	const name = "optional_fixture"
	for _, policy := range []string{"", "fail", "allow_if_unresolved"} {
		label := policy
		if label == "" {
			label = "omitted"
		}
		t.Run(label, func(t *testing.T) {
			workflow := baseWorkflow + "gates:\n  " + name + ": {}\ngate_bindings:\n - transition: {from: working, to: delivered}\n   gate: " + name + "\n   allow_unresolved: fixture has no evaluator\n"
			if policy != "" {
				workflow += "   on_unavailable: " + policy + "\n"
			}
			f := newFixture(t, true, workflow, "")
			f.dispatch()
			expectedStatus := "escalated"
			if policy == "fail" {
				expectedStatus = "blocked"
			}
			f.waitSettled(expectedStatus)
			f.assertGitExecution()
			rows, err := e2eutil.ReadGateEvaluationsMCP(f.env.MCP, f.task)
			if err != nil {
				t.Fatal(err)
			}
			action := "escalate"
			if policy == "fail" {
				action = "fail"
			}
			if policy == "allow_if_unresolved" {
				action = "pass"
			}
			if len(rows) != 1 {
				t.Fatalf("gate %s has no truthful public audit: %+v", name, rows)
			}
			row := rows[0]
			if row.GateName != name || row.Outcome != "unavailable" || row.Passed || row.PolicyAction != action || row.UnavailabilityClass != gate.UnavailabilityUnresolved {
				t.Errorf("gate %s audit=%+v", name, row)
			}
			if action != "pass" {
				f.assertNotDelivered(name)
				status := "escalated"
				if action == "fail" {
					status = "blocked"
				}
				if got := f.taskObject()["status"]; got != status {
					t.Errorf("gate %s policy %s did not produce %s: %v", name, action, status, got)
				}
				if action == "escalate" {
					object := e2eutil.ToolObject(t, f.env.MCP.CallTool("tasks", map[string]any{"action": "list_escalations", "task_id": f.task}))
					raw, marshalErr := json.Marshal(object)
					if marshalErr != nil {
						t.Fatal(marshalErr)
					}
					if !strings.Contains(string(raw), name) || !strings.Contains(string(raw), "policy_action") || !strings.Contains(string(raw), "escalate") {
						t.Errorf("gate %s escalation outcome did not name gate/action: %s", name, raw)
					}
				} else if reason := f.terminalReason(status); !strings.Contains(reason, name) {
					t.Errorf("gate %s %s outcome did not name gate: %s", name, action, reason)
				}
				t.Logf("characterization: gate=%s policy=%s blocks and names gate", name, action)
				return
			}
			f.assertNotDelivered(name)
			if status := f.taskObject()["status"]; status != "escalated" {
				t.Fatalf("waiver-only run did not escalate: %v", status)
			}
			escalation := e2eutil.ToolObject(t, f.env.MCP.CallTool("tasks", map[string]any{"action": "list_escalations", "task_id": f.task}))
			raw, err := json.Marshal(escalation)
			if err != nil || !strings.Contains(string(raw), "NO_EVALUATED_GATE_PASS") || !strings.Contains(string(raw), "verification.commands") {
				t.Errorf("waiver-only run omitted the evidence escalation: %s (%v)", raw, err)
			}
			log, err := os.ReadFile(f.log)
			if err != nil {
				t.Fatal(err)
			}
			namedPolicy := false
			for _, line := range strings.Split(string(log), "\n") {
				if strings.Contains(line, name) && strings.Contains(line, "unavailability_class") && strings.Contains(line, "unresolved") && strings.Contains(line, "policy_action") && strings.Contains(line, "pass") {
					namedPolicy = true
				}
			}
			if !namedPolicy {
				t.Errorf("gate %s continuation log omitted unavailability_class=unresolved policy_action=pass", name)
			}
			t.Logf("characterization: acknowledged gate=%s unavailable/pass audit exists", name)
		})
	}
}
