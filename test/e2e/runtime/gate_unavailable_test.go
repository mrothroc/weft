package runtime

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// Only work generation is stubbed (the shared fake codex). Gate routing,
// HTTP transport, worker protocol and both SQLite stores are production code.
func TestGateUnavailableAbsentDefaultE2E(t *testing.T) { runGatePolicyE2E(t, "", false) }

func TestGateUnavailableOtherArmsE2E(t *testing.T) {
	for _, policy := range []string{"fail", "pass"} {
		t.Run(policy, func(t *testing.T) { runGatePolicyE2E(t, policy, false) })
	}
	t.Run("negative", func(t *testing.T) { runGatePolicyE2E(t, "", true) })
}

func runGatePolicyE2E(t *testing.T, policy string, negative bool) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if negative {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			e2eutil.WriteReviewGateVerdict(w, r, false)
		}))
		defer srv.Close()
		address = strings.TrimPrefix(srv.URL, "http://")
	}
	dir := filepath.Join(env.Root, ".weft", "plugins", "deadjudge")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"name":"deadjudge","version":"0.1.0","transport":"http","endpoint":"http://%s","components":{"review":{"enabled":true,"handles_gate_types":["llm_review"],
		"config":{"review_kind_by_type":{"llm_review":["change"]}}}}}`, address)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	project := env.CreateProject(t, "unavailable")
	task := env.CreateTask(t, project, "dead evaluator", "LOCAL_WORKER_SUCCESS")
	// on_unavailable is absent by default and appended for the explicit policy arms.
	workflow := `
process: {name: availability}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: in_progress}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
 - {from: checked, to: [in_progress]}
 - {from: in_progress, to: [checked]}
gate_bindings:
 - transition: {from: working, to: checked}
   gate: llm_review
`
	if policy != "" {
		workflow += "   on_unavailable: " + policy + "\n"
	}
	if policy == "pass" {
		workflow = e2eutil.GatePolicyWorkflowWithVerification(t, env.Root, workflow)
	} else {
		workflow += "gates:\n  llm_review: {}\n"
	}
	if err := os.WriteFile(filepath.Join(env.Root, ".weft", "process.yaml"), []byte(workflow), 0600); err != nil {
		t.Fatal(err)
	}
	env.EnqueueTask(t, task, "codex")

	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		records, err := e2eutil.ReadGateEvaluationsMCP(env.MCP, task)
		if err != nil {
			t.Logf("audit read: %v", err)
		} else {
			t.Logf("durable gate audit row count=%d", len(records))
			for _, record := range records {
				t.Logf("gate evaluation=%+v", record)
			}
		}
		if _, err := os.Stat(filepath.Join(env.Root, ".weft", "daemon.db")); err != nil {
			t.Logf("escalation store: %v", err)
		}
	})
	wantStatus := "escalated"
	if policy == "fail" {
		wantStatus = "blocked"
	}
	if policy == "pass" {
		stderr, stop := env.StartWorkerForRetention(t)
		// Complete used to discard the unstored tmpdir output. Delivery needs the generic artifact store handler follow-up.
		e2eutil.AssertTmpdirRunRetained(t, env.DB, env.Root, task, stderr, stop, "policy-output.txt", ".weft/process.yaml")
	} else {
		env.StartWorker(t)
		env.WaitForTask(t, task, func(task e2eutil.DBTask) bool { return task.Status == wantStatus }, 10*time.Second)
	}
	// Reopen stores: evidence must survive the writer connection.
	db := e2eutil.OpenCapstoneDB(t, env.DBPath)
	records, err := e2eutil.ReadGateEvaluationsMCP(env.MCP, task)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) == 0 {
		t.Fatal("missing gate evaluation")
	}
	audit := records[len(records)-1]
	if policy == "pass" {
		if len(records) != 2 {
			t.Fatalf("expected review and verification audit rows, got %+v", records)
		}
		audit = records[0]
		verification := records[1]
		if verification.GateName != "verification" || verification.Outcome != "passed" || !verification.Passed || verification.EvaluatedPass == nil || !*verification.EvaluatedPass {
			t.Fatalf("expected an evaluated verification pass after review: %+v", verification)
		}
	}
	notes := fmt.Sprintf("%+v", audit)
	wantOutcome, wantPolicy, wantReason := "unavailable", policy, "transport_failure"
	if wantPolicy == "" {
		wantPolicy = "escalate"
	}
	if negative {
		wantOutcome, wantPolicy, wantReason = "rejected", "none", ""
	}
	if audit.GateName != "llm_review" || audit.SchemaVersion != 1 || audit.EvaluationID == "" || audit.Outcome != wantOutcome || audit.PolicyAction != wantPolicy || audit.UnavailableReason != wantReason || audit.Passed {
		t.Fatalf("audit %s", notes)
	}
	if !negative && !strings.Contains(audit.Diagnostic, "connection refused") {
		t.Fatalf("not a real refused connection: %s", notes)
	}
	t.Logf("task_status=%s task_progress.notes=%s", env.GetTask(t, task).Status, notes)
	if policy == "pass" {
		return
	}
	daemonDB := filepath.Join(env.Root, ".weft", "daemon.db")
	if policy == "fail" {
		var queueStatus string
		deadline := time.Now().Add(5 * time.Second)
		for {
			err = db.QueryRow("SELECT status FROM task_queue WHERE task_id=?", task).Scan(&queueStatus)
			if err != nil {
				t.Fatal(err)
			}
			if queueStatus == "failed" || queueStatus == "completed" || time.Now().After(deadline) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if queueStatus != "failed" {
			t.Fatalf("queue=%s", queueStatus)
		}
		t.Logf("queue_status=%s", queueStatus)
		if _, err := os.Stat(daemonDB); err == nil {
			n, countErr := e2eutil.AFEscalationCount(daemonDB, task)
			if countErr != nil {
				t.Fatal(countErr)
			}
			if n != 0 {
				t.Fatalf("unexpected escalations=%d", n)
			}
		}
		t.Log("escalation_row=none")
		return
	}
	// The escalation row is this step's terminal artifact, so wait for it through
	// the read-only opener rather than creating the file the plugin is about to
	// create; a store that does not exist yet reads as "no escalation yet".
	e2eutil.AFWaitEscalationsWithin(t, daemonDB, task, 1, 5*time.Second)
	esc := e2eutil.OpenCapstoneDB(t, daemonDB)
	var question, metadata string
	if err := esc.QueryRow("SELECT question,metadata_json FROM "+e2eutil.EscalationHistoryTable+" WHERE task_id=?", task).Scan(&question, &metadata); err != nil {
		t.Fatal(err)
	}
	if !negative && (!strings.Contains(question, "transport_failure") || !strings.Contains(metadata, "GATE_UNAVAILABLE")) {
		t.Fatalf("%s %s", question, metadata)
	}
	t.Logf("question=%s\nmetadata_json=%s\ntask_progress.notes=%s", question, metadata, notes)
}
