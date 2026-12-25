package pluginserver

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func environmentWorker(t *testing.T) *terminalLockFixture {
	t.Helper()
	host := daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
	f := newTerminalLockFixtureWithCapacity(t, newExecutionMutationAudit(), "", 1, &host, false)
	f.lock()
	return f
}

func environmentFail(l daemonproto.WorkerLeaseResult) daemonproto.WorkerFailParams {
	ref := executor.LeaseRef{Token: l.LeaseToken, Generation: l.LeaseGeneration}
	return daemonproto.WorkerFailParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{Run: &l.Run, ExecutionID: l.ExecutionID, Lease: &ref}, LeaseToken: l.LeaseToken, Reason: executor.EnvironmentProblem{Kind: "missing_input", Detail: "missing fixture"}.FailureReason()}
}

func checkEnvironmentCount(t *testing.T, s *sqlite.SQLiteStore, want int) {
	t.Helper()
	var n int
	if err := s.DB().QueryRow("SELECT count(*) FROM run_environment_problems").Scan(&n); err != nil || n != want {
		t.Fatalf("reports=%d want %d: %v", n, want, err)
	}
}

func TestEnvironmentProblemRecordedWithTerminal(t *testing.T) {
	t.Run("adhoc", func(t *testing.T) {
		f := newCoordFixture(t)
		f.reserve(t)
		if err := f.adapter.Activate(t.Context()); err != nil {
			t.Fatal(err)
		}
		req, err := f.adapter.Request("fail", service.AdhocTaskCommand{Message: executor.EnvironmentProblem{Kind: "tool_failure", Detail: "export failed"}.FailureReason()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.adapter.Execute(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		checkEnvironmentCount(t, f.store, 1)
	})
	for _, name := range []string{"pool", "rollback", "insert_failure"} {
		t.Run(name, func(t *testing.T) {
			f := environmentWorker(t)
			b, l := f.b, f.lease
			trigger := map[string]string{"rollback": "UPDATE ON task_queue WHEN NEW.status='failed'", "insert_failure": "INSERT ON run_environment_problems"}[name]
			if trigger != "" {
				if _, err := f.store.DB().Exec("CREATE TRIGGER refuse BEFORE " + trigger + " BEGIN SELECT RAISE(ABORT,'refused'); END"); err != nil {
					t.Fatal(err)
				}
			}
			_, err := schedulerWorkerCall(t, b.handleFail, environmentFail(l))
			if trigger != "" {
				if err == nil {
					t.Fatal("accepted refused settlement")
				}
				if f.task().ClaimedBy != "worker" {
					t.Fatal("claim released on rollback")
				}
				checkEnvironmentCount(t, f.store, 0)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if task := f.task(); task.Status != "blocked" || task.ClaimedBy != "" {
				t.Fatal("failure did not block and clear claim")
			}
			checkEnvironmentCount(t, f.store, 1)
		})
	}
}

func TestEnvironmentProblemDuplicateTerminal(t *testing.T) {
	for _, ordinary := range []bool{false, true} {
		f := environmentWorker(t)
		b, l := f.b, f.lease
		p := environmentFail(l)
		conflict := p
		conflict.Reason = "plain failure"
		if ordinary {
			p, conflict = conflict, p
		}
		for range 2 {
			if _, err := schedulerWorkerCall(t, b.handleFail, p); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := schedulerWorkerCall(t, b.handleFail, conflict); err == nil {
			t.Fatal("accepted conflicting duplicate")
		}
		checkEnvironmentCount(t, f.store, map[bool]int{false: 1, true: 0}[ordinary])
	}
}

func TestEnvironmentProblemRedaction(t *testing.T) {
	f := environmentWorker(t)
	b, l := f.b, f.lease
	p := environmentFail(l)
	for _, unsafe := range []string{p.Reason + " " + l.LeaseToken, p.Reason + strings.Repeat("界", 342), "ENVIRONMENT_PROBLEM/v1 unknown detail"} {
		p.Reason = unsafe
		if _, err := schedulerWorkerCall(t, b.handleFail, p); err == nil {
			t.Fatal("accepted unsafe report")
		}
		checkEnvironmentCount(t, f.store, 0)
	}
	detail := "[REDACTED]" + strings.Repeat("x", executor.EnvironmentProblemDetailLimit-10)
	p.Reason = executor.EnvironmentProblem{Kind: "credential", Detail: detail}.FailureReason()
	if _, err := schedulerWorkerCall(t, b.handleFail, p); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := f.store.DB().QueryRow("SELECT detail FROM run_environment_problems").Scan(&got); err != nil || got != detail {
		t.Fatal("redacted detail changed", err)
	}
}

func TestEnvironmentProblemsMethodScopedRead(t *testing.T) {
	f := environmentWorker(t)
	b, l := f.b, f.lease
	if _, err := schedulerWorkerCall(t, b.handleFail, environmentFail(l)); err != nil {
		t.Fatal(err)
	}
	r := f.reads
	root, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatal(err)
	}
	ns, err := sqlite.PoolProviderNamespace(t.Context(), f.store)
	if err != nil {
		t.Fatal(err)
	}
	p := daemonproto.EnvironmentProblemsParams{Version: 1, Mode: "pending", Root: root, ProviderNamespace: ns, ProjectID: f.task().ProjectID, Limit: 1}
	var next string
	read := func(want int) {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		raw, err = r.HandleRequest(t.Context(), "read", "daemon", daemonproto.MethodEnvironmentProblems, raw)
		if want < 0 {
			if err == nil {
				t.Fatal("accepted foreign scope")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		out, err := daemonproto.DecodeEnvironmentProblemsResult(raw, p)
		if err != nil || len(out.Items) != want {
			t.Fatalf("items=%+v err=%v", out.Items, err)
		}
		next = out.Next
		if want > 0 && (out.Items[0].RunID != l.Run.RunID || out.Items[0].Detail != "missing fixture" || out.Items[0].Pending != (p.Mode == "pending")) {
			t.Fatal(out)
		}
	}
	read(1)
	// Tie on timestamp and run to exercise the last keyset component.
	if _, err := f.store.DB().Exec(`INSERT INTO run_environment_problems
 (root,run_id,attempt,source,execution_id,generation,operation,project_id,task_id,lifetime,kind,detail,occurred_at,pending)
 SELECT root,run_id,attempt+1,source,execution_id,generation,operation,project_id,task_id,lifetime,kind,detail,occurred_at,pending FROM run_environment_problems`); err != nil {
		t.Fatal(err)
	}
	read(1)
	if next == "" {
		t.Fatal("missing continuation")
	}
	p.After = next
	read(1)
	if next != "" {
		t.Fatal("unexpected continuation")
	}
	p.ProjectID = "foreign"
	read(-1)
	p.After = ""
	read(0)
	p.ProjectID = ""
	p.Root += "/foreign"
	read(-1)
	p.Root = root
	p.ProviderNamespace += "foreign"
	read(-1)
	p.ProviderNamespace = ns
	if _, err := f.store.DB().Exec("UPDATE tasks SET status='todo' WHERE id=?", l.TaskID); err != nil {
		t.Fatal(err)
	}
	read(0)
	p.Mode, p.Limit, p.RunID = "inspect", 0, l.Run.RunID
	read(1)
}
