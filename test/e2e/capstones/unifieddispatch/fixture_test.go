//go:build darwin || linux

package unifieddispatch

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type tools struct{ engine, relay string }

func buildTools(t *testing.T) tools {
	t.Helper()
	var result tools
	for name, destination := range map[string]*string{"unified-engine": &result.engine, "unified-relay": &result.relay} {
		path := filepath.Join(t.TempDir(), name)
		cmd := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", path, "./test/e2e/testdata/"+name)
		cmd.Dir = e2eutil.FindRepoRoot()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
		*destination = path
	}
	return result
}

type fixture struct {
	t             *testing.T
	pub           *e2eutil.PublicationFixture
	barrier       *e2eutil.EngineBarrier
	remote        string
	refStart      string
	ledger        string
	spool         string
	base          string
	tasks         []string
	engineOutcome *commandRun
}

func workflow() string {
	text := e2eutil.TwoStateGateWorkflow
	for _, state := range []string{"working", "gate_check"} {
		text = strings.Replace(text, " - {name: "+state+", executor_action: implement}", " - name: "+state+"\n   executor_action: implement\n   execution: {engine: codex, model: fixture-model}\n   prompt_template: |\n     UNIFIED_STATE="+state+"\n     Commit the state marker on the current branch.", 1)
	}
	return text
}

var unifiedEngineEnv = []string{"PATH", "TMPDIR", "LANG", "LC_ALL", "TERM", "UNIFIED_ENGINE_HELPER", "UNIFIED_ENGINE_SOCKET", "UNIFIED_ENGINE_MODE"}

func newFixture(t *testing.T, binaries tools, timeout string) *fixture {
	t.Helper()
	config := "max_concurrent: 2\ndefault_executor: codex\nexecution_timeout: " + timeout + "\ndispatch_interval: 1s\nexecutors:\n - {name: codex, adapter: codex, model: fixture-model, max_concurrent: 2, env_allowlist: [" + strings.Join(unifiedEngineEnv, ", ") + "]}\nworker: {poll_interval: 100ms, backoff_max: 200ms}\n"
	f := &fixture{t: t, pub: e2eutil.NewPublicationWorkspaceWithEngines(t, true, workflow(), "", config, unavailableFixtureEngines())}
	physicalRoot, err := filepath.EvalSymlinks(f.pub.Env.Root)
	if err != nil {
		t.Fatal(err)
	}
	f.pub.Env.Root = physicalRoot
	assertFixtureEnginePaths(t, f.pub, "codex", "pi", "claude", "opencode")
	for name, data := range e2eutil.TwoStateFixtureFiles() {
		e2eutil.WritePublicationFixture(t, filepath.Join(f.pub.Env.Root, name), data, 0600)
	}
	f.pub.Git("add", "go.mod", "answer.go", "answer_test.go")
	f.pub.Git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "buildable gate fixture")
	f.base = f.pub.Git("rev-parse", "HEAD")
	f.remote = e2eutil.AddPublicationRemote(t, f.pub)
	f.ledger = filepath.Join(f.pub.Observation, "remote-receives")
	e2eutil.WritePublicationFixture(t, filepath.Join(f.remote, "hooks", "post-receive"), "#!/bin/sh\ncat >> '"+f.ledger+"'\n", 0700)
	f.pub.Git("push", "origin", "HEAD:refs/heads/fixture-base")
	if data, err := os.ReadFile(f.ledger); err != nil || len(data) == 0 {
		t.Fatalf("remote receive positive control failed: %v", err)
	}
	f.refStart = f.remoteRefs()
	f.barrier = e2eutil.NewEngineBarrier(t, filepath.Join(f.pub.Observation, "exec.jsonl"))
	f.pub.ChildEnv = append(f.pub.ChildEnv, "UNIFIED_ENGINE_HELPER="+binaries.engine, "UNIFIED_ENGINE_SOCKET="+f.barrier.Address, "GOWORK=off", "GOPROXY=off", "GOSUMDB=off")
	executortest.WriteFakeEngine(t, filepath.Join(f.pub.Env.Root, "bin", "codex"), executortest.WithReadinessArgv("#!/bin/sh\nset -eu\nexec \"$UNIFIED_ENGINE_HELPER\" \"$@\"\n", "login", "status"))
	f.installRelay(binaries.relay)
	return f
}

func (f *fixture) installRelay(binary string) {
	f.t.Helper()
	dest := filepath.Join(f.pub.Env.Root, ".weft", "plugins", "weft-local")
	if err := os.MkdirAll(dest, 0700); err != nil {
		f.t.Fatal(err)
	}
	source := filepath.Join(e2eutil.FindRepoRoot(), "internal", "plugin", "bundled", "staged", "weft-local")
	if err := os.CopyFS(dest, os.DirFS(source)); err != nil {
		f.t.Fatal(err)
	}
	runtime := filepath.Join(dest, "bin", "weft-local")
	if err := os.Rename(runtime, runtime+".real"); err != nil {
		f.t.Fatal(err)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		f.t.Fatal(err)
	}
	pluginRoot, err := os.OpenRoot(dest)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = pluginRoot.Close() }()
	if err := pluginRoot.WriteFile("bin/weft-local", data, 0700); err != nil {
		f.t.Fatal(err)
	}
	f.spool = filepath.Join(f.pub.Observation, "providers")
	if err := os.MkdirAll(f.spool, 0700); err != nil {
		f.t.Fatal(err)
	}
	data, err = json.Marshal(map[string]string{"Binary": runtime + ".real", "Spool": f.spool})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(runtime+".json", data, 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) task(title string) string {
	f.t.Helper()
	object := e2eutil.ToolObject(f.t, f.pub.Env.MCP.CallTool("tasks", map[string]any{"action": "create", "project_id": f.pub.Project, "name": title, "description": "Run both work states and commit each state marker.", "acceptance_criteria": "Both state marker commits are retained on the named result branch.", "estimated_hours": 1}))
	id := e2eutil.StringField(f.t, object, "id")
	f.tasks = append(f.tasks, id)
	return id
}

func (f *fixture) dispatch(task, placement string) []byte {
	f.t.Helper()
	out, err := f.pub.CLI("tasks", "dispatch", task, "--placement", placement, "--executor", "codex", "--model", "fixture-model", "--root", f.pub.Env.Root)
	if err != nil {
		f.t.Fatalf("dispatch %s: %v\n%s", placement, err, out)
	}
	return out
}

func (f *fixture) next() *e2eutil.EngineObservation {
	f.t.Helper()
	deadline := time.NewTimer(e2eutil.WorkerTerminalTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	var outcome <-chan struct{}
	if f.engineOutcome != nil {
		outcome = f.engineOutcome.done
	}
	for {
		select {
		case event := <-f.barrier.Events:
			if event == nil {
				f.t.Fatal("engine receiver closed before observation")
			}
			return event
		case err := <-f.barrier.Errors:
			f.t.Fatalf("engine receiver: %v", err)
		case <-outcome:
			out, _ := os.ReadFile(f.engineOutcome.stdout)
			stderr, _ := os.ReadFile(f.engineOutcome.stderr)
			f.t.Fatalf("foreground returned before expected engine state boundary: %s\n%s", out, stderr)
		case <-tick.C:
			for _, task := range f.tasks {
				var status string
				err := f.pub.Env.DB.QueryRow("SELECT status FROM task_queue WHERE task_id=?", task).Scan(&status)
				if err == nil && (status == "completed" || status == "failed") {
					f.t.Fatalf("task settled before expected engine state boundary: %s", status)
				}
			}
		case <-deadline.C:
			f.t.Fatal("engine state boundary not reached")
		}
	}
}

func (f *fixture) release(event *e2eutil.EngineObservation) {
	f.t.Helper()
	if err := event.Continue(); err != nil {
		f.t.Fatalf("release engine state boundary: %v", err)
	}
}

func (f *fixture) remoteRefs() string {
	f.t.Helper()
	lines := strings.Split(f.pub.Git("ls-remote", "--refs", "origin"), "\n")
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func (f *fixture) assertRemote(receiveBaseline []byte) {
	f.t.Helper()
	if got := f.remoteRefs(); got != f.refStart {
		f.t.Fatalf("remote refs changed: before=%s after=%s", f.refStart, got)
	}
	got, err := os.ReadFile(f.ledger)
	if err != nil || string(got) != string(receiveBaseline) {
		f.t.Fatalf("remote receive ledger changed: %v", err)
	}
}

func (f *fixture) receiveBaseline() []byte {
	f.t.Helper()
	data, err := os.ReadFile(f.ledger)
	if err != nil {
		f.t.Fatal(err)
	}
	return data
}

func (f *fixture) waitCompleted(task string) {
	f.t.Helper()
	e2eutil.WorkerConcurrencyWait(f.t, "task did not complete", func() bool {
		var status string
		if err := f.pub.Env.DB.QueryRow("SELECT status FROM task_queue WHERE task_id=? ORDER BY created_at DESC,id DESC LIMIT 1", task).Scan(&status); err != nil {
			f.t.Fatal(err)
		}
		if status == "failed" {
			f.t.Fatalf("task failed: %v", e2eutil.ToolObject(f.t, f.pub.Env.MCP.CallTool("tasks", map[string]any{"action": "get", "task_id": task})))
		}
		return status == "completed"
	})
}

func (f *fixture) assertGates(task string) {
	f.t.Helper()
	rows, err := e2eutil.ReadGateEvaluationsMCP(f.pub.Env.MCP, task)
	if err != nil {
		f.t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].GateName != "acceptance_check" || rows[1].GateName != "verification" {
		f.t.Fatalf("gate roster/order=%+v", rows)
	}
	for _, row := range rows {
		if row.Attempt != 1 || row.ProgressID == "" {
			f.t.Fatalf("gate was not acknowledged exactly once: %+v", row)
		}
	}
	acceptance, verification := rows[0], rows[1]
	if acceptance.Outcome != executor.GateEvaluationOutcomeNotApplicable || acceptance.Passed ||
		acceptance.EvaluatedPass != nil || acceptance.PolicyAction != "continue" || len(acceptance.Violations) != 0 ||
		!strings.HasPrefix(acceptance.GateReason, "AC not evaluated.") {
		f.t.Fatalf("want an acknowledged non-passing acceptance skip: %+v", acceptance)
	}
	if verification.Outcome != executor.GateEvaluationOutcomePassed || !verification.Passed ||
		verification.EvaluatedPass == nil || !*verification.EvaluatedPass {
		f.t.Fatalf("verification must supply the evaluated pass: %+v", verification)
	}
}

func (f *fixture) assertBranch(branch string, observations []*e2eutil.EngineObservation) {
	f.t.Helper()
	if !strings.HasPrefix(branch, "refs/heads/") {
		f.t.Fatalf("result is not a named branch: %q", branch)
	}
	f.pub.Git("rev-parse", "--verify", branch)
	f.pub.Git("merge-base", "--is-ancestor", f.base, branch)
	var sequence []string
	for _, observation := range observations {
		if observation.Branch != branch {
			continue
		}
		sequence = append(sequence, observation.State+":"+observation.Phase)
		if observation.Phase == "committed" {
			f.pub.Git("merge-base", "--is-ancestor", observation.Head, branch)
			if got := f.pub.Git("show", branch+":state-"+observation.State+".txt"); got != observation.State+" completed" {
				f.t.Fatalf("result content=%q", got)
			}
		}
	}
	if strings.Join(sequence, ",") != "working:entered,working:committed,gate_check:entered,gate_check:committed" {
		f.t.Fatalf("actual exec order=%v", sequence)
	}
}

// Terminal references come from the real physical provider request, not from
// an engine self-label. The relay is corroboration, not the composed sink witness.
func (f *fixture) resultReferences() []*executor.WorkspaceResultRef {
	f.t.Helper()
	paths, err := filepath.Glob(filepath.Join(f.spool, "provider-*", "requests"))
	if err != nil {
		f.t.Fatal(err)
	}
	var refs []*executor.WorkspaceResultRef
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			f.t.Fatal(err)
		}
		reader := transport.NewReader(file)
		for {
			frame, err := reader.ReadFrame()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				_ = file.Close()
				f.t.Fatalf("complete relay frame required: %v", err)
			}
			var request transport.Request
			if err := json.Unmarshal(frame, &request); err != nil {
				f.t.Fatal(err)
			}
			if request.Method == "worker_complete" {
				var params struct{ Result executor.RunResult }
				if err := json.Unmarshal(request.Params, &params); err != nil || params.Result.WorkspaceResultRef == nil {
					f.t.Fatalf("terminal omitted real result branch: %v", err)
				}
				refs = append(refs, params.Result.WorkspaceResultRef)
			}
		}
		_ = file.Close()
	}
	return refs
}

type commandRun struct {
	cmd    *exec.Cmd
	done   chan struct{}
	err    error
	stdout string
	stderr string
	stop   sync.Once
}

func (f *fixture) start(args ...string) *commandRun {
	f.t.Helper()
	r := &commandRun{done: make(chan struct{}), stdout: filepath.Join(f.t.TempDir(), "stdout"), stderr: filepath.Join(f.t.TempDir(), "stderr")}
	out, err := os.Create(r.stdout)
	if err != nil {
		f.t.Fatal(err)
	}
	errs, err := os.Create(r.stderr)
	if err != nil {
		_ = out.Close()
		f.t.Fatal(err)
	}
	r.cmd = exec.Command(e2eutil.PublicationBinary(), args...)
	r.cmd.Dir, r.cmd.Env, r.cmd.Stdout, r.cmd.Stderr = f.pub.Env.Root, f.pub.ChildEnv, out, errs
	if err := r.cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	go func() { r.err = r.cmd.Wait(); _ = out.Close(); _ = errs.Close(); close(r.done) }()
	f.t.Cleanup(func() { r.Stop(f.t) })
	return r
}

func (r *commandRun) Stop(t *testing.T) {
	t.Helper()
	r.stop.Do(func() {
		select {
		case <-r.done:
			return
		default:
		}
		_ = r.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-r.done:
		case <-time.After(8 * time.Second):
			_ = r.cmd.Process.Kill()
			<-r.done
		}
	})
}

func (r *commandRun) wait(t *testing.T) (string, string, int) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(e2eutil.WorkerTerminalTimeout):
		t.Fatal("owned command did not return")
	}
	out, _ := os.ReadFile(r.stdout)
	errs, _ := os.ReadFile(r.stderr)
	code := 0
	if r.err != nil {
		var exit *exec.ExitError
		if !errors.As(r.err, &exit) {
			t.Fatal(r.err)
		}
		code = exit.ExitCode()
	}
	return string(out), string(errs), code
}
