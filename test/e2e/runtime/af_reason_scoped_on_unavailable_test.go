package runtime

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestAFReasonScopedBundledOnly(t *testing.T) { runAFReasonScoped(t, false) }

func TestAFReasonScopedDeclaredUnreachable(t *testing.T) { runAFReasonScoped(t, true) }

// Only work generation is stubbed. Dispatch, inventory, transport and persistence
// use production paths. SQL is read-only observation of the two durable stores.
func runAFReasonScoped(t *testing.T, declared bool) {
	t.Helper()
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	seedAFVerificationWorkspace(t, env)
	if declared {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := listener.Addr().String()
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(env.Root, ".weft", "plugins", "deadjudge")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"name":"deadjudge","version":"0.1.0","transport":"http","endpoint":"http://%s","components":{"review":{"enabled":true,"handles_gate_types":["code_review","design_review"],
		"config":{"review_kind_by_type":{"code_review":["change"],"design_review":["change"]}}}}}`, address)
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
	}
	project := env.CreateProject(t, "AF reason scoped")
	for _, name := range []string{"process.yaml", "workflows/default.yaml"} {
		if _, err := os.Stat(filepath.Join(env.Root, ".weft", name)); !os.IsNotExist(err) {
			t.Fatalf("unexpected workflow file %s: %v", name, err)
		}
	}
	e2eutil.ToolObject(t, env.MCP.CallTool("projects", map[string]any{"action": "update", "project_id": project, "process_name": "software-engineering"}))
	task := env.CreateTask(t, project, "reason scoped review", "LOCAL_WORKER_SUCCESS")
	// The stock workflow's codex stages run in native sessions, which need a
	// resolved model (ADR 0022 section 4); enqueue refuses one without it.
	env.EnqueueTaskModel(t, task, "codex", "gpt-5")
	var raw []byte
	if err := env.DB.QueryRow("SELECT task_spec FROM task_queue WHERE task_id=?", task).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Workflow struct {
			ProcessName string `json:"process_name"`
			ProcessYAML string `json:"process_yaml"`
		} `json:"workflow"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	shipped, err := os.ReadFile(filepath.Join(e2eutil.FindRepoRoot(), "internal/plugin/bundled/staged/weft-local/workflows/software-engineering.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if payload.Workflow.ProcessName != "software-engineering" || payload.Workflow.ProcessYAML != string(shipped) {
		t.Fatal("dispatch did not use shipped stock workflow")
	}
	wantClass, wantReason, wantPolicy := "unresolved", "provider_unavailable", "pass"
	if declared {
		wantClass, wantReason, wantPolicy = "unavailable", "transport_failure", "escalate"
		env.StartWorker(t)
		terminal := env.WaitForTask(t, task, func(task e2eutil.DBTask) bool { return task.Status == "completed" || task.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
		if terminal.Status != "escalated" {
			t.Errorf("code_review: task %s, want escalated (declared=%v)", terminal.Status, declared)
		}
	} else {
		stderr, stop := env.StartWorkerForRetention(t)
		// Complete used to discard the unstored tmpdir module. Delivery needs the generic artifact store handler follow-up.
		e2eutil.AssertTmpdirRunRetained(t, env.DB, env.Root, task, stderr, stop, "go.mod", "answer.go", "answer_test.go")
	}
	records, err := e2eutil.ReadGateEvaluationsMCP(env.MCP, task)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var review executor.GateEvaluationRecord
	for _, entry := range records {
		r := entry.GateEvaluationRecord
		notes := fmt.Sprintf("%+v", entry)
		seen[r.GateName] = true
		t.Logf("task_progress.notes=%s", notes)
		if r.SchemaVersion != 1 || r.EvaluationID == "" {
			t.Errorf("invalid audit identity: %s", notes)
		}
		switch r.GateName {
		case "verification", "acceptance_check":
			if r.Outcome != "passed" || !r.Passed || r.PolicyAction != "none" || r.UnavailabilityClass != "" {
				t.Errorf("expected passed gate verdict: %s", notes)
			}
			if r.EvaluatedPass == nil || *r.EvaluatedPass != (r.GateName == "verification") {
				t.Errorf("expected evidence from verification only: %s", notes)
			}
		case "code_review":
			review = r
			if r.Outcome != "unavailable" || r.Passed || r.PolicyAction != wantPolicy || r.UnavailableReason != wantReason || string(r.UnavailabilityClass) != wantClass {
				t.Errorf("code_review: want unavailable/%s/%s/%s: %s", wantReason, wantClass, wantPolicy, notes)
			}
		default:
			t.Errorf("unexpected gate %s", r.GateName)
		}
	}
	for _, name := range []string{"verification", "acceptance_check", "code_review"} {
		if !seen[name] {
			t.Errorf("missing %s audit", name)
		}
	}
	assertAFVerificationWorkspace(t, env)
	if t.Failed() {
		return
	}
	if !declared {
		return
	}
	if !strings.Contains(review.Diagnostic, "connection refused") {
		t.Fatalf("code_review did not hit dead transport: %+v", review)
	}
	esc := e2eutil.OpenCapstoneDB(t, filepath.Join(env.Root, ".weft", "daemon.db"))
	var metadata string
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = esc.QueryRow("SELECT metadata_json FROM "+e2eutil.EscalationHistoryTable+" WHERE task_id=?", task).Scan(&metadata)
		if err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(metadata), &fields); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"gate_name": "code_review", "unavailability_class": wantClass, "unavailable_reason": wantReason, "policy_action": wantPolicy, "evaluation_id": review.EvaluationID} {
		if fields[key] != want {
			t.Errorf("code_review escalation %s=%v want %s", key, fields[key], want)
		}
	}
	t.Logf("escalation metadata=%s", metadata)
}
