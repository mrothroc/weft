//go:build unix

package workerpathcorrectness

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func object(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("JSON boundary: %v: %s", err, raw)
	}
	return v
}
func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func write(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	e2eutil.WorkerConcurrencyWrite(t, path, []byte(data), mode)
}

func transitionEnvelope(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnvWithBinary(t, e2eutil.PublicationBinary(), fixtureDelay, e2eutil.WorkerConfigYAML(), "WEFT_BUNDLED_PLUGIN_CACHE=", "WEFT_RUNTIME_DIR=")
	// Materialization above is by the selected real host. This reuses the real
	// extracted executable and shared handshake/framing, not an in-process server.
	write(t, filepath.Join(env.Root, "currency.md"), "<!-- weft:generated id=currency -->\ncurrent\n<!-- /weft:generated id=currency -->\n", 0600)
	write(t, filepath.Join(env.Root, "generate.sh"), "printf 'current\\n'\n", 0700)
	write(t, filepath.Join(env.Root, ".weft", "doc-generators.yaml"), "version: 1\ngenerators:\n  currency:\n    command: [sh, ./generate.sh]\n    description: fixture\n    target: currency.md\n    timeout: 5s\n", 0600)
	for _, args := range [][]string{{"init", "-q"}, {"add", "currency.md"}} {
		command := exec.Command("git", append([]string{"-C", env.Root}, args...)...)
		command.Env = e2eutil.BuildTestEnv(env.Home, env.DBPath, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(env.Home, "absent-gitconfig"))
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("synchronous docs fixture: %v %s", err, out)
		}
	}
	reader := e2eutil.NewWorkerConcurrencyReader(t, env)
	const wf = `process: {name: synchronous}
initial: pending
states: [{name: pending}, {name: done, terminal: true, terminal_kind: success}]
transitions: [{from: pending, to: [done]}]
gates: {docs_current: {}}
gate_bindings: [{transition: {from: pending, to: done}, gate: docs_current, auto: true}]
`
	sequence := 0
	call := func(evidence string) *plugin.Response {
		t.Helper()
		sequence++
		params, _ := json.Marshal(map[string]string{"workflow_yaml": wf, "from": "pending", "to": "done", "evidence_json": evidence})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		response, err := reader.Transport.Send(ctx, &plugin.Request{Type: transport.TypeRequest, RequestID: "transition-" + strconv.Itoa(sequence), Component: "workflows", Method: "transition", Params: params})
		if err != nil {
			var protocol *plugin.ProtocolError
			if errors.As(err, &protocol) {
				return &plugin.Response{Error: protocol}
			}
			t.Fatalf("real bundled stdio transport: %v", err)
		}
		if response == nil {
			t.Fatal("missing stdio envelope")
		}
		return response
	}
	refused := call(`{"bogus_field":1}`)
	if refused.Error == nil || refused.Error.Code != transport.ProtocolCodeInvalid || refused.Error.Details["error_kind"] != "malformed_evidence" {
		t.Errorf("structured synchronous refusal: %+v", refused)
	}
	admitted := call(`{}`)
	if admitted.Error != nil || object(t, admitted.Result)["passed"] != true {
		t.Errorf("same-session valid control: %+v", admitted)
	}
	t.Logf("not-worker-path stdio envelope: %+v", refused.Error)
}

func incapableBindings(t *testing.T) {
	for _, gate := range []string{"script_runner", "stochastic_evidence", "plan_structure", "design_completeness"} {
		t.Run(gate, func(t *testing.T) {
			f, _ := fixture(t, 42, "", false)
			path := filepath.Join(f.Env.Root, ".weft", "process.yaml")
			write(t, path, strings.ReplaceAll(e2eutil.PublicationWorkflow, "verification", gate), 0600)
			task := f.Env.CreateTask(t, f.Project, "unsupported binding", "LOCAL_WORKER_SUCCESS")
			result := e2eutil.ParseToolResult(t, f.Env.MCP.CallTool("daemon", map[string]any{"action": "enqueue", "task_id": task, "executor": "codex"}))
			if !result.IsError || len(result.Content) == 0 {
				t.Errorf("worker-incompatible gate %s admitted: %+v", gate, result)
			} else {
				for _, want := range []string{"worker_context_unsupported", gate, "working", "delivered", "provider="} {
					if !strings.Contains(result.Content[0].Text, want) {
						t.Errorf("refusal lacks %q: %+v", want, result)
					}
				}
			}
			if status, ok := f.Env.QueueStatus(t, task); ok {
				t.Errorf("refused binding wrote queue status %s", status)
			}
			rows, err := e2eutil.ReadGateEvaluationsMCP(f.Env.MCP, task)
			if err != nil || len(rows) != 0 {
				t.Errorf("refused binding audits=%+v err=%v", rows, err)
			}
			if _, err := os.Stat(filepath.Join(f.Observation, "engine-finished")); !os.IsNotExist(err) {
				t.Error("engine ran for refused binding")
			}
		})
	}
	// The same real served gate used by item 1 establishes callable support;
	// individual subtest selection remains independent.
	f, _ := fixture(t, 42, "", false)
	startPool(t, f)
	settle(t, f)
	if rows := audits(t, f); len(rows) != 1 || !rows[0].Passed {
		t.Errorf("supported gate control: %+v", rows)
	}
}

func durableCounts(t *testing.T, env *e2eutil.LocalWorkerEnv, project string) [3]int {
	t.Helper()
	obj := e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "list", "project_id": project, "limit": 100}))
	tasks, ok := obj["items"].([]any)
	if !ok {
		t.Fatalf("public tasks list: %v", obj)
	}
	counts := [3]int{len(tasks), 0, 0}
	for i, table := range []string{"work_sessions", "task_queue"} {
		// Names are fixed test-owned schema identifiers; all state is read-only.
		if err := env.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&counts[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	return counts
}

func invalidExecutor(t *testing.T) {
	f, _ := fixture(t, 42, "", false)
	before := durableCounts(t, f.Env, f.Project)
	result := e2eutil.ParseToolResult(t, f.Env.MCP.CallTool("daemon", map[string]any{"action": "enqueue", "prompt": "Commit the local result.", "project_id": f.Project, "executor": "missing-d2-engine"}))
	if !result.IsError || len(result.Content) == 0 {
		t.Errorf("invalid executor admitted: %+v", result)
	} else {
		for _, want := range []string{"unknown local executor", "missing-d2-engine", "codex"} {
			if !strings.Contains(result.Content[0].Text, want) {
				t.Errorf("executor refusal lacks %q: %+v", want, result)
			}
		}
	}
	after := durableCounts(t, f.Env, f.Project)
	if after != before {
		t.Errorf("invalid prompt durable effects: before=%v after=%v", before, after)
	}
	t.Logf("invalid executor durable counts: before=%v after=%v", before, after)
	valid := e2eutil.ToolObject(t, f.Env.MCP.CallTool("daemon", map[string]any{"action": "enqueue", "prompt": "Commit the local result.", "project_id": f.Project, "executor": "codex"}))
	if valid["status"] != "enqueued" {
		t.Fatalf("valid executor control: %v", valid)
	}
	created := durableCounts(t, f.Env, f.Project)
	if created[0] != after[0]+1 || created[1] != after[1]+1 || created[2] != after[2]+1 {
		t.Errorf("valid control counts=%v after=%v", created, after)
	}
	_, stop := e2eutil.AFStartWorkerWithBinary(t, e2eutil.PublicationBinary(), f.Env.Root, f.ChildEnv)
	e2eutil.WorkerConcurrencyWait(t, "valid prompt never reached real engine", func() bool { _, err := os.Stat(filepath.Join(f.Observation, "engine-finished")); return err == nil })
	stop()
}

func installPublicationWitness(t *testing.T, f *e2eutil.PublicationFixture) string {
	t.Helper()
	ledger := filepath.Join(f.Observation, "pr-commands")
	shim := filepath.Join(f.Env.Root, "bin", "gh")
	write(t, shim, "#!/bin/sh\nset -eu\nif [ \"$1\" = pr ]; then printf '%s\\n' \"$2\" >> '"+ledger+"'; fi\n", 0700)
	for _, action := range []string{"create", "delete"} {
		cmd := exec.Command(shim, "pr", action)
		cmd.Env = f.ChildEnv
		cmd.Dir = f.Env.Root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("publication witness control: %v %s", err, out)
		}
	}
	if read(t, ledger) != "create\ndelete\n" {
		t.Fatal("publication command observer lacks positive control")
	}
	return ledger
}

func guardedPi(t *testing.T) {
	repo := e2eutil.FindRepoRoot()
	// These existing table tests use synthetic measurements and never invoke pi,
	// even when the operator's opt-in was inherited by the outer test runner.
	cmd := exec.Command("go", "test", "-json", "-count=1", "-p", "1", "-parallel", "1", "./tools/check-guarded-pi", "-run", "^(TestPrerequisitesAndVisibleSkip|TestClassificationAndPolicy|TestPolicyObservationUsesSourceNotCredentialFile)$")
	cmd.Dir = repo
	cmd.Env = e2eutil.WithoutEnv(os.Environ(), "WEFT_PI_LOCAL_PROBE")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hermetic classifier cases: %v\n%s", err, out)
	}
	for _, name := range []string{"TestClassificationAndPolicy/pass", "TestClassificationAndPolicy/readable-workers", "TestClassificationAndPolicy/provider-absent", "TestPrerequisitesAndVisibleSkip/opt-in"} {
		found := false
		for _, line := range strings.Split(string(out), "\n") {
			var e struct{ Action, Test string }
			if json.Unmarshal([]byte(line), &e) == nil && e.Action == "pass" && e.Test == name {
				found = true
			}
		}
		if !found {
			t.Errorf("missing synthetic classifier terminal %s: %s", name, out)
		}
	}
	tool := filepath.Join(t.TempDir(), "check-guarded-pi")
	build := exec.Command("go", "build", "-o", tool, "./tools/check-guarded-pi")
	build.Dir = repo
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build hermetic tool: %v %s", err, out)
	}
	home, bin := t.TempDir(), t.TempDir()
	marker := filepath.Join(home, "launcher-called")
	for _, name := range []string{"pi", "pi-work"} {
		write(t, filepath.Join(bin, name), "#!/bin/sh\ntouch '"+marker+"'\nexit 97\n", 0700)
	}
	probe := exec.Command(tool)
	probe.Dir = repo
	probe.Env = e2eutil.BuildTestEnv(home, "", "PATH="+bin+":"+os.Getenv("PATH"), "WEFT_PI_LOCAL_PROBE=", "WEFT_PI_LOCAL_PROBE_MODEL=")
	actual, err := probe.CombinedOutput()
	want := "SKIP guarded-pi-local: WEFT_PI_LOCAL_PROBE=1 not set\n"
	if err != nil || string(actual) != want {
		t.Errorf("disabled tool: error=%v output=%q want=%q", err, actual, want)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Error("disabled tool invoked live launcher")
	}
	t.Logf("tool boundary: %s", actual)
}
