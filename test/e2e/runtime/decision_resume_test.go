//go:build unix

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestDecisionResumeAdhoc(t *testing.T)         { decisionResume(t, "", false) }
func TestDecisionResumePool(t *testing.T)          { decisionResume(t, "pool", false) }
func TestDecisionResumeMissingBranch(t *testing.T) { decisionResume(t, "", true) }

func TestSessionQuestionDecisionRequest(t *testing.T) {
	dir := e2eutil.InitializedProject(t)
	home := t.TempDir()
	db := e2eutil.TestDB(t)
	bin := t.TempDir()
	if err := os.Symlink(e2eutil.HeadBinary(t, "ask"), filepath.Join(bin, "weft")); err != nil {
		t.Fatal(err)
	}
	pid := e2eutil.ExtractID(t, e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "session-question"))
	env := e2eutil.BuildTestEnv(home, db, "CLAUDE_CODE_SESSION_ID=owner-session", "PATH="+bin+":"+os.Getenv("PATH"))
	script := filepath.Join(e2eutil.FindRepoRoot(), "plugins/weft-sdlc/hooks/weft-ask.py")
	ask := func(action string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 13*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "python3", append([]string{"-I", script, action, pid}, args...)...)
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil || ctx.Err() != nil {
			t.Fatalf("weft-ask %s: %v: %s", action, err, out)
		}
		return string(out)
	}
	const question = "Wait for verification before shipping? I recommend waiting."
	out := ask("ask", question, "Wait", "Ship")
	fields := strings.Fields(out)
	if len(fields) < 2 || fields[0] != "Filed" {
		t.Fatalf("missing session question filing receipt: %s", out)
	}
	id := fields[1]
	raw := e2eutil.MustRunCLI(t, db, "decisions", "list", "--project-id", pid, "--view", "requests", "--output-format", "json")
	var page struct {
		Items []struct {
			RequestID string `json:"request_id"`
			Question  string `json:"question"`
			State     string `json:"state"`
			Options   []struct {
				Key   string `json:"key"`
				Label string `json:"label"`
			} `json:"options"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &page); err != nil || len(page.Items) != 1 {
		t.Fatalf("pending session decisions=%s err=%v", raw, err)
	}
	item := page.Items[0]
	if item.RequestID != id || item.State != "pending" || item.Question != question ||
		len(item.Options) != 3 || item.Options[0].Key != "choice_1" || item.Options[0].Label != "Wait" ||
		item.Options[1].Key != "choice_2" || item.Options[1].Label != "Ship" || item.Options[2].Key != "record" {
		t.Fatalf("session decision request=%+v", item)
	}
	e2eutil.MustRunCLI(t, db, "decisions", "answer", "--request-id", id, "--option", "choice_1",
		"--note", "Wait for the verification gate", "--decided-by", "human")
	answer := ask("check")
	for _, want := range []string{id, question, "choice_1", "Wait", "Wait for the verification gate", "knowledge_decision_id"} {
		if !strings.Contains(answer, want) {
			t.Fatalf("session check missing %q in %q", want, answer)
		}
	}
	if strings.Contains(ask("check"), id) {
		t.Fatal("session received the answered decision more than once")
	}
}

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
	f.Git("config", "user.useConfigOnly", "true")
	f.Git("config", "user.name", "Fixture")
	f.Git("config", "user.email", "fixture@example.invalid")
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
	root, err := filepath.EvalSymlinks(f.Env.Root)
	if err != nil {
		t.Fatal(err)
	}
	base := f.Git("rev-parse", "HEAD")
	target := createLandingTarget(t, f, base)
	if out, err := f.CLI("land", "auto-enqueue", "on", "--root", root); err != nil {
		t.Fatalf("enable auto-enqueue: %s %v", out, err)
	}
	out, err := f.CLI("tasks", "dispatch", f.Task, "--placement", "adhoc", "--executor", "claude", "--root", root)
	if err == nil || !strings.Contains(string(out), "outcome=escalated exit_code=3") {
		t.Fatalf("expected human escalation, got %s %v", out, err)
	}
	if f.Observed("turns") != "turn" || f.Git("rev-parse", f.Observed("branch")) != f.Observed("head") {
		t.Fatal("expected one engine turn with a retained delivery commit")
	}
	runID, _ := assertVerificationRequest(t, f)
	key := cliField(out, "enqueue_key")
	if key == "" || !strings.Contains(string(out), "enqueue=pending_review") {
		t.Fatalf("expected the escalated result to enqueue for landing, got %s", out)
	}
	head := f.Observed("head")
	original := f.Git("symbolic-ref", "--short", "HEAD")
	landArgs := []string{"land", "--root", root, "--from-ingress", key, "--repository", target,
		"--target-ref", "refs/heads/main", "--git-provider", "weft-local", "--verification-provider", "weft-local"}
	beforeTarget := fixtureGit(t, f, target, "rev-parse", "refs/heads/main")
	out, err = f.CLI(landArgs...)
	if err == nil || !strings.Contains(string(out), "missing-review-verdict") {
		t.Fatalf("expected landing without acceptance to be refused, got %s %v", out, err)
	}
	if got := fixtureGit(t, f, target, "rev-parse", "refs/heads/main"); got != beforeTarget {
		t.Fatalf("refused landing moved target from %s to %s", beforeTarget, got)
	}
	f.Git("checkout", "-q", "--detach", head)
	codeOut, codeErr := f.CLI("code", "review", "--task-id", f.Task, "--root", root,
		"--base-ref", base, "--guidance", "Review the complete retained result")
	var review struct {
		ID    string `json:"review_result_id"`
		Input string `json:"input_id"`
		Base  string `json:"base"`
		Head  string `json:"head"`
		State string `json:"status"`
	}
	if codeErr != nil || json.Unmarshal(codeOut, &review) != nil || review.ID == "" || review.Input == "" ||
		review.Base != base || review.Head != head || review.State != "approved" {
		t.Fatalf("code review=%s err=%v", codeOut, codeErr)
	}
	common := []string{"code", "attest_task", "--task-id", f.Task, "--static-review-id", review.ID,
		"--input-id", review.Input, "--run-id", runID, "--disposition", "approved",
		"--summary", "Reviewed the complete retained result", "--accept-review-stop"}
	agentArgs := append(append([]string{}, common...), "--reviewer-kind", "agent", "--model", "fixture-model", "--reviewer-id", "fixture-agent")
	agentOut, agentErr := f.CLI(agentArgs...)
	if agentErr == nil || !strings.Contains(string(agentOut)+" "+fmt.Sprint(agentErr), "human_acceptance_required") {
		t.Fatalf("expected an agent to be refused review-stop acceptance, got %s %v", agentOut, agentErr)
	}
	humanArgs := append(append([]string{}, common...), "--reviewer-kind", "human", "--reviewer-id", "independent-reader")
	humanOut, humanErr := f.CLI(humanArgs...)
	var accepted struct {
		ID       string `json:"review_result_id"`
		Reviewer string `json:"reviewer_id"`
		Kind     string `json:"reviewer_kind"`
	}
	if humanErr != nil || json.Unmarshal(humanOut, &accepted) != nil || accepted.ID == "" ||
		accepted.Reviewer != "independent-reader" || accepted.Kind != "human" {
		t.Fatalf("human acceptance=%s err=%v", humanOut, humanErr)
	}
	f.Git("checkout", "-q", original)
	out, err = f.CLI(append(landArgs, "--review-ref", accepted.ID)...)
	var report struct {
		Outcome string `json:"outcome"`
		Exit    int    `json:"exit_code"`
		Items   []struct {
			Key           string `json:"key"`
			State         string `json:"state"`
			AppliedCommit string `json:"applied_commit_oid"`
			Acceptance    *struct {
				ReviewRef string   `json:"review_ref"`
				Reviewer  string   `json:"reviewer_id"`
				Kind      string   `json:"reviewer_kind"`
				Waived    []string `json:"waived_gates"`
				Stop      struct {
					Reason string `json:"reason"`
					Gate   string `json:"requesting_gate"`
				} `json:"stop"`
			} `json:"acceptance"`
			Settlement *struct {
				Disposition string `json:"disposition"`
			} `json:"settlement"`
		} `json:"items"`
	}
	if err != nil || json.Unmarshal(out, &report) != nil || report.Outcome != "all-landed" || report.Exit != 0 ||
		len(report.Items) != 1 || report.Items[0].Key != key || report.Items[0].State != "landed" ||
		report.Items[0].AppliedCommit == "" || report.Items[0].Acceptance == nil {
		t.Fatalf("land report=%s err=%v", out, err)
	}
	a := report.Items[0].Acceptance
	if a.ReviewRef != accepted.ID || a.Reviewer != "independent-reader" || a.Kind != "human" ||
		a.Stop.Reason != "HUMAN_REVIEW_REQUESTED" || a.Stop.Gate != "verification" ||
		a.Waived == nil || len(a.Waived) != 0 {
		t.Fatalf("landed acceptance=%+v", a)
	}
	if report.Items[0].Settlement == nil || report.Items[0].Settlement.Disposition != "applied" {
		t.Fatalf("expected an applied settlement after human acceptance, got %+v", report.Items[0].Settlement)
	}
	if got := fixtureGit(t, f, target, "rev-parse", "refs/heads/main"); got != report.Items[0].AppliedCommit {
		t.Fatalf("target ref=%s, applied commit=%s", got, report.Items[0].AppliedCommit)
	}
	if got := fixtureGit(t, f, target, "show", "refs/heads/main:target-only"); got != "seed" {
		t.Fatalf("target-only content=%q", got)
	}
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

func assertVerificationRequest(t *testing.T, f *e2eutil.PublicationFixture) (string, string) {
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
	return r.Run, r.ID
}

func cliField(out []byte, name string) string {
	prefix := name + "="
	for _, field := range strings.Fields(string(out)) {
		if strings.HasPrefix(field, prefix) {
			return strings.Trim(strings.TrimPrefix(field, prefix), "\"',")
		}
	}
	return ""
}

func fixtureGit(t *testing.T, f *e2eutil.PublicationFixture, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(f.RealGit, append([]string{"-C", dir}, args...)...)
	cmd.Env = e2eutil.BuildTestEnv(f.Env.Home, f.Env.DBPath, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+filepath.Join(f.Env.Home, "absent-gitconfig"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func createLandingTarget(t *testing.T, f *e2eutil.PublicationFixture, base string) string {
	t.Helper()
	scratch := t.TempDir()
	target := filepath.Join(scratch, "target.git")
	work := filepath.Join(scratch, "target-work")
	fixtureGit(t, f, scratch, "init", "--bare", "-q", target)
	fixtureGit(t, f, scratch, "init", "-q", "-b", "main", work)
	fixtureGit(t, f, work, "fetch", "-q", f.Env.Root, "HEAD:refs/heads/base")
	fixtureGit(t, f, work, "checkout", "-q", "base")
	if got := fixtureGit(t, f, work, "rev-parse", "HEAD"); got != base {
		t.Fatalf("target base=%s, want %s", got, base)
	}
	if err := os.WriteFile(filepath.Join(work, "target-only"), []byte("seed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workflowPath := filepath.Join(work, ".weft", "process.yaml")
	wf, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatal(err)
	}
	wf = append(wf, []byte("\nverification: {commands: [[test, -s, answer.txt]]}\n")...)
	if err := os.WriteFile(workflowPath, wf, 0o600); err != nil { // #nosec G703 -- workflow beneath the test-owned temporary project.
		t.Fatal(err)
	}
	fixtureGit(t, f, work, "add", "target-only", ".weft/process.yaml")
	fixtureGit(t, f, work, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
		"-c", "commit.gpgsign=false", "commit", "-qm", "target seed")
	fixtureGit(t, f, work, "push", "-q", target, "HEAD:refs/heads/main")
	canonical, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}
