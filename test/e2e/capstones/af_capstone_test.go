package capstones

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestAFCapstone proves the local assembled host/bundled-plugin contracts in
// ADRs 0008–0012 through public dispatch, worker, gate and redispatch surfaces.
// Work generation and review responses are fixtures. This does not establish
// cloud durability or design_review reachability on the todo path. Arm D pins
// workflow selection under --force on the pool path.
func TestAFCapstone(t *testing.T) {
	repo := e2eutil.FindRepoRoot()
	binary := os.Getenv("WEFT_CAPSTONE_BINARY")
	if binary == "" {
		binary = filepath.Join(t.TempDir(), "weft")
		if err := e2ehost.BuildBinary(t.Context(), repo, binary, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !filepath.IsAbs(binary) {
		t.Fatalf("binary resolution: expected absolute WEFT_CAPSTONE_BINARY, got %q", binary)
	}
	attribution := exec.Command("go", "version", "-m", binary) // #nosec G702 -- inspect test-built or developer-selected harness binary.
	out, err := attribution.CombinedOutput()
	t.Logf("binary attribution: resolved path=%s; %s => %v\n%s", binary, attribution.String(), err, out)
	if err != nil {
		t.Fatalf("binary attribution: %v: %s", err, out)
	}
	t.Run("A bundled catalog routing and absent policy", func(t *testing.T) {
		t.Run("stock", func(t *testing.T) { afCapstoneStock(t, binary, false) })
		t.Run("unserved binding escalates", func(t *testing.T) {
			f := newAFCapstoneFixture(t, binary, false)
			aeCapstoneProcess(t, f.root, afCapstoneAvailability("unserved_gate"))
			f.dispatch(t)
			aeCapstoneStartWorker(t, binary, f.root, f.env)
			f.terminal(t, "escalated")
			records := f.audits(t)
			if len(records) != 1 {
				t.Fatalf("want one unserved_gate audit, got %d", len(records))
			}
			afCapstoneUnavailable(t, records[0], "unserved_gate", "escalate", "unresolved", "provider_unavailable")
			f.unavailableEscalation(t, records[0])
		})
	})
	t.Run("A2 reason scoped availability", func(t *testing.T) {
		t.Run("a unresolved permits policy pass", func(t *testing.T) { afCapstoneStock(t, binary, false) })
		t.Run("b declared dead provider escalates", func(t *testing.T) { afCapstoneStock(t, binary, true) })
	})
	t.Run("B review owner ranking and refusal", func(t *testing.T) { afCapstoneRanking(t, binary, repo) })
	t.Run("C tier-1 dispatch preserves bytes and evaluates", func(t *testing.T) {
		f := newAFCapstoneFixture(t, binary, false)
		body := afCapstoneAvailability("llm_review")
		aeCapstoneProcess(t, f.root, body)
		// Probe before enqueue so queue conflict cannot masquerade as name collision.
		r := aeCapstoneRun(t, binary, f.root, "workflow collision", 1, f.env, "tasks", "dispatch", f.task, "--executor", "codex", "--workflow", "default")
		r.contains(t, r.stdout+r.stderr, `requested process "default" conflicts with active workflow file`, filepath.Join(f.root, ".weft/process.yaml"), `process "availability"`, "omit --workflow")
		f.dispatch(t)
		lease := f.lease(t)
		if lease.Workflow == nil {
			t.Fatal("task_queue.task_spec.workflow absent")
		}
		file, err := os.ReadFile(filepath.Join(f.root, ".weft/process.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal([]byte(lease.Workflow.ProcessYAML), file) {
			t.Fatalf("workflow bytes changed: lease=%x file=%x", []byte(lease.Workflow.ProcessYAML), file)
		}
		if lease.Workflow.ProcessName != "availability" {
			t.Fatalf("process_name=%q, want availability", lease.Workflow.ProcessName)
		}
		aeCapstoneStartWorker(t, binary, f.root, f.env)
		f.terminal(t, "escalated")
		records := f.audits(t)
		if len(records) != 1 {
			t.Fatalf("want exactly one llm_review evaluation, got %d", len(records))
		}
		afCapstoneUnavailable(t, records[0], "llm_review", "escalate", "unresolved", "provider_unavailable")
		f.unavailableEscalation(t, records[0])
	})
	t.Run("D force retains the project workflow", func(t *testing.T) {
		f := newAFCapstoneFixture(t, binary, true)
		f.dispatch(t, "--force", "--model", "gpt-5")
		lease := f.lease(t)
		if lease.Workflow == nil || lease.Workflow.ProcessName != "software-engineering" || lease.Workflow.ProcessYAML == "" {
			t.Fatalf("forced dispatch lost the project workflow: %+v", lease.Workflow)
		}
	})
	t.Run("E budget escalation preserves distinct redispatch workspaces", func(t *testing.T) { afCapstoneResume(t, binary) })
}

func afCapstoneStock(t *testing.T, binary string, declared bool) {
	t.Helper()
	f := newAFCapstoneFixture(t, binary, true)
	if declared {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := listener.Addr().String()
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"name":"deadjudge","version":"0.1.0","transport":"http","endpoint":"http://%s","components":{"review":{"enabled":true,"handles_gate_types":["code_review","design_review"],
		"config":{"review_kind_by_type":{"code_review":["change"],"design_review":["change"]}}}}}`, address)
		aeCapstoneFixture(t, filepath.Join(f.root, ".weft/plugins/deadjudge/plugin.yaml"), manifest, 0600)
	}
	// The stock workflow's codex stages run in native sessions, which need a
	// resolved model (ADR 0022 section 4); dispatch refuses one without it.
	f.dispatch(t, "--model", "gpt-5")
	lease := f.lease(t)
	if lease.Workflow == nil || lease.Workflow.ProcessName != "software-engineering" {
		t.Fatalf("stock workflow absent: %+v", lease.Workflow)
	}
	policy, class, reason := "pass", "unresolved", "provider_unavailable"
	if declared {
		policy, class, reason = "escalate", "unavailable", "transport_failure"
		aeCapstoneStartWorker(t, binary, f.root, f.env)
		f.terminal(t, "escalated")
	} else {
		db := e2eutil.OpenCapstoneDB(t, filepath.Join(f.root, ".weft/sdlc.db"))
		stderr, stop := e2eutil.AFStartWorkerWithBinary(t, binary, f.root, append(f.env, "TMPDIR="+t.TempDir(), "WEFT_LOG_LEVEL=INFO"))
		// Complete used to discard the unstored tmpdir module. Delivery needs the generic artifact store handler follow-up.
		e2eutil.AssertTmpdirRunRetained(t, db, f.root, f.task, stderr, stop, "go.mod", "answer.go", "answer_test.go")
	}
	records := f.audits(t)
	if len(records) != 3 {
		t.Errorf("want three stock evaluations, got %d", len(records))
	}
	seen := map[string]int{}
	var review executor.GateEvaluationRecord
	for _, r := range records {
		seen[r.GateName]++
		switch r.GateName {
		case "verification", "acceptance_check":
			if r.Outcome != "passed" || !r.Passed || r.PolicyAction != "none" || r.UnavailableReason != "" || r.UnavailabilityClass != "" {
				t.Errorf("expected passed/none verdict: %+v", r)
			}
			if r.EvaluatedPass == nil || *r.EvaluatedPass != (r.GateName == "verification") {
				t.Errorf("expected evidence from verification only: %+v", r)
			}
			if r.GateName == "verification" && (len(r.Violations) != 1 || r.Violations[0].Type != "standalone_check_verdict" || r.Violations[0].Severity != "INFO" || r.Violations[0].Description != "standalone check verdict, not evidence of work") {
				t.Errorf("verification findings: %+v", r.Violations)
			}
			if r.GateName == "acceptance_check" && (len(r.Violations) != 2 || r.Violations[0].Severity != "INFO" || !strings.Contains(r.Violations[0].Description, "not a git repository") || r.Violations[1].Type != "standalone_check_verdict" || r.Violations[1].Severity != "INFO" || r.Violations[1].Description != "standalone check verdict, not evidence of work") {
				t.Errorf("missing non-git acceptance evidence: %+v", r)
			}
		case "code_review":
			review = r
			afCapstoneUnavailable(t, r, "code_review", policy, class, reason)
		default:
			t.Errorf("unexpected gate: %+v", r)
		}
	}
	for _, name := range []string{"verification", "acceptance_check", "code_review"} {
		if seen[name] != 1 {
			t.Errorf("want exactly one %s evaluation, got %d", name, seen[name])
		}
	}
	if !declared {
		f.noEscalations(t)
		return
	}
	if review.EvaluationID == "" {
		t.Fatalf("missing code_review evaluation identity; observed gate names/counts=%v", seen)
	}
	f.unavailableEscalation(t, review)
}

func afCapstoneRanking(t *testing.T, binary, repo string) {
	t.Helper()
	provider := filepath.Join(t.TempDir(), "provider")
	build := exec.Command("go", "build", "-o", provider, "./testdata/gate-provider") // #nosec G702 -- fixed fixture source and temporary output.
	build.Dir = filepath.Join(repo, "test/e2e")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build provider: %v %s", err, out)
	}
	for _, typed := range []bool{true, false} {
		name := "zero types refuses"
		if typed {
			name = "typed owner wins"
		}
		t.Run(name, func(t *testing.T) {
			root := aeCapstoneRoot(t)
			names := []string{"aaa-review-empty"}
			if typed {
				names = append(names, "bbb-review-typed")
			}
			for _, name := range names {
				review := map[string]any{"enabled": true}
				if name == "bbb-review-typed" {
					review["handles_gate_types"] = []string{"code_review", "design_review"}
					review["config"] = map[string]any{"review_kind_by_type": map[string][]string{
						"code_review": {"change"}, "design_review": {"change"},
					}}
				}
				data, err := json.Marshal(map[string]any{"name": name, "version": "0.1.0", "transport": "stdio", "binary": provider, "components": map[string]any{"review": review}})
				if err != nil {
					t.Fatal(err)
				}
				aeCapstoneFixture(t, filepath.Join(root, ".weft/plugins", name, "plugin.yaml"), string(data), 0600)
			}
			env := append(aeCapstoneEnv(root, "/usr/bin:/bin"), "WEFT_PLUGIN_ENV_MODE=enforce", "WEFT_GATE_SCRIPT_ROOT="+root)
			code := 5
			if typed {
				code = 0
			}
			r := aeCapstoneRun(t, binary, root, name, code, env, "gate", "run", "code_review", "--evidence", `{"project_data":{},"review_kind":"change"}`)
			e := r.object(t)
			t.Logf("gate envelope=%s; task/queue/audit rows=not applicable (lease-less)", r.stdout)
			if typed {
				r.fields(t, e, map[string]any{"code": "GATE_PASSED", "surface": "review", "provider": "bbb-review-typed", "passed": true})
				return
			}
			r.fields(t, e, map[string]any{"status": "error", "code": "PLUGIN_UNAVAILABLE", "passed": nil, "result": nil})
			body, ok := e["error"].(map[string]any)
			if !ok || len(body) != 3 || body["code"] != e["code"] {
				t.Fatalf("unexpected canonical error: %s", r.stdout)
			}
			details, ok := body["details"].(map[string]any)
			if !ok {
				t.Fatalf("missing error.details: %s", r.stdout)
			}
			if next, ok := details["next_action"].(string); !ok || next == "" {
				t.Fatalf("missing next_action: %s", r.stdout)
			}
			r.fields(t, details, map[string]any{"reason": "startup_failure"})
			message, ok := body["message"].(string)
			if !ok {
				t.Fatalf("missing error.message: %s", r.stdout)
			}
			r.contains(t, message, "aaa-review-empty", "handles_gate_types")
		})
	}
}

func afCapstoneResume(t *testing.T, binary string) {
	t.Helper()
	f := newAFCapstoneFixture(t, binary, true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e2eutil.WriteReviewGateVerdict(w, r, false)
	}))
	defer srv.Close()
	manifest := fmt.Sprintf(`{"name":"deadjudge","version":"0.1.0","transport":"http","endpoint":%q,"components":{"review":{"enabled":true,"handles_gate_types":["verification","acceptance_check","code_review","design_review","llm_review"],
		"config":{"review_kind_by_type":{"verification":[],"acceptance_check":[],"code_review":["change"],"design_review":["change"],"llm_review":["change"]}}}}}`, srv.URL)
	aeCapstoneFixture(t, filepath.Join(f.root, ".weft/plugins/deadjudge/plugin.yaml"), manifest, 0600)
	// The stock workflow's codex stages run in native sessions, which need a
	// resolved model (ADR 0022 section 4); dispatch refuses one without it.
	f.dispatch(t, "--model", "gpt-5")
	lease := f.lease(t)
	if lease.Contract.RevisionBudget != 10 {
		t.Fatalf("default revision budget=%d, want 10", lease.Contract.RevisionBudget)
	}
	stderrPath, stopWorker := e2eutil.AFStartWorkerWithBinary(t, binary, f.root, f.env)
	t.Cleanup(func() { e2eutil.AFLogWorkerStderr(t, stderrPath) })
	f.terminal(t, "escalated")
	daemonDB := filepath.Join(f.root, ".weft/daemon.db")
	first := e2eutil.AFWaitEscalations(t, daemonDB, f.task, 1)[0]
	const attempts = 11
	e2eutil.AFLogBudgetEscalation(t, first, attempts)
	e2eutil.AFPreservedWorkspace(t, first.Path)
	records := f.audits(t)
	if len(records) != attempts {
		t.Fatalf("first run gate_evaluation rows=%d, want %d", len(records), attempts)
	}
	for _, record := range records {
		if record.GateName != "verification" || record.Outcome != "rejected" || record.Passed {
			t.Errorf("expected verification rejected/Passed=false: %+v", record)
		}
	}
	// This fresh session is now incidental rather than required: a session that
	// started before daemon.db existed can redispatch in the SAME session, pinned
	// by TestAJDaemonDBCreatedAfterMCPStartStillRedispatches. E asserts
	// resumed-audit DURABILITY, not just filesystem preservation: the
	// worker that leases a reopened task ADOPTS its claim, so the owner that
	// writes is the owner on record. Before that fix redispatch re-claimed as the
	// executor while the worker recorded as its worker ID, and
	// plugins/weft-local/internal/service/tasks_gate_evaluation.go rejected every
	// resumed audit write (zero rows) while the run still completed.
	mcp := e2eutil.StartMCPWithBinary(t, binary, filepath.Join(f.root, ".weft/sdlc.db"), f.root, f.env...)
	raw := mcp.CallTool("daemon", map[string]any{"action": "redispatch", "task_id": f.task, "model": "gpt-5", "executor": "codex"})
	t.Logf("redispatch envelope=%s", raw)
	if status := e2eutil.ToolObject(t, raw)["status"]; status != "redispatched" {
		t.Fatalf("redispatch status=%v", status)
	}
	second := e2eutil.AFWaitEscalations(t, daemonDB, f.task, 2)[1]
	e2eutil.AFLogBudgetEscalation(t, second, attempts)
	f.terminal(t, "escalated")
	stopWorker() // RunWorkflow's deferred cleanup must have executed before checking.
	// The resumed run's audit must be recorded in full — this is the regression
	// boundary for the redispatch claim-identity contract. The assertion was
	// deliberately absent while the defect was open; the count was logged only.
	// audits() returns every row for the task, so the resumed run is a DELTA: the
	// fixed tree records `attempts` more (attempt numbers restart at 1).
	resumed := f.audits(t)
	if len(resumed) != len(records)+attempts {
		t.Fatalf("after redispatch gate_evaluation rows=%d, want %d (first run %d + resumed %d)", len(resumed), len(records)+attempts, len(records), attempts)
	}
	for _, record := range resumed[len(records):] {
		if record.GateName != "verification" || record.Outcome != "rejected" || record.Passed {
			t.Errorf("expected resumed verification rejected/Passed=false: %+v", record)
		}
	}
	t.Logf("after redispatch gate_evaluation rows=%d (first run %d + resumed %d)", len(resumed), len(records), len(resumed)-len(records))
	e2eutil.AFPreservedWorkspace(t, second.Path)
	if first.Path == second.Path || !e2eutil.AFWorkspaceExists(t, first.Path) {
		t.Fatalf("redispatch workspace contract: first=%s exists=%v second=%s", first.Path, e2eutil.AFWorkspaceExists(t, first.Path), second.Path)
	}
	t.Logf("preserved workspaces: first=%s second=%s both_exist=true distinct=true", first.Path, second.Path)
}
