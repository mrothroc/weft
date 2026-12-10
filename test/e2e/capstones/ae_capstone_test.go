package capstones

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
	_ "modernc.org/sqlite"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestAECapstone drives the ASSEMBLED binary through the CLI in the voice of a
// NON-SDLC author starting from a blank workflow file and no SDLC task. See
// docs/adr/0004-gate-configuration-contract.md (ADR 0004). This establishes only
// the weft OSS host + bundled weft-local contract, not a third-party plugin's
// gate inventory or the reporter's specific two-gate pipeline: the four blocking
// surfaces no longer block. The final worker-policy fixture creates an SDLC task
// solely to observe routing, durable gate audit and escalation envelopes.
func TestAECapstone(t *testing.T) {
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
	attribution := exec.Command("go", "version", "-m", binary) // #nosec G702 -- inspect the developer-selected harness binary or test-built executable.
	out, err := attribution.CombinedOutput()
	t.Logf("binary attribution: resolved path=%s; %s => %v\n%s", binary, attribution.String(), err, out)
	if err != nil {
		t.Fatalf("binary attribution: %v: %s", err, out)
	}
	for _, pass := range []string{"pass1", "pass2"} {
		t.Run(pass, func(t *testing.T) {
			t.Run("01 orphan control", func(t *testing.T) {
				root := aeCapstoneRoot(t)
				aeCapstoneProcess(t, root, aeCapstoneWorkflow("script_runner", "", "orphaned"))
				r := aeCapstoneRun(t, binary, root, "01 orphan control", 1, nil, "workflow", "show")
				r.equal(t, r.stdout, "", "stdout")
				r.contains(t, r.stderr, `validation failed: orphan state "orphaned" is not reachable from initial state "collected"`)
			})
			// AE-6305 is observed at 02 (refusal) and 03 (explicit warning).
			t.Run("02 refuse unresolvable binding", func(t *testing.T) {
				root := aeCapstoneRoot(t)
				aeCapstoneRefusal(t, binary, root)
			})
			t.Run("03 opt out deliberately", func(t *testing.T) {
				root := aeCapstoneRoot(t)
				body := aeCapstoneWorkflow("triage_score", "scoring provider not installed yet", "")
				aeCapstoneProcess(t, root, body)
				r := aeCapstoneRun(t, binary, root, "03 opt out deliberately", 0, nil, "workflow", "show")
				r.equal(t, r.stdout, body, "stdout")
				r.contains(t, r.stderr, `WARNING: gate resolution was not verified for gate "triage_score" on "collected" -> "checked"; allow_unresolved reason: "scoring provider not installed yet"`, aeCapstoneInventory)
			})
			t.Run("04 bind a real gate", func(t *testing.T) {
				root := aeCapstoneRoot(t)
				body := aeCapstoneWorkflow("script_runner", "", "")
				aeCapstoneProcess(t, root, body)
				r := aeCapstoneRun(t, binary, root, "04 bind a real gate", 0, nil, "workflow", "show")
				r.equal(t, r.stdout, body, "stdout")
				r.equal(t, r.stderr, "", "stderr")
			})
			// AE-5888 is observed at 05 (loader parity), 06 (copyable example),
			// and 07 (served catalogs and the taught snippet agree with validation).
			t.Run("05 tier-1 declarative body refused", func(t *testing.T) {
				root := aeCapstoneRoot(t)
				body := strings.Replace(aeCapstoneWorkflow("script_runner", "", ""), "script_runner: {}", "script_runner: {deterministic: [x]}", 1)
				aeCapstoneProcess(t, root, body)
				r := aeCapstoneRun(t, binary, root, "05 tier-1 declarative body refused", 1, nil, "workflow", "show")
				r.equal(t, r.stdout, "", "stdout")
				r.contains(t, r.stderr, `gate "script_runner" contains unsupported declarative configuration (deterministic)`, `declare it as "script_runner: {}"`)
			})
			t.Run("06 shipped example verbatim", func(t *testing.T) {
				root := aeCapstoneRoot(t)
				data, err := os.ReadFile(filepath.Join(repo, "examples/weft-example/workflows/example.yaml"))
				if err != nil {
					t.Fatal(err)
				}
				var example aeCapstoneGateSnippet
				if err := yaml.Unmarshal(data, &example); err != nil {
					t.Fatal(err)
				}
				body, ok := example.Gates["validate_input"]
				if !ok || body == nil || len(body) != 0 || len(example.Gates) != 1 {
					t.Fatalf("example must declare only validate_input: {}, got %#v", example.Gates)
				}
				if len(example.Bindings) != 1 || example.Bindings[0].Gate != "validate_input" || strings.TrimSpace(example.Bindings[0].AllowUnresolved) == "" {
					t.Fatalf("example must explicitly waive validate_input: %#v", example.Bindings)
				}
				t.Logf("AC3/AC7: the example binds an invented gate by design; its manifest ships no binary implementation and no gates component, so step 08 uses the catalog gate script_runner instead")
				aeCapstoneProcess(t, root, string(data))
				r := aeCapstoneRun(t, binary, root, "06 shipped example verbatim", 0, nil, "workflow", "show")
				r.equal(t, r.stdout, string(data), "stdout")
				prefix := `WARNING: gate resolution was not verified for gate "validate_input" on "queued" -> "processing"`
				count := 0
				for _, line := range strings.Split(r.stderr, "\n") {
					if strings.HasPrefix(line, prefix) {
						count++
						r.contains(t, line, example.Bindings[0].AllowUnresolved)
					}
				}
				if count != 1 {
					t.Fatalf("%s: expected exactly 1 example WARNING line, got %d; stderr=%q", r.label, count, r.stderr)
				}
			})
			t.Run("07 docs teach the validator's contract", func(t *testing.T) {
				root := aeCapstoneRoot(t)
				overview := aeCapstoneRun(t, binary, root, "07 overview", 0, nil, "docs", "get", "--topic", "platform-overview")
				region := aeCapstoneRegion(t, overview, "runtime-gates-overview")
				authoring := aeCapstoneRun(t, binary, root, "07 authoring", 0, nil, "docs", "get", "--topic", "gate-authoring")
				authorRegion := aeCapstoneRegion(t, authoring, "runtime-gates-doc")
				refusal := aeCapstoneRefusal(t, binary, root)
				match := regexp.MustCompile(`available gates: ([a-z_]+(?:, [a-z_]+)*)`).FindStringSubmatch(refusal.stderr)
				if len(match) != 2 {
					t.Fatalf("07 inventory absent from validator stderr: %q", refusal.stderr)
				}
				names := strings.Split(match[1], ", ")
				slices.Sort(names)
				aeCapstoneCatalog(t, overview, region, names)
				aeCapstoneCatalog(t, authoring, authorRegion, names)
				blocks := regexp.MustCompile("(?s)```yaml\\n(.*?)\\n```").FindAllStringSubmatch(region, -1)
				if len(blocks) != 1 {
					t.Fatalf("07 overview: expected 1 fenced yaml snippet, got %d", len(blocks))
				}
				var snippet aeCapstoneGateSnippet
				if err := yaml.Unmarshal([]byte(blocks[0][1]), &snippet); err != nil {
					t.Fatal(err)
				}
				if _, ok := snippet.Gates["verification"]; !ok || len(snippet.Bindings) != 1 || snippet.Bindings[0].Gate != "verification" || snippet.Bindings[0].Transition.From != "running" || snippet.Bindings[0].Transition.To != "completed" {
					t.Fatalf("07 unexpected taught snippet: %#v", snippet)
				}
				// Preserve the fenced YAML bytes verbatim when splicing into the process.
				body := "process: {name: docs-example}\ninitial: running\nstates:\n - {name: running, claimable: true, claim_target: completed}\n - {name: completed, terminal: true, terminal_kind: success}\ntransitions:\n - {from: running, to: [completed]}\n" + blocks[0][1] + "\n"
				aeCapstoneProcess(t, root, body)
				r := aeCapstoneRun(t, binary, root, "07 taught snippet validates", 0, nil, "workflow", "show")
				r.equal(t, r.stderr, "", "stderr")
				r.equal(t, r.stdout, body, "stdout")
			})
			// AE-2191 is observed at 08 through rc + verdict envelopes, without a store.
			t.Run("08 run the gate standalone, no task", func(t *testing.T) { aeCapstoneStandalone(t, binary, aeCapstoneRoot(t)) })
			// AE-779489 is observed at 09 through lifecycle, audit and escalation rows.
			t.Run("09 failure policy against a genuinely dead provider", func(t *testing.T) {
				for _, policy := range []string{"absent", "fail", "pass"} {
					t.Run(policy, func(t *testing.T) { aeCapstonePolicy(t, binary, aeCapstoneRoot(t), policy) })
				}
			})
		})
	}
}

const aeCapstoneInventory = "available gates: acceptance_check, design_completeness, docs_current, plan_structure, script_runner, stochastic_evidence, verification"

type aeCapstoneGateSnippet struct {
	Gates    map[string]map[string]any `yaml:"gates"`
	Bindings []struct {
		Transition struct {
			From string `yaml:"from"`
			To   string `yaml:"to"`
		} `yaml:"transition"`
		Gate            string `yaml:"gate"`
		AllowUnresolved string `yaml:"allow_unresolved"`
	} `yaml:"gate_bindings"`
}

func aeCapstoneWorkflow(gate, reason, extraState string) string {
	extra, opt := "", ""
	if extraState != "" {
		extra = fmt.Sprintf(" - {name: %s}\n", extraState)
	}
	if reason != "" {
		opt = fmt.Sprintf("   allow_unresolved: %q\n", reason)
	}
	return fmt.Sprintf("process: {name: event-triage}\ninitial: collected\nstates:\n - {name: collected, claimable: true, claim_target: checked}\n - {name: checked, terminal: true, terminal_kind: success}\n%stransitions:\n - {from: collected, to: [checked]}\ngate_bindings:\n - transition: {from: collected, to: checked}\n   gate: %s\n%sgates:\n  %s: {}\n", extra, gate, opt, gate)
}

func aeCapstoneRefusal(t *testing.T, binary, root string) aeCapstoneResult {
	t.Helper()
	aeCapstoneProcess(t, root, aeCapstoneWorkflow("triage_score", "", ""))
	r := aeCapstoneRun(t, binary, root, "02 refuse unresolvable binding", 1, nil, "workflow", "show")
	r.equal(t, r.stdout, "", "stdout")
	r.contains(t, r.stderr, `gate "triage_score" on "collected" -> "checked" is absent from inventory`, "weft-local@", "source=bundled", "bundle.gates", aeCapstoneInventory, "explicitly set allow_unresolved to a nonblank reason on that binding")
	return r
}

func aeCapstoneRegion(t *testing.T, r aeCapstoneResult, id string) string {
	t.Helper()
	start, end := "<!-- weft:generated id="+id+" -->", "<!-- /weft:generated id="+id+" -->"
	if strings.Count(r.stdout, start) != 1 || strings.Count(r.stdout, end) != 1 {
		t.Fatalf("%s: expected exactly 1 generated region %s; opening markers=%d closing markers=%d", r.label, id, strings.Count(r.stdout, start), strings.Count(r.stdout, end))
	}
	_, rest, _ := strings.Cut(r.stdout, start)
	region, _, ok := strings.Cut(rest, end)
	if !ok {
		t.Fatalf("%s: closing marker precedes opening marker", r.label)
	}
	return region
}

func aeCapstoneCatalog(t *testing.T, r aeCapstoneResult, region string, want []string) {
	t.Helper()
	var got []string
	for _, line := range strings.Split(region, "\n") {
		cells := strings.Split(strings.TrimSpace(line), "|")
		if len(cells) < 3 {
			continue
		}
		cell := strings.TrimSpace(cells[1])
		if strings.HasPrefix(cell, "`") && strings.HasSuffix(cell, "`") {
			got = append(got, strings.Trim(cell, "`"))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("%s: catalog rows=%v, validator inventory=%v", r.label, got, want)
	}
}

func aeCapstoneStandalone(t *testing.T, binary, root string) {
	t.Helper()
	aeCapstoneFixture(t, filepath.Join(root, "check"), "#!/bin/sh\ncase \"$1\" in\nhigh) echo '{\"type\":\"deliberate\",\"description\":\"control\",\"severity\":\"HIGH\"}';;\nstray) echo debug;;\nclean) :;;\nesac\n", 0700)
	env := append(aeCapstoneEnv(root, "/usr/bin:/bin"), "WEFT_PLUGIN_ENV_MODE=enforce", "WEFT_GATE_SCRIPT_ROOT="+root)
	for _, tc := range []struct {
		name, gate, evidence, status, code string
		rc                                 int
		passed                             any
	}{
		{"high", "script_runner", `{"script_path":"check","args":["high"]}`, "failed", "GATE_FAILED", 2, false},
		{"clean", "script_runner", `{"script_path":"check","args":["clean"]}`, "passed", "GATE_PASSED", 0, true},
		{"stray", "script_runner", `{"script_path":"check","args":["stray"]}`, "failed", "GATE_FAILED", 2, false},
		{"unknown", "triage_score", `{}`, "error", "GATE_NOT_FOUND", 3, nil},
		{"null", "script_runner", `null`, "error", "MALFORMED_EVIDENCE", 4, nil},
	} {
		r := aeCapstoneRun(t, binary, root, "08 "+tc.name, tc.rc, env, "gate", "run", tc.gate, "--evidence", tc.evidence)
		e := r.object(t)
		r.fields(t, e, map[string]any{"status": tc.status, "code": tc.code})
		if e["status"] == "error" {
			r.fields(t, e, map[string]any{"passed": nil, "result": nil})
			body, ok := e["error"].(map[string]any)
			if !ok || len(body) != 3 || body["code"] != e["code"] {
				t.Fatalf("%s: unexpected canonical error body: %s", r.label, r.stdout)
			}
			details, ok := body["details"].(map[string]any)
			if !ok {
				t.Fatalf("%s: missing error details: %s", r.label, r.stdout)
			}
			if next, ok := details["next_action"].(string); !ok || next == "" {
				t.Fatalf("%s: missing error.details.next_action: %s", r.label, r.stdout)
			}
			continue
		}
		r.fields(t, e, map[string]any{"passed": tc.passed, "gate_name": "script_runner"})
		violations, ok := e["violations"].([]any)
		if tc.name == "clean" {
			if e["violations"] != nil && !ok || len(violations) != 0 {
				t.Fatalf("%s: expected empty/absent violations, got %#v", r.label, e["violations"])
			}
			continue
		}
		if !ok || len(violations) != 1 {
			t.Fatalf("%s: expected exactly 1 violation, got %#v", r.label, e["violations"])
		}
		v, ok := violations[0].(map[string]any)
		if !ok {
			t.Fatalf("%s: violation is not an object: %#v", r.label, violations[0])
		}
		if tc.name == "high" {
			r.fields(t, v, map[string]any{"severity": "HIGH"})
		} else {
			r.fields(t, v, map[string]any{"type": "script_output_invalid", "severity": "CRITICAL"})
			description, ok := v["description"].(string)
			if !ok {
				t.Fatalf("%s: description is not a string: %#v", r.label, v)
			}
			r.contains(t, description, "stdout", "stderr")
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".weft", "sdlc.db")); !os.IsNotExist(err) {
		t.Fatalf("08 no task: expected sdlc.db absent, stat error=%v", err)
	}
}

func aeCapstonePolicy(t *testing.T, binary, root, policy string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"name":"deadjudge","version":"0.1.0","transport":"http","endpoint":"http://%s","components":{"review":{"enabled":true,"handles_gate_types":["llm_review"],
		"config":{"review_kind_by_type":{"llm_review":["change"]}}}}}`, address)
	aeCapstoneFixture(t, filepath.Join(root, ".weft/plugins/deadjudge/plugin.yaml"), manifest, 0600)
	e2eutil.WriteWorkerConfig(t, root)
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	// on_unavailable is absent by default and appended for the explicit policy arms.
	// working projects onto persisted in_progress. Declare its completion edge
	// separately; the task must reach this process's checked success terminal,
	// while the queue's run outcome remains completed.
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
	if policy != "absent" {
		workflow += "   on_unavailable: " + policy + "\n"
	}
	if policy == "pass" {
		workflow = e2eutil.GatePolicyWorkflowWithVerification(t, root, workflow)
	} else {
		e2eutil.WriteFakeCodex(t, filepath.Join(binDir, "codex"))
		workflow += "gates:\n  llm_review: {}\n"
	}
	// Project creation probes the executor, so the selected fake must be on PATH now.
	env := aeCapstoneEnv(root, binDir+string(os.PathListSeparator)+"/usr/bin:/bin")
	env = append(env, "E2E_ENGINE_SLEEP_SECS=0.010")
	run := func(step string, args ...string) aeCapstoneResult {
		return aeCapstoneRun(t, binary, root, "09 "+policy+" "+step, 0, env, args...)
	}
	project := run("create project", "projects", "create", "--name", "Triage", "--description", "d").id(t)
	task := run("create task", "tasks", "create", "--project-id", project, "--name", "dead evaluator", "--description", "d").id(t)
	aeCapstoneProcess(t, root, workflow)
	r := run("dispatch", "tasks", "dispatch", task, "--executor", "codex")
	r.fields(t, r.object(t), map[string]any{"status": "enqueued"})
	dbPath := filepath.Join(root, ".weft", "sdlc.db")

	wantStatus, wantPolicy := "escalated", "escalate"
	if policy == "fail" {
		wantStatus, wantPolicy = "blocked", "fail"
	}
	db := e2eutil.OpenCapstoneDB(t, dbPath)
	var status string
	if policy == "pass" {
		wantPolicy = "pass"
		stderr, stop := e2eutil.AFStartWorkerWithBinary(t, binary, root, append(env, "TMPDIR="+t.TempDir(), "WEFT_LOG_LEVEL=INFO"))
		// Complete used to discard the unstored tmpdir output. Delivery needs the generic artifact store handler follow-up.
		e2eutil.AssertTmpdirRunRetained(t, db, root, task, stderr, stop, "policy-output.txt", ".weft/process.yaml")
		status = e2eutil.StringField(t, run("read task", "tasks", "get", "--task-id", task).object(t), "status")
	} else {
		aeCapstoneStartWorker(t, binary, root, env)
		deadline := time.Now().Add(10 * time.Second)
		for {
			r = run("read task", "tasks", "get", "--task-id", task)
			var ok bool
			status, ok = r.object(t)["status"].(string)
			if !ok {
				t.Fatalf("%s: missing top-level status: %s", r.label, r.stdout)
			}
			if status == wantStatus || time.Now().After(deadline) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		// Check the audit even if the terminal status never arrived.
		if status != wantStatus {
			t.Errorf("09 %s: expected task status=%s, got %s", policy, wantStatus, status)
		}
	}
	records, err := e2eutil.ReadGateEvaluations(task, func(offset int) ([]byte, error) {
		result := run("read gate evaluations", "tasks", "list_gate_evaluations", "--task-id", task, "--limit", "200", "--offset", fmt.Sprint(offset))
		return []byte(result.stdout), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	auditCount := len(records)
	wantAuditCount := 1
	if policy == "pass" {
		wantAuditCount = 2
	}
	if auditCount != wantAuditCount {
		t.Fatalf("09 %s: expected %d gate_evaluation audit rows, got %d (task status=%s)", policy, wantAuditCount, auditCount, status)
	}
	if policy == "pass" {
		verification := records[1]
		if verification.GateName != "verification" || verification.Outcome != "passed" || !verification.Passed || verification.EvaluatedPass == nil || !*verification.EvaluatedPass {
			t.Fatalf("09 %s: expected an evaluated verification pass after review: %+v", policy, verification)
		}
	}
	audit := records[0]
	notes := fmt.Sprintf("%+v", audit)
	if audit.GateName != "llm_review" || audit.SchemaVersion != 1 || audit.EvaluationID == "" || audit.Outcome != "unavailable" || audit.PolicyAction != wantPolicy || audit.UnavailableReason != "transport_failure" || audit.Passed || !strings.Contains(audit.Diagnostic, "connection refused") {
		t.Fatalf("09 %s: unexpected gate audit: %s", policy, notes)
	}
	t.Logf("09 %s: task_status=%s gate_evaluation_rows=%d task_progress.notes=%s", policy, status, auditCount, notes)
	if policy == "pass" {
		return
	}
	if policy == "fail" {
		// Wait for queue settlement so a late escalation cannot evade a negative check.
		deadline := time.Now().Add(10 * time.Second)
		for {
			var queueStatus string
			if err := db.QueryRow("SELECT status FROM task_queue WHERE task_id=?", task).Scan(&queueStatus); err != nil {
				t.Fatal(err)
			}
			if queueStatus == "failed" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("09 %s: queue did not settle at failed: %s", policy, queueStatus)
			}
			time.Sleep(25 * time.Millisecond)
		}
		esc := e2eutil.OpenCapstoneDB(t, filepath.Join(root, ".weft", "daemon.db"))
		var escalationCount int
		err = esc.QueryRow("SELECT count(*) FROM "+e2eutil.EscalationHistoryTable+" WHERE task_id=?", task).Scan(&escalationCount)
		if err != nil && !strings.Contains(err.Error(), "no such table") {
			t.Fatal(err)
		}
		if err == nil && escalationCount != 0 {
			t.Fatalf("09 %s: expected no escalations, got %d", policy, escalationCount)
		}
		t.Logf("09 %s: escalation_row=none", policy)
		return
	}
	// The audit and PauseTask status precede CreateEscalation. Wait for the
	// committed row itself: taskClaimAdapter.Release returns after PauseTask
	// clears ownership, and handleEscalate does not sweep task_queue, so its
	// status need never reach failed/completed on this path.
	esc := e2eutil.OpenCapstoneDB(t, filepath.Join(root, ".weft", "daemon.db"))
	waitStarted := time.Now()
	e2eutil.WaitCapstoneEscalationCount(t, esc, task, 1, 10*time.Second) // AE escalation wait mutation target.
	waitElapsed := time.Since(waitStarted)
	var escalationCount int
	err = esc.QueryRow("SELECT count(*) FROM "+e2eutil.EscalationHistoryTable+" WHERE task_id=?", task).Scan(&escalationCount)
	if err != nil || escalationCount != 1 {
		t.Fatalf("09 absent: expected 1 escalation row, got %d count_valid=%t err=%v", escalationCount, err == nil, err)
	}
	var question, metadata string
	if err := esc.QueryRow("SELECT question,metadata_json FROM "+e2eutil.EscalationHistoryTable+" WHERE task_id=?", task).Scan(&question, &metadata); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(question, "transport_failure") || !strings.Contains(metadata, "GATE_UNAVAILABLE") {
		t.Fatalf("09 absent escalation row: expected transport_failure in question and GATE_UNAVAILABLE in metadata_json, got question=%q metadata_json=%q", question, metadata)
	}
	t.Logf("09 absent: escalation_rows=1 wait_elapsed=%s question=%s metadata_json=%s", waitElapsed, question, metadata)
}

func aeCapstoneStartWorker(t *testing.T, binary, root string, env []string) {
	t.Helper()
	// Registered before the stop cleanup below, so LIFO runs the stop first and
	// the worker no longer holds a retained workspace when it is removed.
	e2eutil.RemoveRetainedWorkspaces(t, filepath.Join(root, ".weft", "sdlc.db"))
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binary, "worker", "start", "--silent", "--quiet") // #nosec G702 -- selected harness binary, fixed worker arguments, isolated sandbox.
	cmd.Dir, cmd.Env = root, env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
		t.Logf("09 worker stopped: %v\nstdout=%s\nstderr=%s", waitErr, stdout.String(), stderr.String())
	})
	// The runtime-registry JSON under HOME is the worker boot signal; the legacy
	// worker.pid file is no longer used (local_worker_test.go startWorker).
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if entries, err := os.ReadDir(e2eutil.WorkerRuntime(t, root, cmd.Env).Workers()); err == nil {
			for _, ent := range entries {
				if strings.HasSuffix(ent.Name(), ".json") {
					t.Log("09 worker runtime registry published")
					return
				}
			}
		}
		select {
		case <-done:
			t.Fatalf("09 worker exited before startup: %v\nstdout=%s\nstderr=%s", waitErr, stdout.String(), stderr.String())
		default:
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("09 timed out waiting for worker runtime registry entry; worker output follows in cleanup")
}

func aeCapstoneRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	e2eutil.MarkProjectInitialized(t, root)
	return root
}

func aeCapstoneProcess(t *testing.T, root, body string) {
	t.Helper()
	aeCapstoneFixture(t, filepath.Join(root, ".weft/process.yaml"), body, 0600)
}

func aeCapstoneFixture(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil { // #nosec G703 -- fixture paths are beneath aeCapstoneRoot's t.TempDir().
		t.Fatal(err)
	}
	actual, err := os.ReadFile(path)
	if err != nil || string(actual) != body {
		t.Fatalf("fixture read %s: expected %q, got %q err=%v", path, body, actual, err)
	}
}

func aeCapstoneEnv(root, pathValue string) []string {
	return runtimeenv.WorkerEnv([]string{"PATH=" + pathValue, "HOME=" + root, "WEFT_BUNDLED_PLUGIN_CACHE=" + filepath.Join(root, "cache"), "WEFT_NO_KEYCHAIN=1"})
}

type aeCapstoneResult struct{ label, stdout, stderr string }

func aeCapstoneRun(t *testing.T, binary, root, step string, wantCode int, env []string, args ...string) aeCapstoneResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...) // #nosec G702 -- execute selected harness binary with test-controlled CLI arguments in an isolated sandbox.
	cmd.Dir = root
	if env == nil {
		env = aeCapstoneEnv(root, "/usr/bin:/bin")
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := -1
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	label := fmt.Sprintf("%s: %s", step, cmd.String())
	t.Logf("%s => exit=%d", label, code)
	if ctx.Err() != nil || code != wantCode {
		t.Fatalf("%s: expected exit=%d, got exit=%d err=%v timeout=%v\nstdout=%s\nstderr=%s", label, wantCode, code, err, ctx.Err(), stdout.String(), stderr.String())
	}
	return aeCapstoneResult{label, stdout.String(), stderr.String()}
}

func (r aeCapstoneResult) contains(t *testing.T, actual string, expected ...string) {
	t.Helper()
	for _, value := range expected {
		if !strings.Contains(actual, value) {
			t.Fatalf("%s: expected substring %q, got %q", r.label, value, actual)
		}
	}
}

func (r aeCapstoneResult) equal(t *testing.T, actual, expected, field string) {
	t.Helper()
	if actual != expected {
		t.Fatalf("%s: expected %s=%q, got %q", r.label, field, expected, actual)
	}
}

func (r aeCapstoneResult) object(t *testing.T) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &result); err != nil || result == nil {
		t.Fatalf("%s: expected JSON object, got %q err=%v", r.label, r.stdout, err)
	}
	return result
}

func (r aeCapstoneResult) id(t *testing.T) string {
	t.Helper()
	id, ok := r.object(t)["id"].(string)
	if !ok || id == "" {
		t.Fatalf("%s: expected non-empty id, got %s", r.label, r.stdout)
	}
	return id
}

func (r aeCapstoneResult) fields(t *testing.T, object, expected map[string]any) {
	t.Helper()
	for key, want := range expected {
		if got := object[key]; got != want {
			t.Fatalf("%s: expected %s=%#v, got %#v (object=%#v)", r.label, key, want, got, object)
		}
	}
}
