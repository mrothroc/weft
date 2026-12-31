//go:build darwin || linux

package processtest

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/reconcilefixture"
)

func reconciliationProject(t *testing.T) readJSONProject {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := readJSONProject{root: root, home: t.TempDir()}
	cliFixtureGit(t, root, "init", "--quiet")
	f.must(t, "init")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := ".weft/plugins/reconcile-fixture/"
	f.write(t, dir+"plugin.yaml", `name: reconcile-fixture
version: 1.0.0
transport: stdio
binary: ./provider
components:
  storage:
    enabled: true
  daemon:
    enabled: true
    capabilities:
      - {name: "daemon:reconcile-v1", category: worker, trust: local, label: Observe}
      - {name: "daemon:reconcile-runtime-v1", category: worker, trust: local, label: Inspect}
`, 0600)
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	f.write(t, dir+"provider", "#!/bin/sh\nexec "+quote(self)+" -test.run='^TestReconcileProviderChild$' -- fixture "+quote(root)+"\n", 0700)
	journal := admissionstore.New(filepath.Join(root, ".weft", "daemon.db"))
	v := reconcilefixture.Pool(t, journal, root, "run-a", "in_flight")
	lease, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, "lease", string(lease), 0600)
	f.write(t, "entity", "cold", 0600)
	return f
}

func TestReconcileProviderChild(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "fixture" {
		return
	}
	root := os.Args[len(os.Args)-1]
	reads := 0
	err := serveComponentFixture(reconcilefixture.Owner, []string{"daemon", "storage"}, func(w *transport.Writer, q transport.Request) error {
		response := transport.Response{Type: transport.TypeResponse, RequestID: q.RequestID}
		id := reconcile.Identity{Entity: entity.Ref{Kind: "sample", ID: "7"}, Revision: "1", DefinitionSHA256: reconcilefixture.Digest}
		var value any
		switch q.Method {
		case "ping":
			value = struct{}{}
		case daemonproto.MethodReconcileSnapshot:
			raw, err := os.ReadFile(filepath.Join(root, "entity"))
			if err != nil {
				return err
			}
			s := reconcile.Snapshot{Identity: id, ProcessYAML: reconcilefixture.Flow, ProcessName: "flow", Current: string(raw)}
			for index, name := range []string{"shape", "survey", "seal"} {
				d := reconcile.Declaration{Binding: reconcile.Binding{Edge: reconcile.Edge{From: "cold", To: "ready"}, BindingIndex: index, Gate: name}, Mode: reconcile.ObserveOnly}
				if name == "seal" {
					d.Mode = reconcile.Expensive
					d.Remedy = &result.Remedy{Command: "sample verify", RequiredAuthority: "operator"}
				}
				s.Bindings = append(s.Bindings, d)
			}
			value = s
		case daemonproto.MethodReconcileObserveGate:
			o, err := daemonproto.DecodeReconcileObserveParams(q.Params)
			if err != nil {
				return err
			}
			res := result.Result{GateName: o.Gate}
			switch o.Gate {
			case "shape":
				res.Violations = []result.Violation{{Type: "missing", Severity: "HIGH", Description: "Missing boundary", Remedy: &result.Remedy{Command: "sample fix", RequiredAuthority: "agent"}}}
			case "survey":
				if _, err := os.Stat(filepath.Join(root, "broken")); err == nil {
					response.Error = &transport.ProtocolError{Code: transport.ProtocolCodeInternal, Message: "fixture unavailable"}
					return w.WriteFrame(response)
				}
				res.Passed = true
			default:
				return fmt.Errorf("unexpected gate %s", o.Gate)
			}
			value = daemonproto.ReconcileObserveResult{Observation: o.Observation, Result: res}
		case daemonproto.MethodReconcileRuntime:
			p, err := daemonproto.DecodeReconcileRuntimeParams(q.Params)
			if err != nil || p.Identity != id {
				return fmt.Errorf("invalid runtime read")
			}
			raw, err := os.ReadFile(filepath.Join(root, "lease"))
			if err != nil {
				return err
			}
			var v daemonproto.RunExpectation
			if err = json.Unmarshal(raw, &v); err != nil {
				return err
			}
			reads++
			revision := "1"
			if _, e := os.Stat(filepath.Join(root, "changing")); e == nil && reads > 1 {
				revision = "2"
			}
			value = daemonproto.ReconcileRuntimeResult{Identity: id, ProcessOrigin: "fixed", Applicability: "runs", RuntimeRevision: revision, Owner: reconcilefixture.Owner, Store: "store", Subject: "7", Runs: []daemonproto.RunExpectation{v}}
		default:
			_ = os.WriteFile(filepath.Join(root, "unexpected"), []byte(q.Method), 0600)
			return fmt.Errorf("unexpected method %s", q.Method)
		}
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		response.Result = data
		return w.WriteFrame(response)
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func reconcileArgs(extra ...string) []string {
	return append([]string{"reconcile", "--kind", "sample", "--id", "7", "--target", "ready"}, extra...)
}

func TestReconcileCommandTextAndJSON(t *testing.T) {
	f := reconciliationProject(t)
	help := f.must(t, "reconcile", "--help")
	if !bytes.Contains(help, []byte("report-only")) || !bytes.Contains(help, []byte("Exit 2")) {
		t.Fatalf("help: %s", help)
	}
	for _, want := range []int{0, 2} {
		if want == 2 {
			f.write(t, "broken", "1", 0600)
		}
		for _, format := range [][]string{nil, {"--json"}, {"--output-format", "json"}} {
			out, stderr, code := f.run(t, reconcileArgs(format...)...)
			if code != want {
				t.Fatalf("exit %d, want %d: %s / %s", code, want, out, stderr)
			}
			if len(format) == 0 {
				for _, part := range []string{"cold → ready", "shape[0]", "HIGH", "[agent] sample fix", "[operator] sample verify", "run run-a", "lease_expired", "[operator] sample inspect run-a"} {
					if !bytes.Contains(out, []byte(part)) {
						t.Fatalf("missing %s in %s", part, out)
					}
				}
				continue
			}
			var report reconcile.Report
			if err := json.Unmarshal(out, &report); err != nil || len(report.Items) != 3+want/2 || report.Version != 1 {
				t.Fatalf("report %s (%v)", out, err)
			}
			items := report.Items
			if want == 2 {
				if items[1].Kind != "not_evaluated" || items[1].Gate != "survey" {
					t.Fatal(string(out))
				}
				items = append(items[:1], items[2:]...)
			}
			for index, advice := range []result.Remedy{{Command: "sample fix", RequiredAuthority: "agent"}, {Command: "sample verify", RequiredAuthority: "operator"}, {Command: "sample inspect run-a", RequiredAuthority: "operator"}} {
				if items[index].Remedy == nil || *items[index].Remedy != advice {
					t.Fatal(string(out))
				}
			}
			if items[2].Source != "run" || items[2].RunID != "run-a" || items[2].Reason != "lease_expired" {
				t.Fatal(string(out))
			}
		}
	}
	f.write(t, "entity", "ready", 0600)
	out := f.must(t, reconcileArgs("--json")...)
	if !bytes.Contains(out, []byte(`"status":"at_target"`)) || bytes.Contains(out, []byte(`"next"`)) || bytes.Contains(out, []byte(`"binding_index"`)) || !bytes.Contains(out, []byte("lease_expired")) {
		t.Fatalf("at target: %s", out)
	}
	f.write(t, "changing", "yes", 0600)
	out = f.must(t, reconcileArgs("--json")...)
	if !bytes.Contains(out, []byte("runtime_unavailable")) || bytes.Contains(out, []byte("run-a")) {
		t.Fatalf("stale findings: %s", out)
	}
	out, _, exit := f.run(t, reconcileArgs("--json", "--apply")...)
	if exit != 1 || !bytes.Contains(out, []byte(`"status":"refused"`)) {
		t.Fatalf("unexpected refusal %s %d", out, exit)
	}
}

func TestReconcileCommandIsReadOnly(t *testing.T) {
	f := reconciliationProject(t)
	snapshot := func() string {
		var b bytes.Buffer
		for _, name := range []string{"entity", "lease"} {
			raw, err := os.ReadFile(filepath.Join(f.root, name))
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "%d:%s", len(raw), raw)
		}
		db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, table := range []string{"run_states", "dispatch_admissions", "adhoc_grants", "adhoc_operations", "adhoc_task_bindings"} {
			rows, err := db.Query("SELECT * FROM " + table + " ORDER BY rowid")
			if err != nil {
				t.Fatal(err)
			}
			cols, err := rows.Columns()
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				values := make([]any, len(cols))
				ptr := make([]any, len(cols))
				for i := range values {
					ptr[i] = &values[i]
				}
				if err = rows.Scan(ptr...); err != nil {
					t.Fatal(err)
				}
				fmt.Fprintf(&b, "%s:%#v", table, values)
			}
			if err = rows.Err(); err != nil {
				t.Fatal(err)
			}
			rows.Close()
		}
		return b.String()
	}
	before := snapshot()
	for _, format := range []string{"text", "json"} {
		out := f.must(t, reconcileArgs("--output-format", format)...)
		if !bytes.Contains(out, []byte("lease_expired")) || before != snapshot() {
			t.Fatalf("missing evidence or mutation: %s", out)
		}
	}
	f.write(t, "broken", "yes", 0600)
	out, _, code := f.run(t, reconcileArgs("--json")...)
	if code != 2 || !bytes.Contains(out, []byte("lease_expired")) || before != snapshot() {
		t.Fatalf("mutation or lost report after gate failure: %s", out)
	}
	if raw, err := os.ReadFile(filepath.Join(f.root, "unexpected")); !os.IsNotExist(err) {
		t.Fatalf("unexpected call %s", raw)
	}
	f.write(t, "entity", "ready", 0600)
	if snapshot() == before {
		t.Fatal("comparison missed fixture mutation")
	}
}

func TestReconcileReleaseReportOnlyDoesNotDispatch(t *testing.T) {
	f := newReadJSONProject(t)
	project := f.id(t, "projects", "create", "--name", "Inspect release")
	release := f.id(t, "releases", "create", "--name", "Ship", "--project-id", project)
	task := f.id(t, "tasks", "create", "--name", "Ready", "--project-id", project, "--release-id", release)
	args := []string{"reconcile", "--kind", "release", "--id", release, "--target", "deployed", "--json"}
	out, stderr, code := f.run(t, append(args, "--apply")...)
	if code != 2 || !bytes.Contains(out, []byte(task)) || !bytes.Contains(out, []byte("release_not_in_progress")) {
		t.Fatalf("planned release: %d %s %s", code, out, stderr)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "sdlc.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("UPDATE releases SET status='in_progress' WHERE id=?", release); err != nil {
		t.Fatal(err)
	}
	before := f.must(t, "tasks", "get", "--task-id", task)
	for _, extra := range [][]string{nil, {"--apply=false"}} {
		out = f.must(t, append(args, extra...)...)
		if bytes.Contains(out, []byte(`"actions"`)) || !bytes.Contains(out, []byte("completeness")) {
			t.Fatal(string(out))
		}
	}
	after := f.must(t, "tasks", "get", "--task-id", task)
	if !bytes.Equal(before, after) {
		t.Fatal("read changed task")
	}
	if _, err := os.Stat(filepath.Join(f.root, ".weft", "daemon.db")); err == nil {
		journal, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer journal.Close()
		var count int
		if err := journal.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='dispatch_admissions'").Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			if err := journal.QueryRow("SELECT count(*) FROM dispatch_admissions").Scan(&count); err != nil || count != 0 {
				t.Fatalf("admissions=%d %v", count, err)
			}
		}
	}
}

func TestReconcileApplyHelpAndServedTopic(t *testing.T) {
	f := newReadJSONProject(t)
	for _, args := range [][]string{{"reconcile", "--help"}, {"docs", "get", "--topic", "agent-supervision"}} {
		out := f.must(t, args...)
		for _, want := range []string{"--apply", "report-only", "ad hoc"} {
			if !bytes.Contains(out, []byte(want)) {
				t.Fatalf("%v missing %s", args, want)
			}
		}
	}
}

// The new repository has no HEAD. Each real admission reaches workspace
// provisioning and fails before any external engine can start.
func TestReconcileReleaseApplyPlacementDiagnostics(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			f := newReadJSONProject(t)
			project := f.id(t, "projects", "create", "--name", "Placement")
			release := f.id(t, "releases", "create", "--name", "Ship", "--project-id", project)
			var tasks []string
			for _, title := range []string{"First", "Second"} {
				tasks = append(tasks, f.id(t, "tasks", "create", "--name", title, "--project-id", project, "--release-id", release))
			}
			db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "sdlc.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err = db.Exec("UPDATE releases SET status='in_progress' WHERE id=?", release); err != nil {
				t.Fatal(err)
			}
			out, stderr, code := f.run(t, "reconcile", "--kind", "release", "--id", release, "--target", "deployed", "--apply", "--output-format", format)
			if code != 1 || !bytes.Contains(out, []byte("release_shipped")) || bytes.Count(out, []byte("WORKSPACE_FAILURE")) < 2 || bytes.Contains(out, []byte("not_attempted")) {
				t.Fatalf("%s exit %d %s %s", format, code, out, stderr)
			}
			if format == "json" {
				var report struct {
					Actions []struct{ Status, Diagnostic string }
				}
				if err := json.Unmarshal(out, &report); err != nil || len(report.Actions) < 2 {
					t.Fatalf("%v %s", err, out)
				}
				for _, action := range report.Actions[:2] {
					if action.Status != "failed" || !strings.Contains(action.Diagnostic, "WORKSPACE_FAILURE") {
						t.Fatal(action)
					}
				}
			}
			for _, id := range tasks {
				if !bytes.Contains(out, []byte(id)) || format == "text" && !bytes.Contains(out, []byte("task "+id+"   failed")) {
					t.Fatal(string(out))
				}
			}
		})
	}
}
