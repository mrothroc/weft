//go:build unix

package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestDecisionResumeAdhoc(t *testing.T)         { decisionResume(t, "", false) }
func TestDecisionResumePool(t *testing.T)          { decisionResume(t, "pool", false) }
func TestDecisionResumeMissingBranch(t *testing.T) { decisionResume(t, "", true) }

func TestDecisionRequestVerificationRefusal(t *testing.T) {
	// The automatic gate can run immediately after the first work stage.
	// Commit delivery there, then introduce an ignored policy absent from HEAD.
	const workflow = `process: {name: verification-fixture}
initial: in_progress
states:
 - {name: todo}
 - {name: claimed}
 - {name: in_progress, executor_action: implement, escalation_state: escalated}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: escalated, escalation_handler: escalated}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [in_progress]}
 - {from: in_progress, to: [completed]}
 - {from: completed, to: [todo]}
universal_transitions: [escalated]
hints:
  escalation_handler.escalated: Surface the exact question
gates: {verification: {}}
gate_bindings:
 - {transition: {from: in_progress, to: completed}, gate: verification, auto: true}
`
	config := strings.ReplaceAll(e2eutil.WorkerConfigYAML(), "codex", "claude")
	f := e2eutil.NewPublicationWorkspaceWithConfig(t, true, workflow, "", config)
	script := fmt.Sprintf(`#!/bin/sh
set -eu
obs=%q
cat > "$obs/prompt"
echo turn >> "$obs/turns"
echo delivered > answer.txt
git add answer.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm delivery
git rev-parse HEAD > "$obs/head"
git symbolic-ref HEAD > "$obs/branch"
echo 'verification: {commands: [[test, -s, answer.txt]]}' > .weft/verification.yaml
echo '%s'
`, f.Observation, strings.TrimSpace(e2eutil.NativeClaudeResultStream("Delivered.")))
	executortest.WriteFakeEngine(t, filepath.Join(f.Env.Root, "bin", "claude"), executortest.WithReadinessArgv(script, "auth", "status"))
	f.Task = f.Env.CreateTask(t, f.Project, "Verify delivery", "Commit the delivery.")
	out, err := f.CLI("tasks", "dispatch", f.Task, "--placement", "adhoc", "--executor", "claude", "--root", f.Env.Root)
	if err == nil || !strings.Contains(string(out), "outcome=escalated exit_code=3") {
		t.Fatalf("expected human escalation, got %s %v", out, err)
	}
	if f.Observed("turns") != "turn" || f.Git("rev-parse", f.Observed("branch")) != f.Observed("head") {
		t.Fatal("expected one engine turn with a retained delivery commit")
	}
	assertVerificationRequest(t, f)
}

func decisionResume(t *testing.T, destination string, missing bool) {
	config := strings.ReplaceAll(e2eutil.WorkerConfigYAML(), "codex", "claude")
	const workflow = `process: {name: color-fixture}
initial: prepare
states:
 - {name: prepare, executor_action: execute, prompt_template: prepare-palette}
 - {name: in_progress, executor_action: execute, prompt_template: select-color}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: escalated, terminal: true, terminal_kind: failure}
transitions:
 - {from: prepare, to: [in_progress]}
 - {from: in_progress, to: [completed]}
 - {from: completed, to: [prepare]}
universal_transitions: [escalated]
`
	f := e2eutil.NewPublicationWorkspaceWithConfig(t, true, workflow, "", config)
	const answer = "publish-indigo-1747"
	script := fmt.Sprintf(`#!/bin/sh
set -eu
obs=%q
echo turn >> "$obs/turns"
cat > "$obs/prompt"
if grep -Fq prepare-palette "$obs/prompt"; then
  test ! -f "$obs/prepared"
  touch "$obs/prepared"
  echo '%s'
  exit 0
fi
test -f "$obs/prepared"
grep -Fq select-color "$obs/prompt"
if test ! -f "$obs/parked"; then
  echo parked > answer.txt
  git add answer.txt
  git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm parked
  git symbolic-ref HEAD > "$obs/branch"
  git rev-parse HEAD > "$obs/parked"
  echo '%s'
else
  git symbolic-ref HEAD > "$obs/successor"
  git rev-parse HEAD > "$obs/base"
  test "$(cat "$obs/base")" = "$(cat "$obs/parked")"
  grep -Fq %q "$obs/prompt"
  echo delivered > answer.txt
  git add answer.txt
  git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm delivered
  echo '%s'
fi
`, f.Observation, strings.TrimSpace(e2eutil.NativeClaudeResultStream("Prepared.")),
		strings.TrimSpace(e2eutil.NativeClaudeResultStream("Please confirm the color.")), answer,
		strings.TrimSpace(e2eutil.NativeClaudeResultStream("Delivered.")))
	executortest.WriteFakeEngine(t, filepath.Join(f.Env.Root, "bin", "claude"), executortest.WithReadinessArgv(script, "auth", "status"))
	f.Task = f.Env.CreateTask(t, f.Project, "Color selection", "Commit the selected color.")
	out, err := f.CLI("tasks", "dispatch", f.Task, "--placement", "adhoc", "--executor", "claude", "--root", f.Env.Root)
	if err == nil || !strings.Contains(string(out), "outcome=escalated exit_code=3") {
		t.Fatalf("expected human escalation, got %s %v", out, err)
	}
	head := f.Observed("parked")
	if f.Git("rev-parse", f.Observed("branch")) != head {
		t.Fatal("lease branch did not retain the parked commit")
	}
	var page struct {
		Items []struct {
			ID       string `json:"request_id"`
			Run      string `json:"run_id"`
			Question string
			Options  []struct{ Key, Effect string }
		}
	}
	out, err = f.CLI("decisions", "list", "--view", "requests", "--project-id", f.Project, "--task-id", f.Task, "--state", "pending", "--output-format", "json")
	if err != nil || json.Unmarshal(out, &page) != nil || len(page.Items) != 1 || page.Items[0].Run == "" || !strings.Contains(page.Items[0].Question, "confirm the color") {
		t.Fatalf("expected one parked run, got %s %v", out, err)
	}
	request := page.Items[0]
	var key string
	for _, option := range request.Options {
		if option.Effect == "redirected" {
			key = option.Key
			break
		}
	}
	if key == "" {
		t.Fatalf("parked request has no redirect option: %+v", request.Options)
	}
	args := []string{"decisions", "answer", "--request-id", request.ID, "--option", key, "--note", answer, "--decided-by", "human"}
	if destination == "pool" {
		f.Log, f.Stop = e2eutil.AFStartWorkerWithBinary(t, e2eutil.PublicationBinary(), f.Env.Root, f.ChildEnv)
		e2eutil.WorkerConcurrencyWait(t, "worker registration missing", func() bool { data, _ := os.ReadFile(f.Log); return strings.Contains(string(data), "worker registered") })
		args = append(args, "--placement", destination)
	}
	if missing {
		f.Git("update-ref", "-d", f.Observed("branch"), head)
	}
	out, err = f.CLI(args...)
	if missing {
		if err == nil || !strings.Contains(err.Error(), `"error_kind":"decision_recovery_required"`) || f.Env.GetTask(t, f.Task).Status != "escalated" || f.Observed("turns") != "turn\nturn" {
			t.Fatalf("expected recovery refusal without another engine call: %s %v", out, err)
		}
		return
	}
	var receipt struct {
		Answer struct {
			Actor, Note, Option string
			DecidedBy           string `json:"decided_by"`
		}
	}
	if err != nil || json.Unmarshal(out, &receipt) != nil || receipt.Answer.Actor != "operator" ||
		receipt.Answer.DecidedBy != "human" || receipt.Answer.Option != key || receipt.Answer.Note != answer {
		t.Fatalf("expected audited operator answer for %q, got %s %v", key, out, err)
	}
	if destination == "pool" {
		f.WaitSettled()
	}
	if got := f.Env.GetTask(t, f.Task).Status; got != "completed" {
		t.Fatalf("answer left task %q, want completed without redispatch, receipt %s", got, out)
	}
	if f.Observed("successor") == f.Observed("branch") || f.Observed("turns") != "turn\nturn\nturn" {
		t.Fatal("expected one new turn in a fresh lease workspace")
	}
	if _, err := f.CLI(args...); err == nil || !strings.Contains(err.Error(), `"error_kind":"decision_answer_conflict"`) || f.Observed("turns") != "turn\nturn\nturn" {
		t.Fatalf("duplicate answer: %v", err)
	}
	if base := f.Observed("base"); base != head {
		t.Fatalf("successor base %s, want parked head %s", base, head)
	}
}

func assertVerificationRequest(t *testing.T, f *e2eutil.PublicationFixture) {
	t.Helper()
	gates, err := e2eutil.ReadGateEvaluationsMCP(f.Env.MCP, f.Task)
	if err != nil || len(gates) != 1 || gates[0].GateName != "verification" || gates[0].Outcome != "rejected" ||
		len(gates[0].Violations) != 1 || gates[0].Violations[0].Type != "verification_policy_binding" {
		t.Fatalf("evaluations=%v err=%v", gates, err)
	}
	out, err := f.CLI("decisions", "list", "--view", "requests", "--project-id", f.Project, "--task-id", f.Task, "--state", "pending", "--output-format", "json")
	var page struct {
		Items []struct {
			ID       string `json:"escalation_id"`
			Run      string `json:"run_id"`
			Question string
			Options  []struct{ Key, Label, Effect string }
		}
	}
	if err != nil || json.Unmarshal(out, &page) != nil || len(page.Items) != 1 {
		t.Fatalf("requests=%s err=%v", out, err)
	}
	r := page.Items[0]
	obj := e2eutil.ToolObject(t, f.Env.MCP.CallTool("tasks", map[string]any{"action": "list_escalations", "task_id": f.Task}))
	raw, err := json.Marshal(obj)
	var inbox struct {
		Data []struct {
			ID, Question string
			Metadata     map[string]string
		}
	}
	if err != nil || json.Unmarshal(raw, &inbox) != nil || len(inbox.Data) != 1 || r.ID == "" || r.Run == "" || inbox.Data[0].ID != r.ID || inbox.Data[0].Question != r.Question {
		t.Fatalf("inbox=%s requests=%s", raw, out)
	}
	m := inbox.Data[0].Metadata
	t.Logf("requests=%s title=%q description=%q", out, m["decision_title"], m["decision_description"])
	const title = "Human review requested at verification"
	const failure = "cannot bind verification policy"
	if m["reason"] != "HUMAN_REVIEW_REQUESTED" || m["gate_name"] != "verification" ||
		m["decision_title"] != title || !strings.Contains(m["decision_description"], failure) {
		t.Fatalf("verification metadata=%v", m)
	}
	if !strings.Contains(r.Question, title) || !strings.Contains(r.Question, "verification_policy_binding") ||
		!strings.Contains(r.Question, failure) || strings.Contains(r.Question, "Surface the exact question") {
		t.Fatalf("verification question=%q", r.Question)
	}
	if len(r.Options) != 3 || r.Options[0].Label != "Address the reported issue" ||
		r.Options[0].Effect != "redirected" || r.Options[2].Key != "record" {
		t.Fatalf("verification options=%+v", r.Options)
	}
}
