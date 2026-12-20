package capstones

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// These observations belong to the assembled-binary e2e harness. Mutations go
// exclusively through CLI/MCP; all SQL below is read-only.
type afCapstoneFixture struct {
	binary, root, task string
	env                []string
}

func newAFCapstoneFixture(t *testing.T, binary string, stock bool) afCapstoneFixture {
	t.Helper()
	root := aeCapstoneRoot(t)
	e2eutil.WriteWorkerConfig(t, root)
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	e2eutil.WriteFakeCodex(t, filepath.Join(binDir, "codex"))
	// Keep the child PATH hermetic while exposing the same real Go toolchain
	// used to assemble the binary. Verification must actually build and test.
	goBinary, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(goBinary, filepath.Join(binDir, "go")); err != nil {
		t.Fatal(err)
	}
	f := afCapstoneFixture{binary: binary, root: root, env: append(aeCapstoneEnv(root, binDir+string(os.PathListSeparator)+"/usr/bin:/bin"), "E2E_ENGINE_SLEEP_SECS=0.010")}
	project := f.run(t, "projects", "create", "--name", "AF capstone", "--description", "d").id(t)
	if stock {
		e2eutil.SeedAFVerificationWorkspaceAt(t, root)
		f.run(t, "projects", "update", "--project-id", project, "--process-name", "software-engineering")
		for _, name := range []string{"process.yaml", "workflows/default.yaml"} {
			if _, err := os.Stat(filepath.Join(root, ".weft", name)); !os.IsNotExist(err) {
				t.Fatalf("stock workflow file %s unexpectedly present: %v", name, err)
			}
		}
	}
	f.task = f.run(t, "tasks", "create", "--project-id", project, "--name", "AF capstone", "--description", "LOCAL_WORKER_SUCCESS").id(t)
	return f
}

func (f afCapstoneFixture) run(t *testing.T, args ...string) aeCapstoneResult {
	t.Helper()
	return aeCapstoneRun(t, f.binary, f.root, t.Name(), 0, f.env, args...)
}

func (f afCapstoneFixture) dispatch(t *testing.T, extra ...string) {
	t.Helper()
	args := append([]string{"tasks", "dispatch", f.task, "--executor", "codex"}, extra...)
	r := f.run(t, args...)
	r.fields(t, r.object(t), map[string]any{"status": "enqueued"})
}

type afCapstoneLease struct {
	Workflow *struct {
		ProcessName string `json:"process_name"`
		ProcessYAML string `json:"process_yaml"`
	} `json:"workflow"`
	Contract struct {
		GateNames      []string `json:"gate_names"`
		RevisionBudget int      `json:"revision_budget"`
	} `json:"contract"`
}

func (f afCapstoneFixture) lease(t *testing.T) afCapstoneLease {
	t.Helper()
	db := e2eutil.OpenCapstoneDB(t, filepath.Join(f.root, ".weft/sdlc.db"))
	var raw []byte
	if err := db.QueryRow("SELECT task_spec FROM task_queue WHERE task_id=? ORDER BY rowid DESC LIMIT 1", f.task).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var lease afCapstoneLease
	if err := json.Unmarshal(raw, &lease); err != nil {
		t.Fatal(err)
	}
	t.Logf("queue lease: workflow=%v contract=%+v", lease.Workflow != nil, lease.Contract)
	return lease
}

func (f afCapstoneFixture) terminal(t *testing.T, want string) {
	t.Helper()
	db := e2eutil.OpenCapstoneDB(t, filepath.Join(f.root, ".weft/sdlc.db"))
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	for {
		var task, queue string
		if err := db.QueryRow("SELECT status FROM tasks WHERE id=?", f.task).Scan(&task); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow("SELECT status FROM task_queue WHERE task_id=? ORDER BY rowid DESC LIMIT 1", f.task).Scan(&queue); err != nil {
			t.Fatal(err)
		}
		settled := task == want && (want == "escalated" || queue == "completed")
		if settled || time.Now().After(deadline) {
			t.Logf("task=%s task_status=%s queue_status=%s", f.task, task, queue)
			if task != want {
				t.Errorf("task status=%s, want %s", task, want)
			}
			if want == "completed" && queue != "completed" {
				t.Errorf("queue status=%s, want completed", queue)
			}
			if task != "escalated" && queue != "completed" && queue != "failed" {
				t.Errorf("queue did not settle: %s", queue)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (f afCapstoneFixture) audits(t *testing.T) []executor.GateEvaluationRecord {
	t.Helper()
	entries, err := e2eutil.ReadGateEvaluations(f.task, func(offset int) ([]byte, error) {
		result := f.run(t, "tasks", "list_gate_evaluations", "--task-id", f.task, "--limit", "200", "--offset", fmt.Sprint(offset))
		return []byte(result.stdout), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var records []executor.GateEvaluationRecord
	for _, entry := range entries {
		t.Logf("gate_evaluation row=%+v", entry)
		if entry.SchemaVersion != 1 || entry.EvaluationID == "" {
			t.Errorf("invalid audit identity: %+v", entry)
		}
		records = append(records, entry.GateEvaluationRecord)
	}
	t.Logf("gate_evaluation rows=%d", len(records))
	return records
}

func afCapstoneUnavailable(t *testing.T, r executor.GateEvaluationRecord, name, policy, class, reason string) {
	t.Helper()
	if r.GateName != name || r.Outcome != "unavailable" || r.Passed || r.PolicyAction != policy || string(r.UnavailabilityClass) != class || r.UnavailableReason != reason {
		t.Errorf("want %s unavailable/%s/%s/%s Passed=false; got %+v", name, policy, class, reason, r)
	}
}

func (f afCapstoneFixture) noEscalations(t *testing.T) {
	t.Helper()
	path := filepath.Join(f.root, ".weft/daemon.db")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Log("escalation rows=0 (store absent)")
		return
	} else if err != nil {
		t.Fatal(err)
	}
	db := e2eutil.OpenCapstoneDB(t, path)
	var count int
	err := db.QueryRow("SELECT count(*) FROM "+e2eutil.EscalationHistoryTable+" WHERE task_id=?", f.task).Scan(&count)
	if err != nil && !strings.Contains(err.Error(), "no such table") {
		t.Fatal(err)
	}
	t.Logf("escalation rows=%d", count)
	if count != 0 {
		t.Errorf("expected zero escalations, got %d", count)
	}
}

func afCapstoneAvailability(name string) string {
	return "\n# Preserve these bytes across dispatch.\nprocess: {name: availability}\ninitial: working\nstates:\n - {name: working, executor_action: execute}\n - {name: in_progress}\n - {name: checked, terminal: true, terminal_kind: success}\ntransitions:\n - {from: working, to: [checked]}\n - {from: checked, to: [in_progress]}\n - {from: in_progress, to: [checked]}\ngate_bindings:\n - transition: {from: working, to: checked}\n   gate: " + name + "\ngates:\n  " + name + ": {}\n"
}

func (f afCapstoneFixture) unavailableEscalation(t *testing.T, record executor.GateEvaluationRecord) {
	t.Helper()
	row := e2eutil.AFWaitEscalations(t, filepath.Join(f.root, ".weft/daemon.db"), f.task, 1)[0]
	var metadata map[string]string
	if err := json.Unmarshal([]byte(row.Metadata), &metadata); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"gate_name": record.GateName, "unavailability_class": string(record.UnavailabilityClass), "unavailable_reason": record.UnavailableReason, "policy_action": record.PolicyAction, "evaluation_id": record.EvaluationID} {
		if metadata[key] != want {
			t.Errorf("escalation %s=%q, want %q", key, metadata[key], want)
		}
	}
	t.Logf("escalation rows=1 metadata_json=%s", row.Metadata)
	e2eutil.AFPreservedWorkspace(t, row.Path)
}
