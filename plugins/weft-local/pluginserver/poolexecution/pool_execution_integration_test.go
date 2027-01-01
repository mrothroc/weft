//go:build unix

package poolexecution_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/core/timefmt"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	hostprocess "wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/nativecapture"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
	"wefthq.dev/weft/plugins/weft-local/workflow"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// poolHarnessRouter routes host daemon requests over the harness's real stdio
// framing to the registered plugin handlers.
type poolHarnessRouter struct {
	h      *servertest.WorkerHarness
	before *func(method string, params json.RawMessage)
	after  *func(method string, params json.RawMessage, resp *transport.Response)
}

func (r poolHarnessRouter) RouteDaemon(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	if r.before != nil && *r.before != nil {
		(*r.before)(req.Method, req.Params)
	}
	resp := r.h.Call(req.Method, req.Params)
	if r.after != nil && *r.after != nil {
		(*r.after)(req.Method, req.Params, &resp)
	}
	return &resp, nil
}

func (r poolHarnessRouter) invoke(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	resp, _ := r.RouteDaemon(ctx, &plugin.Request{Method: method, Params: params})
	if resp.Error != nil {
		return nil, resp.Error
	}
	return resp.Result, nil
}

// poolHarnessAuthority renews the captured grant through worker_renew.
type poolHarnessAuthority struct{ h *servertest.WorkerHarness }

func (poolHarnessAuthority) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}
func (a poolHarnessAuthority) RenewLease(ctx context.Context, _ executor.LeaseRef) (coreworker.LeaseRenewal, error) {
	resp := a.h.Call(coreproto.MethodWorkerRenew, coreproto.BindingFromContext(ctx))
	if resp.Error != nil {
		return coreworker.LeaseRenewal{}, coreproto.DecodeRenewalError(ctx, resp.Error)
	}
	var ack coreworker.LeaseRenewal
	err := json.Unmarshal(resp.Result, &ack)
	return ack, err
}

type poolRunSource struct {
	mu        sync.Mutex
	completes int
	failures  []string
	h         *servertest.WorkerHarness
	escalate  func(context.Context, string, executor.EscalationEvent) error
}

// RecordGateEvaluation writes the gate audit through the provider's
// worker_gate_evaluation, as the daemon worker's reporter does.
func (s *poolRunSource) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	if resp := s.h.Call(daemonproto.MethodWorkerGateEvaluation, daemonproto.WorkerGateEvaluationParams{WorkerExecutionBinding: coreproto.BindingFromContext(ctx), Record: record}); resp.Error != nil {
		return resp.Error
	}
	return nil
}

func (*poolRunSource) AckTask(context.Context, string) error                            { return nil }
func (*poolRunSource) Progress(context.Context, string, int, string) error              { return nil }
func (*poolRunSource) EnterWorkflowState(context.Context, string, string, string) error { return nil }
func (s *poolRunSource) Complete(context.Context, string, executor.RunResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completes++
	return nil
}
func (s *poolRunSource) Fail(_ context.Context, _ string, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = append(s.failures, reason)
	return nil
}
func (s *poolRunSource) Escalate(ctx context.Context, token string, e executor.EscalationEvent) error {
	if s.escalate != nil {
		return s.escalate(ctx, token, e)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = append(s.failures, fmt.Sprintf("escalate: %+v", e))
	return nil
}

// reportEscalationsOverProtocol opts into real provider creation without changing
// the reporting stubs used by the stage-settings tests. Capture is decoded before
// the harness can fill omitted binding fields or the provider normalizes options.
func (f *poolExecutionFixture) reportEscalationsOverProtocol() *[]coreproto.WorkerEscalateParams {
	var reports []coreproto.WorkerEscalateParams
	f.source.escalate = func(ctx context.Context, token string, event executor.EscalationEvent) error {
		binding := coreproto.BindingFromContext(ctx)
		if binding.Run == nil || binding.Lease == nil || binding.ExecutionID == "" || binding.Run.RunID != f.runID || binding.Lease.Token != token || binding.Lease.Generation == "" || event.TaskID != f.taskID {
			return fmt.Errorf("pool escalation is missing its captured execution binding: %+v", binding)
		}
		raw, err := json.Marshal(coreproto.WorkerEscalateParams{WorkerExecutionBinding: binding, LeaseToken: token, Event: event})
		if err != nil {
			return err
		}
		decoded, err := coreproto.DecodeWorkerEscalateParams(raw)
		if err != nil {
			return err
		}
		reports = append(reports, decoded)
		resp, err := f.router.RouteDaemon(ctx, &plugin.Request{Method: coreproto.MethodWorkerEscalate, Params: raw})
		if err != nil {
			return err
		}
		_, err = daemonproto.DecodeDaemonResponse(coreproto.MethodWorkerEscalate, resp)
		return err
	}
	return &reports
}

type poolPassingGates struct{}

func (poolPassingGates) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	result := &gate.RunResult{Accepted: true}
	for _, name := range names {
		result.Results = append(result.Results, gate.GateResult{GateName: name, Passed: true})
	}
	return result, nil
}

// poolExecutionFixture is one real pool acquisition: host dispatch preparation
// and protocol enqueue, the plugin's queue grant to a registered worker, and the
// shared RunOnce seam with the per-acquisition pool capability factory. Native
// engines are fixture executables; nothing manually attaches a RunState writer.
type poolExecutionFixture struct {
	h           *servertest.WorkerHarness
	root        string
	capture     string
	registry    *iexecutor.ExecutorRegistry
	router      poolHarnessRouter
	runID       string
	source      *poolRunSource
	beforeCall  func(n int)
	engine      executor.RuntimeEngine
	taskStatus  string
	taskID      string
	preEnqueue  func(*poolExecutionFixture)
	hydration   *dispatch.DispatchDeps
	prompts     coreworker.PromptContextExtractor
	beforeRoute func(method string, params json.RawMessage)
	observed    coreworker.RunObservation
	afterRoute  func(method string, params json.RawMessage, resp *transport.Response)
}

func poolGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, data)
	}
}

func newPoolExecutionFixture(t *testing.T, workflow string, engines []iexecutor.ExecutorConfig, defaults executor.ExecutionSettingsSnapshot, options map[string]string) *poolExecutionFixture {
	t.Helper()
	return newPoolExecutionFixtureWith(t, &poolExecutionFixture{}, workflow, engines, defaults, options)
}

// newPoolExecutionFixtureWith fills f, honouring a preset task status, before
// the host enqueues.
func newPoolExecutionFixtureWith(t *testing.T, f *poolExecutionFixture, workflow string, engines []iexecutor.ExecutorConfig, defaults executor.ExecutionSettingsSnapshot, options map[string]string) *poolExecutionFixture {
	t.Helper()
	h := servertest.NewWorkerHarness(t)
	f.h, f.root, f.router, f.source = h, h.Root, poolHarnessRouter{h, &f.beforeRoute, &f.afterRoute}, &poolRunSource{h: h}
	// The served artifact hook contract, as the stdio server registers it.
	pluginserver.RegisterTaskAdhocHandlers(h.Registry, h.Plugin)
	poolGit(t, f.root, "init", "-q")
	poolGit(t, f.root, "config", "user.name", "Fixture")
	poolGit(t, f.root, "config", "user.email", "fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(f.root, ".gitignore"), []byte("test.db*\n.weft/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "README.md"), []byte("fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	poolGit(t, f.root, "add", ".")
	poolGit(t, f.root, "commit", "-qm", "initial")
	// One shared recorder serves both engine lookups, so invocations keep one
	// global number; the body answers as codex (argv starts with exec) or pi.
	binary, capture := nativecapture.NewNativeCapture(t, `if [ -f "$WEFT_NATIVE_CAPTURE/effect-$n" ]; then . "$WEFT_NATIVE_CAPTURE/effect-$n"; fi
if [ "$1" = exec ]; then
 session=author-session
 if [ -f "$WEFT_NATIVE_CAPTURE/session-$n" ]; then session=$(cat "$WEFT_NATIVE_CAPTURE/session-$n"); fi
 printf '{"type":"thread.started","thread_id":"%s"}\n' "$session"
 printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"stage-output"}}' '{"type":"turn.completed"}'
else
 session=''; model=''
 while [ "$#" -gt 0 ]; do
  case "$1" in --session) session="$2"; shift;; --model) model="$2"; shift;; esac
  shift
 done
 if [ -n "$session" ]; then
  if [ ! -s "$session" ]; then printf '{"type":"session","version":3,"id":"review-session-%s","timestamp":"2026-10-20T00:00:00.000Z","cwd":"%s"}\n' "$n" "$PWD" > "$session"; fi
  printf '{"type":"model_change","provider":"fixture","modelId":"%s"}\n' "${model%:*}" >> "$session"
 fi
 `+executortest.PiStreamScript(executortest.PiSuccess("review-output"))+`fi
`)
	f.capture = capture
	f.registry = iexecutor.NewExecutorRegistry()
	builtins.Register(f.registry, builtins.Options{Surface: builtins.SurfaceWorker, Verbosity: executor.VerbosityQuiet, LookPath: func(name string) (string, error) { return binary, nil }})
	if err := f.registry.LoadFromConfig(engines); err != nil {
		t.Fatal(err)
	}
	if f.preEnqueue != nil {
		f.preEnqueue(f)
	}
	f.enqueue(t, workflow, defaults, options)
	return f
}

// enqueue prepares a prompt dispatch on the host and submits it through the
// protocol enqueuer to the plugin's real enqueue handler.
func (f *poolExecutionFixture) enqueue(t *testing.T, workflow string, defaults executor.ExecutionSettingsSnapshot, options map[string]string) {
	t.Helper()
	h := f.h
	project, err := service.NewProjectService(h.Store).Create(t.Context(), model.CreateProject{Name: "pool execution"})
	if err != nil {
		t.Fatal(err)
	}
	def, err := coreprocess.ParseProcessYAML([]byte(workflow))
	if err != nil {
		t.Fatal(err)
	}
	provider := hostprocess.NewProcessProviderFromMap(map[string][]byte{def.Name: []byte(workflow)})
	resolver, err := hostprocess.NewProcessResolver(t.Context(), f.root, provider)
	if err != nil {
		t.Fatal(err)
	}
	enqueuer := mcp.NewProtocolEnqueuer(f.router.invoke, f.registry.InventoryNames)
	creator := poolTaskCreator{h: h, status: f.taskStatus, created: &f.taskID}
	if creator.status == "" {
		creator.status = string(model.TaskStatusTodo)
	}
	svc := dispatch.NewService(dispatch.Deps{ProjectRoot: f.root, ProcessResolver: resolver, Enqueuer: enqueuer, TaskCreator: creator, Hydration: f.hydration})
	prepared, err := svc.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "pool execution fixture", ProjectID: project.ID, Executor: "native", Workflow: def.Name, ExecutorOptions: options}, dispatch.ConfigSnapshot{ExecutorDefaults: defaults})
	if err != nil {
		t.Fatalf("host pool preparation refused: %v", err)
	}
	defer prepared.FinalizeSession(t.Context())
	if _, err = prepared.Submit(t.Context()); err != nil {
		t.Fatalf("pool submission refused: %v", err)
	}
}

type poolTaskCreator struct {
	h       *servertest.WorkerHarness
	status  string
	created *string
}

func (c poolTaskCreator) CreateTask(ctx context.Context, projectID, title, description, priority string) (string, error) {
	task, err := c.h.TaskSvc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: title, Description: description, Status: c.status})
	if err != nil {
		return "", err
	}
	*c.created = task.ID
	return task.ID, nil
}

// run registers the executing worker, takes the queue grant and its completion
// lock, then executes the acquisition once through the pool composition.
func (f *poolExecutionFixture) run(t *testing.T) error {
	t.Helper()
	h := f.h
	servertest.MustResultBytes(t, h.Call(daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{Engines: f.registry.InventoryNames(), WorkerID: servertest.WorkerID, MaxParallel: 1, Labels: map[string]string{coreworker.ProjectRootLabel: f.root}}}))
	raw := servertest.MustResultBytes(t, h.Call(coreproto.MethodWorkerLease, coreproto.WorkerLeaseParams{RunContractVersion: daemonproto.RunContractVersion}))
	wire, err := coreproto.DecodeWorkerLease(raw)
	if err != nil {
		t.Fatal(err)
	}
	lease := wire.ToTaskLease()
	if lease.Run.Placement != "pool" || lease.Workflow == nil {
		t.Fatalf("not a pool workflow grant: %+v", lease.Run)
	}
	f.runID, f.taskID = lease.Run.RunID, lease.TaskID
	servertest.MustResultBytes(t, h.Call(daemonproto.MethodDaemonLock, daemonproto.LockParams{TaskID: lease.TaskID, LockerID: servertest.WorkerID}))
	servertest.MustResultBytes(t, h.Call(daemonproto.MethodWorkerAck, daemonproto.LeaseTokenParams{LeaseToken: lease.LeaseToken}))
	workspaces, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(workspaces, 0700); err != nil {
		t.Fatal(err)
	}
	provisioner, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: workspaces, SourceRoot: f.root})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	base := runcomposition.EngineFactoryFromRegistry(f.registry)
	factory := func(name string) (executor.RuntimeEngine, error) {
		calls++
		if f.beforeCall != nil {
			f.beforeCall(calls)
		}
		if f.engine != nil {
			return f.engine, nil
		}
		return base(name)
	}
	// The selected owner's static declaration check is runcomposition's own
	// concern; here the plugin's served artifact_hook_contract is authoritative.
	prompts := f.prompts
	if prompts == nil {
		prompts = coreworker.DefaultPromptContextExtractor()
	}
	caps := runcomposition.Capabilities{Gates: poolPassingGates{}, Prompts: prompts, ArtifactContract: func(context.Context) error { return nil }}
	config := coreworker.RunOnceConfig{CapabilityFactory: caps.PoolCapabilityFactory(runcomposition.PoolCallFromRouter(f.router)), Reporter: f.source, Provisioner: provisioner, EngineFactory: factory, Gates: caps.Gates, PromptContextExtractor: caps.Prompts}
	f.observed, err = coreworker.NewRunOnceExecutor(config).RunOnce(t.Context(), coreworker.RunInput{Lease: lease, Authority: poolHarnessAuthority{h}, RenewalCadence: time.Second, NextSequence: 1})
	return err
}

func (f *poolExecutionFixture) argv(t *testing.T, n int) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.capture, fmt.Sprintf("%d.argv", n)))
	if err != nil {
		t.Fatalf("missing invocation %d: %v", n, err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

func (f *poolExecutionFixture) grant(t *testing.T, n int) string {
	t.Helper()
	snapshot := gitfixture.ReadManagedSnapshot(t, f.root, nativecapture.CaptureFile(f.capture, n, "git"))
	encoded, err := json.Marshal(snapshot.LeaseWriteDirectories())
	if err != nil {
		t.Fatal(err)
	}
	return "sandbox_workspace_write.writable_roots=" + string(encoded)
}

// record reopens the source project's daemon.db, independent of the writer.
func (f *poolExecutionFixture) record(t *testing.T) executor.RunState {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var data []byte
	if err = db.QueryRowContext(t.Context(), `SELECT state_json FROM run_states WHERE run_id=?`, f.runID).Scan(&data); err != nil {
		t.Fatalf("pool run state not durable: %v", err)
	}
	var state executor.RunState
	if err = json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func assertPoolArgv(t *testing.T, got, want []string) {
	t.Helper()
	want = withPoolDocsMCPOverride(t, want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv=%q\nwant=%q", got, want)
	}
}

// withPoolDocsMCPOverride resolves the running engine binary and returns the
// managed expected argv with the shared docs-only MCP override merged in.
func withPoolDocsMCPOverride(t *testing.T, want []string) []string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	return executortest.CodexDocsOnlyMCPOverride(t, binary, want)
}

const poolAffinityWorkflow = `process: {name: pool-execution, version: "1"}
initial: design
states:
 - {name: design, executor_action: compose, execution: {model: design-model, options: {effort: high}, session_affinity: design}}
 - {name: implement, executor_action: apply, execution: {model: implement-model, options: {effort: medium}, session_affinity: design}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: design, to: [implement]}
 - {from: implement, to: [done]}
`

var poolCodexEngines = []iexecutor.ExecutorConfig{{Name: "native", Adapter: "codex", Model: "base-model", MaxConcurrent: 1}, {Name: "aux", Adapter: "pi", Model: "pi-base", MaxConcurrent: 1}}
var poolCodexDefaults = executor.ExecutionSettingsSnapshot{"native": {Adapter: "codex", Model: "base-model"}, "aux": {Adapter: "pi", Model: "pi-base"}}

// TestPoolCodexAffinityGoldenArgv: a pool run of design(codex) -> two
// independent reviewers -> implement(codex, session_affinity=design). The
// design invocation and the implementation's resume of the design session are
// literal goldens, the resume re-passing the implementation stage's model and
// effort; the design session is durable in the source daemon.db before the
// implementation engine is created. Each reviewer (one on another engine, one
// on the author's engine) gets its own principal and native session and never
// the author's anchor.
func TestPoolCodexAffinityGoldenArgv(t *testing.T) {
	workflow := strings.Replace(poolAffinityWorkflow, " - {name: implement,", " - {name: review_other, executor_action: inspect, execution: {engine: aux, model: pi-review:high, independent_of: design}}\n - {name: review_same, executor_action: inspect, execution: {model: review-model, options: {effort: low}, independent_of: design}}\n - {name: implement,", 1)
	workflow = strings.Replace(workflow, " - {from: design, to: [implement]}", " - {from: design, to: [review_other]}\n - {from: review_other, to: [review_same]}\n - {from: review_same, to: [implement]}", 1)
	f := newPoolExecutionFixture(t, workflow, poolCodexEngines, poolCodexDefaults, nil)
	if err := os.WriteFile(filepath.Join(f.capture, "session-3"), []byte("codex-review-session"), 0600); err != nil {
		t.Fatal(err)
	}
	f.beforeCall = func(n int) {
		if n != 4 {
			return
		}
		state := f.record(t)
		if state.AffinitySessions["design"].SessionID != "author-session" || len(state.StageVisits) != 3 || state.StageVisits[0].Status != "complete" {
			t.Errorf("design session not durable before implementation: %+v", state)
		}
	}
	if err := f.run(t); err != nil {
		t.Fatalf("pool run failed: %v (failures=%v)", err, f.source.failures)
	}
	assertPoolArgv(t, f.argv(t, 1), []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "design-model", "-c", `model_reasoning_effort="high"`, "-c", f.grant(t, 1), "--json", "-"})
	assertPoolArgv(t, f.argv(t, 4), []string{"exec", "resume", "author-session", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "implement-model", "-c", `model_reasoning_effort="medium"`, "-c", f.grant(t, 4), "--json", "-"})
	if f.source.completes != 1 {
		t.Fatalf("completes=%d failures=%v", f.source.completes, f.source.failures)
	}
	state := f.record(t)
	if len(state.AffinitySessions) != 1 || state.AffinitySessions["design"].SessionID != "author-session" || state.AffinitySessions["design"].Principal != servertest.WorkerID || state.Context.AuthorRef != servertest.WorkerID {
		t.Fatalf("a reviewer changed the author anchor: %+v", state.AffinitySessions)
	}
	if len(state.StageVisits) != 4 {
		t.Fatalf("visits: %+v", state.StageVisits)
	}
	for i, want := range []struct{ stage, session string }{{"review_other", "review-session-2"}, {"review_same", "codex-review-session"}} {
		review := state.StageVisits[i+1]
		if review.Stage != want.stage || review.Anchor != "" || review.IndependentOf != "design" || review.Session.SessionID != want.session || review.ActorRef == "" || review.ActorRef == servertest.WorkerID || review.Session.Principal != review.ActorRef {
			t.Fatalf("reviewer visit not independent: %+v", review)
		}
	}
	if state.StageVisits[1].ActorRef == state.StageVisits[2].ActorRef {
		t.Fatalf("reviewers shared a principal: %s", state.StageVisits[1].ActorRef)
	}
	if implement := state.StageVisits[3]; implement.Anchor != "design" || implement.Session.SessionID != "author-session" || implement.ActorRef != servertest.WorkerID || implement.Output.Digest == "" {
		t.Fatalf("implementation did not continue the author: %+v", implement)
	}
}

// TestPoolStageSettingsWithoutAffinity: with no affinity declared anywhere, each
// stage's engine, model and options reach the adapter through the plugin
// enqueue adapter and queue payload, in precedence frozen defaults, then the
// baseline engine's dispatch options, then the stage. Another engine does not
// inherit the baseline's model or options, and every visit starts a fresh
// session.
func TestPoolStageSettingsWithoutAffinity(t *testing.T) {
	workflow := `process: {name: pool-execution, version: "1"}
initial: draft
states:
 - {name: draft, executor_action: compose, execution: {model: draft-model, options: {effort: high}}}
 - {name: check, executor_action: inspect, execution: {engine: aux, model: pi-check:low}}
 - {name: finish, executor_action: apply, execution: {}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: draft, to: [check]}
 - {from: check, to: [finish]}
 - {from: finish, to: [done]}
`
	defaults := executor.ExecutionSettingsSnapshot{"native": {Adapter: "codex", Model: "frozen-base", Options: map[string]string{"effort": "medium"}}, "aux": {Adapter: "pi", Model: "pi-frozen"}}
	f := newPoolExecutionFixture(t, workflow, poolCodexEngines, defaults, map[string]string{"effort": "xhigh"})
	if err := os.WriteFile(filepath.Join(f.capture, "session-3"), []byte("finish-session"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.run(t); err != nil {
		t.Fatalf("pool run failed: %v (failures=%v)", err, f.source.failures)
	}
	assertPoolArgv(t, f.argv(t, 1), []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "draft-model", "-c", `model_reasoning_effort="high"`, "-c", f.grant(t, 1), "--json", "-"})
	check := f.argv(t, 2)
	if len(check) < 7 {
		t.Fatalf("pi argv: %q", check)
	}
	assertPoolArgv(t, check[:7], []string{"--mode", "json", "--model", "pi-check:low", "--session", check[5], "--"})
	assertPoolArgv(t, f.argv(t, 3), []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "frozen-base", "-c", `model_reasoning_effort="xhigh"`, "-c", f.grant(t, 3), "--json", "-"})
	state := f.record(t)
	if len(state.AffinitySessions) != 0 || len(state.StageVisits) != 3 {
		t.Fatalf("settings-only run recorded affinity: %+v", state)
	}
	sessions := map[string]bool{}
	for _, visit := range state.StageVisits {
		if visit.Anchor != "" || visit.Session.SessionID == "" || sessions[visit.Session.SessionID] {
			t.Fatalf("visit reused or lacked a session: %+v", visit)
		}
		sessions[visit.Session.SessionID] = true
	}
}

// stockDesignPoolFixture enqueues the stock software-engineering workflow from
// its design stage for a task in needs_design, with the stock workflow as the
// project's definition. The first engine invocation writes every declared
// design section and exits.
// A design-only fixture runs just the stock design stage, verbatim, then
// arrives at a terminal state, so its run spends no reviewer invocation; the
// hook's lifecycle still follows the stock project definition.
func stockDesignPoolFixture(t *testing.T, designOnly bool) (*poolExecutionFixture, *coreprocess.ProcessDefinition) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := sdlccontract.MustRead("software-engineering")
	def, err := coreprocess.ParseProcessYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	stock := strings.Replace(string(raw), "\ninitial: todo\n", "\ninitial: needs_design\n", 1)
	if stock == string(raw) {
		t.Fatal("stock workflow initial state moved; update the fixture")
	}
	if designOnly {
		text := string(raw)
		start := strings.Index(text, "\n  - name: needs_design\n")
		end := strings.Index(text, "\n  - name: design_ready\n")
		if start < 0 || end < start {
			t.Fatal("stock design stage moved; update the fixture")
		}
		stock = fmt.Sprintf("process: {name: %s, version: %q}\nstates:%s\n  - {name: done, terminal: true, terminal_kind: success}\ninitial: needs_design\ntransitions:\n  - {from: needs_design, to: [done]}\n", def.Name, def.Version, text[start:end])
	}
	f := &poolExecutionFixture{taskStatus: "needs_design"}
	f.preEnqueue = func(f *poolExecutionFixture) {
		// Each body follows the stock prompt's own format example for that
		// section, with substantive prose around its nested tags.
		examples := map[string]string{}
		for _, match := range regexp.MustCompile("(?s)```artifact:([a-z_]+)\n(.*?)\n```").FindAllStringSubmatch(def.States["needs_design"].PromptTemplate, -1) {
			if _, seen := examples[match[1]]; !seen {
				examples[match[1]] = match[2]
			}
		}
		filler := strings.Repeat("Requirements and security boundaries are verified by positive, negative and mutation controls. ", 40)
		var effect strings.Builder
		effect.WriteString("mkdir -p .weft/artifacts\n")
		for _, out := range def.States["needs_design"].Outputs {
			example, ok := examples[out.Name]
			if !ok {
				t.Fatalf("stock prompt has no format example for %s", out.Name)
			}
			body := strings.ReplaceAll(filler+"\n"+example+"\n"+filler, "'", "")
			fmt.Fprintf(&effect, "printf '%%s' '%s' > '%s'\n", body, out.Path)
		}
		if err := os.WriteFile(filepath.Join(f.capture, "effect-1"), []byte(effect.String()), 0600); err != nil {
			t.Fatal(err)
		}
	}
	newPoolExecutionFixtureWith(t, f, stock, poolCodexEngines, poolCodexDefaults, nil)
	// The project's lifecycle definition, read by the hook at run time.
	if err := os.MkdirAll(filepath.Join(f.root, ".weft", "workflows"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, ".weft", "workflows", "default.yaml"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return f, def
}

// TestPoolArtifactRefusalRollsBack: the hook's definitive refusal under pool
// authority (an existing draft by another author) rolls its effects back and
// reaches the runner as the typed reason. The failed visit is closed as
// aborted, keeping its journaled intent and never a completed output, before
// the single terminal report.
func TestPoolArtifactRefusalRollsBack(t *testing.T) {
	f, _ := stockDesignPoolFixture(t, true)
	ctx := t.Context()
	foreign, err := service.NewDesignService(f.h.Store).Create(ctx, model.CreateDesign{TaskID: f.taskID, Content: "foreign draft", Author: "another-author"})
	if err != nil {
		t.Fatal(err)
	}
	err = f.run(t)
	if err == nil || !strings.Contains(err.Error(), "ARTIFACT_REVISION_CONFLICT") {
		t.Fatalf("refusal did not reach the runner typed: %v (failures=%v)", err, f.source.failures)
	}
	design, err := f.h.Store.GetDesignByTaskID(ctx, f.taskID)
	if err != nil || design.ID != foreign.ID || design.Author != "another-author" || design.Content != foreign.Content {
		t.Fatalf("refused publication changed the stored design: %+v %v", design, err)
	}
	task, err := f.h.Store.GetTask(ctx, f.taskID)
	if err != nil || task.Status == "design_ready" {
		t.Fatalf("refused publication moved the lifecycle: %+v %v", task, err)
	}
	if reviews, err := f.h.Store.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: f.taskID}); err != nil || len(reviews) != 0 {
		t.Fatalf("refused publication recorded a review: %d %v", len(reviews), err)
	}
	// The failed visit is closed as aborted, through the provider-fenced
	// writer while the grant is live, before the single terminal report.
	visits := f.record(t).StageVisits
	if len(visits) != 1 || visits[0].Status != "aborted" || visits[0].Termination == nil || visits[0].Termination.Reason == "" || visits[0].Output.Digest == "" && visits[0].Output.Reference == "" {
		t.Fatalf("refused visit not closed as aborted with its intent kept: %+v", visits)
	}
	if _, err := executor.ParseArtifactIntent(visits[0].Output); err != nil {
		t.Fatalf("aborted visit lost its journaled intent: %v", err)
	}
	if f.source.completes != 0 || len(f.source.failures) != 1 {
		t.Fatalf("terminal reports: completes=%d failures=%v", f.source.completes, f.source.failures)
	}
}

// TestPoolNeedsDesignReviewAndImplementation runs the stock design path under
// pool authority in one run. The design stage publishes through the same
// plugin artifact hook: the stored design's author is the executing registered
// worker, structural review stays pending, the lifecycle moves to design_ready,
// the claim and lock stay with the worker, and the acknowledged receipt is the
// completed visit's output. Every prepare and publish is journaled as its
// visit's exact intent, through the required sink, before the provider sees
// it. The independent reviewer then reads the exact stored design under its
// own principal and session and attests through the same hook; approval
// precedes implementation, which resumes the author's session. The design
// publication's reply is lost after commit and resolved by one read-only
// inspection of its exact receipt; receipts commit with every effect and stay
// inspectable after the run, a replay takes no fresh effect, and a changed
// input under the same key is refused.
func TestPoolNeedsDesignReviewAndImplementation(t *testing.T) {
	f, _ := stockDesignPoolFixture(t, false)
	f.prompts = poolAttestationPrompts{workflow.NewPromptContextExtractor()}
	ctx := t.Context()
	if err := os.WriteFile(filepath.Join(f.capture, "session-2"), []byte("review-session"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.capture, "effect-2"), []byte("mkdir -p .weft/artifacts\ncp \"$WEFT_NATIVE_CAPTURE/verdict.json\" .weft/artifacts/design-verdict.json\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.capture, "effect-3"), []byte("printf implemented > README.md\ngit -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam implemented\n"), 0600); err != nil {
		t.Fatal(err)
	}
	journaled := map[string]int{}
	f.beforeRoute = func(method string, params json.RawMessage) {
		if method != daemonproto.MethodWorkerArtifact {
			return
		}
		_, sent, err := daemonproto.DecodeWorkerArtifactParams(params)
		if err != nil {
			t.Errorf("worker_artifact: %v", err)
			return
		}
		if sent.Phase == "read" {
			// The planner's exact read of the stored design is not journaled.
			return
		}
		visits := f.record(t).StageVisits
		last := visits[len(visits)-1]
		r, err := executor.ParseArtifactIntent(last.Output)
		if err != nil || last.Status != "in_flight" || r.OperationKey != sent.OperationKey || r.InputDigest != sent.InputDigest {
			t.Errorf("%s %s sent without its durable intent: %+v %v", last.Stage, sent.Phase, last, err)
			return
		}
		journaled[last.Stage+"/"+sent.Phase]++
	}
	f.beforeCall = func(n int) {
		switch n {
		case 2:
			// The design stage's publication, as it stands before the reviewer.
			design, err := f.h.Store.GetDesignByTaskID(ctx, f.taskID)
			if err != nil {
				t.Errorf("pool design stage stored nothing: %v", err)
				return
			}
			if design.Author != servertest.WorkerID || design.Status != string(model.DesignStatusDraft) {
				t.Errorf("design author/status: %+v", design)
			}
			rows, err := f.h.Store.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: f.taskID})
			if err != nil || len(rows) == 0 {
				t.Errorf("structural review not recorded: %v", err)
				return
			}
			task, err := f.h.Store.GetTask(ctx, f.taskID)
			if err != nil || task.ClaimedBy != servertest.WorkerID || task.LockedBy != servertest.WorkerID || task.Status != "design_ready" {
				t.Errorf("lifecycle/claim after publication: %+v %v", task, err)
			}
			visits := f.record(t).StageVisits
			var output struct{ Data executor.ArtifactStageOutput }
			if len(visits) != 1 || visits[0].Stage != "needs_design" || visits[0].Status != "complete" || json.Unmarshal([]byte(visits[0].Output.Content), &output) != nil {
				t.Errorf("design visit acknowledgment absent: %+v", visits)
				return
			}
			if ack := output.Data.Receipt; ack.Binding.Actor != servertest.WorkerID || ack.Review != "pending" || !ack.LifecycleSatisfied || !ack.LifecycleAcknowledged || ack.StoredRef != design.ID {
				t.Errorf("publication acknowledgment: %+v", ack)
			}
			data, _ := json.Marshal(map[string]any{"version": 1, "stored_ref": design.ID, "revision": executor.ArtifactDigest([]string{design.ID, timefmt.Format(design.UpdatedAt), design.Content, design.Author, design.Status}), "structural_review_id": rows[len(rows)-1].ID, "verdict": "APPROVED", "findings": []any{}})
			if err = os.WriteFile(filepath.Join(f.capture, "verdict.json"), data, 0600); err != nil {
				t.Error(err)
			}
		case 3:
			d, err := f.h.Store.GetDesignByTaskID(ctx, f.taskID)
			if err != nil {
				t.Errorf("implementation without design: %v", err)
				return
			}
			a, err := f.h.Store.GetLatestDesignAttestation(ctx, d.ID)
			if err != nil || a.Verdict != "APPROVED" || a.ReviewerID == d.Author || a.ReviewerID == servertest.WorkerID {
				t.Errorf("implementation before independent approval: %+v %v", a, err)
			}
		}
	}
	// The design publication's reply is lost after the provider committed; one
	// read-only inspection resolves it from the exact receipt, never a resend.
	var publish json.RawMessage
	sends, inspections := map[string]int{}, 0
	f.afterRoute = func(method string, params json.RawMessage, resp *transport.Response) {
		switch method {
		case daemonproto.MethodWorkerArtifactInspect:
			inspections++
		case daemonproto.MethodWorkerArtifact:
			_, r, err := daemonproto.DecodeWorkerArtifactParams(params)
			if err != nil {
				return
			}
			sends[r.Binding.Stage+"/"+r.Phase]++
			if r.Binding.Stage == "needs_design" && r.Phase == "publish" && publish == nil && resp.Error == nil {
				publish = append(json.RawMessage(nil), params...)
				*resp = transport.Response{Type: resp.Type, RequestID: resp.RequestID, Error: &transport.ProtocolError{Code: transport.ProtocolCodeTimeout, Message: "reply lost after commit"}}
			}
		}
	}
	err := f.run(t)
	var handled *executor.HandledRunError
	if err != nil && !errors.As(err, &handled) {
		t.Fatalf("pool run: %v", err)
	}
	if sends["needs_design/prepare"] != 1 || sends["needs_design/publish"] != 1 || inspections != 1 || publish == nil {
		t.Fatalf("lost reply was not resolved by one inspection: sends=%v inspections=%d err=%v failures=%v", sends, inspections, err, f.source.failures)
	}
	var receipts int
	if err := f.h.Store.DB().QueryRowContext(ctx, `SELECT count(*) FROM adhoc_task_receipts WHERE kind='pool_artifact' AND task_id=?`, f.taskID).Scan(&receipts); err != nil || receipts != 5 {
		t.Fatalf("pool receipts (design and review prepare and publish, the reviewer's source read): %d %v", receipts, err)
	}
	if n := len(f.argvFiles(t)); n < 3 {
		t.Fatalf("pool run stopped after %d invocations: err=%v failures=%v", n, err, f.source.failures)
	}
	for _, key := range []string{"needs_design/prepare", "needs_design/publish", "design_ready/prepare", "design_ready/publish"} {
		if journaled[key] != 1 {
			t.Fatalf("intents journaled: %v", journaled)
		}
	}
	sunk := 0
	for _, receipt := range f.observed.Events {
		if receipt.Event != nil && receipt.Event.Kind == "run_state_mutation" && strings.Contains(string(receipt.Event.Payload), `"kind":"artifact_intent"`) {
			sunk++
		}
	}
	if sunk != len(journaled) {
		t.Fatalf("artifact intents through the required sink: %d of %d", sunk, len(journaled))
	}
	review, implement := f.argv(t, 2), f.argv(t, 3)
	if len(review) < 2 || review[1] == "resume" {
		t.Fatalf("reviewer resumed a session: %q", review)
	}
	if len(implement) < 3 || implement[1] != "resume" || implement[2] != "author-session" {
		t.Fatalf("implementation did not resume the author session: %q", implement)
	}
	state := f.record(t)
	if state.AffinitySessions["needs_design"].SessionID != "author-session" || state.AffinitySessions["needs_design"].Principal != servertest.WorkerID {
		t.Fatalf("reviewer changed the author anchor: %+v", state.AffinitySessions)
	}
	visit := state.StageVisits[1]
	if visit.Stage != "design_ready" || visit.Status != "complete" || visit.Session.SessionID != "review-session" || visit.ActorRef == servertest.WorkerID || visit.Anchor != "" {
		t.Fatalf("reviewer visit: %+v", visit)
	}
	task, err := f.h.Store.GetTask(ctx, f.taskID)
	if err != nil || task.ClaimedBy != servertest.WorkerID || task.LockedBy != servertest.WorkerID {
		t.Fatalf("reviewer changed the claim or lock: %+v %v", task, err)
	}
	// After the run: exact inspection still answers; a replay gets no fresh
	// effect; a changed input under the same key is refused.
	before, err := f.h.Store.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: f.taskID})
	if err != nil {
		t.Fatal(err)
	}
	resp := f.h.Call(daemonproto.MethodWorkerArtifactInspect, publish)
	if resp.Error != nil || !strings.Contains(string(resp.Result), `"found":true`) {
		t.Fatalf("committed receipt not inspectable after the run: %+v %s", resp.Error, resp.Result)
	}
	if resp = f.h.Call(daemonproto.MethodWorkerArtifact, publish); resp.Error == nil && !strings.Contains(string(resp.Result), `"ack"`) {
		t.Fatalf("replay answered without the recorded receipt: %s", resp.Result)
	}
	var changed map[string]json.RawMessage
	if err = json.Unmarshal(publish, &changed); err != nil {
		t.Fatal(err)
	}
	// The same sealed request under another negotiated feedback version.
	if string(changed["artifact_feedback_version"]) == "1" {
		delete(changed, "artifact_feedback_version")
	} else {
		changed["artifact_feedback_version"] = json.RawMessage("1")
	}
	altered, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	if resp = f.h.Call(daemonproto.MethodWorkerArtifactInspect, json.RawMessage(altered)); resp.Error == nil {
		t.Fatalf("changed input under the same key was answered: %s", resp.Result)
	}
	if after, _ := f.h.Store.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: f.taskID}); len(after) != len(before) {
		t.Fatalf("inspection or replay repeated the effect: %d -> %d reviews", len(before), len(after))
	}
}

// poolAttestationPrompts reports the selected owner's attestation capability,
// as the plugin's prompt backend does.
type poolAttestationPrompts struct {
	coreworker.PromptContextExtractor
}

func (poolAttestationPrompts) ObservePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error) {
	return map[string][]string{"daemon": {"execution:artifact-hooks-v1", "review:design-attestation-v1"}}, func(context.Context) error { return nil }, nil
}

func (f *poolExecutionFixture) argvFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(f.capture, "*.argv"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// TestPoolResumeFailureEscalates: a stage whose affinity session cannot be
// resumed escalates under pool authority; it never starts a fresh session in
// its place, and the author anchor is unchanged. Codex acknowledging another
// session than the one resumed, and a pi session file that no longer exists
// (refused before launch), are both negative resume acknowledgments.
func TestPoolResumeFailureEscalates(t *testing.T) {
	for _, tc := range []struct{ name, workflow string }{
		{"codex-foreign-session", poolAffinityWorkflow},
		{"pi-missing-session", strings.ReplaceAll(strings.ReplaceAll(poolAffinityWorkflow, "model: design-model, options: {effort: high}", "engine: aux, model: pi-a:high"), "model: implement-model, options: {effort: medium}", "engine: aux, model: pi-b:medium")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPoolExecutionFixture(t, tc.workflow, poolCodexEngines, poolCodexDefaults, nil)
			if err := os.WriteFile(filepath.Join(f.capture, "session-2"), []byte("foreign-session"), 0600); err != nil {
				t.Fatal(err)
			}
			var anchor executor.AffinitySession
			f.beforeCall = func(n int) {
				if n != 2 {
					return
				}
				anchor = f.record(t).AffinitySessions["design"]
				if strings.HasPrefix(tc.name, "pi") {
					matches, err := filepath.Glob(filepath.Join(f.root, ".weft", "run-sessions", "*", "*.jsonl"))
					if err != nil || len(matches) == 0 {
						t.Errorf("retained pi session absent before removal: %v %v", matches, err)
					}
					for _, path := range matches {
						if err = os.Remove(path); err != nil {
							t.Error(err)
						}
					}
				}
			}
			err := f.run(t)
			var handled *executor.HandledRunError
			if !errors.As(err, &handled) || f.source.completes != 0 || len(f.source.failures) != 1 || !strings.Contains(f.source.failures[0], "escalate") {
				t.Fatalf("resume failure did not escalate once: err=%v completes=%d failures=%v", err, f.source.completes, f.source.failures)
			}
			if strings.HasPrefix(tc.name, "pi") {
				if len(f.argvFiles(t)) != 1 {
					t.Fatalf("missing pi session launched a replacement: %v", f.argvFiles(t))
				}
			} else if implement := f.argv(t, 2); len(implement) < 3 || implement[1] != "resume" || implement[2] != "author-session" {
				t.Fatalf("codex implementation did not attempt the author session: %q", implement)
			}
			if len(f.argvFiles(t)) > 2 {
				t.Fatalf("a fresh session followed the refused resume: %v", f.argvFiles(t))
			}
			state := f.record(t)
			if state.AffinitySessions["design"] != anchor || anchor.SessionID == "" {
				t.Fatalf("anchor changed by a refused resume: before=%+v after=%+v", anchor, state.AffinitySessions["design"])
			}
			if last := state.StageVisits[len(state.StageVisits)-1]; last.Stage != "implement" || last.Status == "complete" {
				t.Fatalf("refused resume completed its visit: %+v", last)
			}
		})
	}
}
