//go:build darwin || linux

package processtest

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/reconciliation"
	"wefthq.dev/weft/internal/executor/executortest"
)

func closeBatchDB(t *testing.T, db *sql.DB) {
	t.Helper()
	if err := db.Close(); err != nil {
		t.Errorf("close batch fixture database: %v", err)
	}
}

// As in TestReconcileReleaseApplyPlacementDiagnostics, missing HEAD stops
// each run after admission, before an external agent can execute.
func readyBatch(t *testing.T) (readJSONProject, []string, []string) {
	t.Helper()
	f := newReadJSONProject(t)
	project := f.id(t, "projects", "create", "--name", "Placement")
	release := f.id(t, "releases", "create", "--name", "Ship", "--project-id", project)
	var ids []string
	for _, title := range []string{"First", "Second"} {
		ids = append(ids, f.id(t, "tasks", "create", "--name", title, "--project-id", project, "--release-id", release))
	}
	db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "sdlc.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeBatchDB(t, db)
	if _, err = db.Exec("UPDATE releases SET status='in_progress' WHERE id=?", release); err != nil {
		t.Fatal(err)
	}
	// The stock verification gate requires more than 45m. Use a small
	// staged workflow so admission freezes the selected executor defaults.
	f.write(t, ".weft/process.yaml", `process: {name: batch}
initial: todo
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: claimed}
 - {name: in_progress, executor_action: implement, execution: {session_affinity: in_progress}}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [in_progress, todo]}
 - {from: in_progress, to: [completed, todo]}
`, 0600)
	binary := filepath.Join(f.home, "pi")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nexit 1\n")
	f.write(t, ".weft/daemon.yaml", fmt.Sprintf(`default_executor: base
executors:
 - {name: base, adapter: pi, binary_path: %[1]q, model: original, max_concurrent: 1}
 - {name: X, adapter: pi, binary_path: %[1]q, model: alternate, max_concurrent: 1}
`, binary), 0600)
	return f, []string{"reconcile", "--kind", "release", "--id", release, "--target", "deployed", "--json"}, ids
}

func TestReconcileApplyExecutorModelTimeoutFlags(t *testing.T) {
	checkBatch(t, "X", "M", 45*time.Minute, "--executor", "X", "--model", "M", "--timeout", "45m")
}

func TestReconcileApplyExecutorPrecedence(t *testing.T) {
	checkBatch(t, "base", "original", 0)
	checkBatch(t, "X", "alternate", 0, "--executor", "X")
}

func TestReconcileModelOnlyBatch(t *testing.T) {
	checkBatch(t, "base", "M", 0, "--model", "M")
	f, args, ids := readyBatch(t)
	// Preselecting the default in the CLI would suppress the model/engine hint.
	for _, argv := range [][]string{
		append(args, "--apply", "--model", "X"),
		{"tasks", "dispatch", ids[0], "--placement", "adhoc", "--model", "X", "--output-format", "json"},
	} {
		out, stderr, code := f.run(t, argv...)
		if code == 0 || !strings.Contains(string(out), "looks like an engine name") {
			t.Fatalf("%v exit=%d %s %s", argv, code, out, stderr)
		}
	}
}

func checkBatch(t *testing.T, engine, model string, timeout time.Duration, flags ...string) {
	t.Helper()
	f, args, ids := readyBatch(t)
	out, stderr, code := f.run(t, append(append(args, "--apply"), flags...)...)
	var report struct{ Actions []reconciliation.Outcome }
	if err := json.Unmarshal(out, &report); err != nil || code != 1 || len(report.Actions) < len(ids) {
		t.Fatalf("batch: %v exit=%d %s %s", err, code, out, stderr)
	}
	journal := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db"))
	seen := map[string]bool{}
	for _, a := range report.Actions {
		if a.Subject == nil {
			continue
		}
		if a.RunID == "" || !strings.Contains(a.Diagnostic, "WORKSPACE_FAILURE") {
			t.Fatalf("unexpected action %+v", a)
		}
		record, err := journal.ParkedAdmission(t.Context(), a.RunID, true)
		if err != nil {
			t.Fatal(err)
		}
		var frozen struct {
			Input     dispatch.DispatchInput
			Execution executor.TaskContract
		}
		if err = json.Unmarshal(record.FrozenRequest, &frozen); err != nil {
			t.Fatal(err)
		}
		in := frozen.Input
		frozen.Execution.Model = in.Model
		stage, err := executor.ResolveExecution(executor.TaskLease{RequiredEngine: in.Executor, Contract: frozen.Execution}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if seen[in.TaskID] || in.TaskID != a.Subject.ID || in.Reconcile == nil || in.Placement != "adhoc" {
			t.Fatalf("unexpected placement for %s: %+v", a.Subject.ID, in)
		}
		if stage.Engine != engine || stage.Model != model {
			t.Fatalf("task %s: got %s/%s, want %s/%s", in.TaskID, stage.Engine, stage.Model, engine, model)
		}
		if (timeout == 0) != (in.RunTimeout == nil) || in.RunTimeout != nil && *in.RunTimeout != timeout {
			t.Fatalf("task %s: got timeout %v, want %v", in.TaskID, in.RunTimeout, timeout)
		}
		seen[in.TaskID] = true
	}
	for _, id := range ids {
		if !seen[id] {
			t.Fatalf("missing task %s", id)
		}
	}
}

func TestReconcileFlagsRequireApply(t *testing.T) {
	f, args, _ := readyBatch(t)
	for _, flag := range []string{"--executor=X", "--model=M", "--timeout=45m", "--model=", "--timeout=abc"} {
		for _, apply := range [][]string{nil, {"--apply=false"}} {
			requireInvalidReconcile(t, f, append(append(args, flag), apply...), "--apply")
		}
	}
}

func TestReconcileApplyTimeoutValidation(t *testing.T) {
	f, args, _ := readyBatch(t)
	for _, v := range []string{"0s", "-5m", "abc", ""} {
		requireInvalidReconcile(t, f, append(args, "--apply", "--timeout", v), "--timeout")
	}
}

func requireInvalidReconcile(t *testing.T, f readJSONProject, args []string, flag string) {
	t.Helper()
	out, stderr, code := f.run(t, args...)
	var reply struct{ Reason, Diagnostic string }
	if json.Unmarshal(out, &reply) != nil || code != 1 || reply.Reason != "invalid_request" || !strings.Contains(reply.Diagnostic, flag) || !strings.Contains(string(stderr), flag) {
		t.Fatalf("%v: exit=%d %s %s", args, code, out, stderr)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeBatchDB(t, db)
	var n int
	if err = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='dispatch_admissions'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		if err = db.QueryRow("SELECT count(*) FROM dispatch_admissions").Scan(&n); err != nil || n != 0 {
			t.Fatalf("admissions=%d err=%v", n, err)
		}
	}
}

func TestReconcileActionsUnsupportedNamesCapability(t *testing.T) {
	f := reconciliationProject(t)
	const manifest = ".weft/plugins/reconcile-fixture/plugin.yaml"
	data, err := os.ReadFile(filepath.Join(f.root, manifest))
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, manifest, string(data)+"      - {name: \"daemon:worker-lifecycle\", category: worker, trust: local, label: Local}\n", 0600)
	f.must(t, reconcileArgs()...)
	for _, flags := range [][]string{{"--apply"}, {"--apply", "--json"}} {
		out, stderr, code := f.run(t, reconcileArgs(flags...)...)
		msg := string(stderr)
		if len(flags) > 1 {
			msg = string(out)
		}
		if code != 1 || !strings.Contains(msg, "actions_unsupported") || !strings.Contains(msg, "daemon:reconcile-actions-v1") || !strings.Contains(msg, "weft-local") {
			t.Fatalf("exit=%d %s %s", code, out, stderr)
		}
	}
	if data, err := os.ReadFile(filepath.Join(f.root, "unexpected")); !os.IsNotExist(err) {
		t.Fatalf("unexpected provider call %s (%v)", data, err)
	}
}

func TestReconcileApplyFlagsHelp(t *testing.T) {
	f := newReadJSONProject(t)
	help := string(f.must(t, "reconcile", "--help"))
	for _, want := range []string{"--apply", "--executor", "default_executor", "--model", "--timeout", "45m"} {
		if !strings.Contains(help, want) {
			t.Errorf("missing %s in %s", want, help)
		}
	}
}
