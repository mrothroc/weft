package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestWorkerWorkspaceRefusalRemedyIsPinned(t *testing.T) {
	raw := public.ErrorWithKind("CONFLICT", "arbitrary-secret-canary", public.ErrorKindProcessWorkspaceReuseUnproven)
	err := MapPluginWorkerError(t.Context(), raw)
	var refusal *WorkerWorkspaceError
	if !errors.As(err, &refusal) || refusal.Code() != "WORKER_WORKSPACE_REFUSED" || string(refusal.Reason) != "process_workspace_reuse_unproven" {
		t.Fatalf("workspace cause collapsed: %T", err)
	}
	if refusal.Remedy != "select an existing isolated workspace policy and restart the worker; persistent reuse requires authorized complete census proof" {
		t.Fatal("actionable remedy changed")
	}
	var original interface{ ErrorKind() string }
	if !errors.As(err, &original) || original != raw {
		t.Fatal("original typed cause lost")
	}
	if strings.Contains(err.Error(), "secret-canary") {
		t.Fatal("unsafe cause rendering")
	}
}
func TestWorkerWorkspaceRefusalWarningRedactsSecrets(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	raw := public.ErrorWithKind("CONFLICT", "raw-error-secret", public.ErrorKindProcessWorkspaceReuseUnproven)
	raw.Details["token"] = "detail-secret"
	b := &pluginWorkerBackend{drainPolicy: executor.ProcessDrainPolicy{Provider: "provider", HoldsUnknown: true}}
	b.routeFn = func(_ context.Context, method string, _ any, out any) error {
		if method == host.MethodWorkerRegister {
			*out.(*coreworker.RegisterResponse) = coreworker.RegisterResponse{WorkerID: "worker", Accepted: true}
			return nil
		}
		return raw
	}
	if _, err := b.Register(t.Context(), coreworker.WorkerIdentity{WorkerID: "worker"}); err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: "lease-token-secret", Generation: "generation-secret"}
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{TaskID: "task", ExecutionID: "execution", Lease: ref})
	err := b.AckTask(ctx, ref.Token)
	if err == nil {
		t.Fatal("admission accepted")
	}
	var record map[string]any
	if json.Unmarshal(bytes.TrimSpace(log.Bytes()), &record) != nil {
		t.Fatalf("missing WARN: %s", &log)
	}
	if record["level"] != "WARN" || record["msg"] != "worker workspace admission refused" || record["provider"] != "provider" || record["worker_id"] != "worker" || record["lease_id"] != coreworker.LeaseID(ref) {
		t.Fatalf("incorrect warning: %s", &log)
	}
	for key := range record {
		switch key {
		case "time", "level", "msg", "provider", "worker_id", "lease_id":
		default:
			t.Errorf("unexpected warning attribute %s", key)
		}
	}
	for _, secret := range []string{ref.Token, ref.Generation, "raw-error-secret", "detail-secret"} {
		if strings.Contains(log.String()+err.Error(), secret) {
			t.Fatal("warning/cause leaked secret")
		}
	}
}

// A temporary overlay gives this composed test access to the real provider's
// private backend without exporting test authority or importing plugin internals
// into the neutral host. No shared harness or production protocol is changed.
const processDrainStdioHelper = `package pluginserver
import(
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "os"
 "path/filepath"
 "testing"
 "time"
 public "wefthq.dev/weft/core/plugin/daemonproto"
 "wefthq.dev/weft/core/executor"
 coreworker "wefthq.dev/weft/core/worker"
 host "wefthq.dev/weft/internal/daemon/daemonproto"
 weftlocal "wefthq.dev/weft/plugins/weft-local"
 "wefthq.dev/weft/plugins/weft-local/internal/model"
 "wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
 "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
 "wefthq.dev/weft/plugins/weft-local/internal/storeinit"
 "wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)
func TestProcessDrainStdioHelper(t *testing.T){
 control:=os.Getenv("WEFT_PROCESS_DRAIN_PROBE")
 if control==""{fmt.Fprintln(os.Stderr,"missing process-drain helper control");os.Exit(2)}
 audit:=newExecutionMutationAudit()
 // This process owns the protocol stream; never return to the test printer.
 defer func(){audit.check(t);if t.Failed(){fmt.Fprintln(os.Stderr,"process-drain helper failed");os.Exit(1)};os.Exit(0)}()
 mode:=os.Getenv("WEFT_PROCESS_DRAIN_MODE")
 kind:=public.ExternalEffectWorkspaceProject
 if mode=="isolated-unclassified"||mode=="grant-unclassified"{kind=""}
 f:=newTerminalLockFixtureWithKind(t,audit,kind)
 originalTask,err:=f.store.GetTask(t.Context(),f.taskID);if err!=nil{t.Fatal(err)}
 dbpath:=filepath.Join(f.root,"escalate-crash.db")
 var future public.WorkerLeaseResult
 var b *daemonWorkerBackend
 register:=func(backend *daemonWorkerBackend,profile string){
  labels:=map[string]string{coreworker.ProjectRootLabel:f.root,public.ProcessDrainWorkspaceLabel:profile}
  // Match the restarting CLI's immutable registration before acquiring
  // the saved Ack grant. That grant stays live across the provider restart.
  if mode=="ack"{
   labels[public.ExternalEffectWorkspaceKindLabel]=public.ExternalEffectWorkspaceProject
   labels[public.StageOverrideLabel]="v1"
  }
  redispatchRaceMustCall(t,backend.handleRegister,host.WorkerRegisterParams{Identity:coreworker.WorkerIdentity{WorkerID:"restarted-worker",MaxParallel:1,Engines:[]string{"codex"},Labels:labels}})
 }
 if mode=="crash-list"{
  task,err:=f.b.snapshotBinding().taskSvc.Create(t.Context(),model.CreateTask{ProjectID:originalTask.ProjectID,Title:"crash before execution correlation",Status:"todo"});if err!=nil{t.Fatal(err)}
  leaser:=sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(),"orphan-worker",f.root,[]string{"codex"})
  if err=leaser.ConfigureProcessDrainPolicy("weft-local",1);err!=nil{t.Fatal(err)}
  payload,err:=queuepayload.EncodeQueuePayload(queuepayload.Spec{TaskSpec:json.RawMessage("{}"),RequiredEngine:"codex"});if err!=nil{t.Fatal(err)}
  if err=leaser.Enqueue(t.Context(),sqlite.QueueTaskRecord{AdmissionKey:poolidentity.Key(),Run:poolidentity.Admission(),TaskID:task.ID,ProjectRoot:f.root,RawPayload:payload});err!=nil{t.Fatal(err)}
  acquired,err:=leaser.LeaseTask(t.Context());if err!=nil{t.Fatal(err)}
  if _,err=f.store.DB().Exec("UPDATE task_queue SET lease_expires_at='2000-01-01T00:00:00.000000000Z' WHERE id=?",acquired.RowID);err!=nil{t.Fatal(err)}
  if _,err=leaser.LeaseTask(t.Context());!errors.Is(err,sqlite.ErrQueueEmpty){t.Fatal("crash not held",err)}
 }else{
  f.lock();f.b.processDrainDeclared=true
  if _,err:=f.store.DB().Exec("UPDATE task_queue SET process_drain_hold_required=1 WHERE task_id=?",f.taskID);err!=nil{t.Fatal(err)}
  b=audit.track(t,newEscalateCrashBackend(t,f.store,f.root));b.processDrainDeclared=true
  register(b,public.ProcessDrainWorkspacePersistentRoot)
  // This acknowledged grant precedes the hazard. Its next idempotent Ack must
  // still recheck the hazard when the real provisioner asks admission.
  if mode=="ack"{
   task,err:=b.snapshotBinding().taskSvc.Create(t.Context(),model.CreateTask{ProjectID:originalTask.ProjectID,Title:"already acquired",Status:"todo"});if err!=nil{t.Fatal(err)}
   session,err:=f.store.BeginWorkSession(t.Context(),model.BeginWorkSession{TaskID:task.ID,AgentID:"restarted-worker",RepoRoot:f.root,ExecutionSource:"worker",BaselineGitSHA:"baseline"});if err!=nil{t.Fatal(err)}
   spec,_:=json.Marshal(map[string]any{"prompt":"probe","context":map[string]any{"extra":map[string]any{"work_session_id":session.ID}}})
   payload,err:=queuepayload.EncodeQueuePayload(queuepayload.Spec{TaskSpec:spec,RequiredEngine:"codex"});if err!=nil{t.Fatal(err)}
   if err=b.ownerLeaser().Enqueue(t.Context(),sqlite.QueueTaskRecord{AdmissionKey:poolidentity.Key(),Run:poolidentity.Admission(),TaskID:task.ID,ProjectRoot:f.root,RawPayload:payload});err!=nil{t.Fatal(err)}
   if err=json.Unmarshal(redispatchRaceMustCall(t,b.handleLease,public.WorkerLeaseParams{ProcessDrainVersion:1,ProcessHost:processRecoveryFixtureHost(t),RunContractVersion:host.WorkerRunContractVersion}),&future);err!=nil{t.Fatal(err)}
   redispatchRaceMustCall(t,b.handleAck,host.LeaseTokenParams{WorkerExecutionBinding:redispatchRaceBinding(future),LeaseToken:future.LeaseToken})
   checkpointBinding:=executor.LeaseBinding{TaskID:future.TaskID,ExecutionID:future.ExecutionID,Lease:future.Run.Lease,Run:future.Run}
   if err:=sqlite.NewLeaseCheckpointStore(b.ownerLeaser()).SaveCheckpoint(executor.WithLeaseBinding(t.Context(),checkpointBinding),executor.GateCheckpoint{CommandID:"before-provider-restart",TaskID:future.TaskID,ExecutionID:future.ExecutionID,LeaseToken:future.LeaseToken,LeaseGeneration:future.LeaseGeneration,WorkspacePath:f.root,CreatedAt:time.Now().UTC(),ExpiresAt:time.Now().Add(time.Hour)});err!=nil{t.Fatal(err)}

  }
  ref:=redispatchRaceBinding(f.lease)
  redispatchRaceMustCall(t,f.b.handleLeaseLost,public.WorkerLeaseLostParams{Loss:executor.LeaseLoss{TaskID:f.taskID,ExecutionID:f.lease.ExecutionID,Lease:*ref.Lease,Reason:executor.LeaseLossExpired,ObservedAt:time.Now().UTC()}})
  p:=heldReleaseParams(t,f)
  redispatchRaceMustCall(t,f.b.handleReleaseHold,p)
  if mode=="ack"{
   reason,err:=f.b.ownerLeaser().CheckLeaseRef(t.Context(),*ref.Lease)
   if err!=nil||reason==""{t.Fatalf("predecessor still has lease authority before restart: reason=%q err=%v",reason,err)}
  }
 }
 if err:=os.WriteFile(filepath.Join(f.root,"dirty.txt"),[]byte("retained uncommitted bytes"),0600);err!=nil{t.Fatal(err)}
 if err:=f.store.Close();err!=nil{t.Fatal(err)}
 reopen:=func(){
  opened,err:=storeinit.OpenSQLite(dbpath,f.root,false);if err!=nil{t.Fatal(err)}
  f.store=opened.(*sqlite.SQLiteStore)
  plugin,err:=weftlocal.New("",weftlocal.WithStore(opened),weftlocal.WithProjectRoot(f.root));if err!=nil{t.Fatal(err)}
  b,err=newDaemonWorkerBackend(plugin);if err!=nil{t.Fatal(err)};audit.track(t,b);b.processDrainDeclared=true
  if mode!="crash-list"{profile:=public.ProcessDrainWorkspacePersistentRoot;if mode=="isolated"||mode=="isolated-unclassified"{profile=public.ProcessDrainWorkspaceLeaseIsolated};register(b,profile)}
 }
 reopen();defer func(){_=f.store.Close()}()
 snapshot,_:=json.Marshal(struct{Root string;Lease public.WorkerLeaseResult}{f.root,future})
 if err:=os.WriteFile(filepath.Join(control,"snapshot"),snapshot,0600);err!=nil{t.Fatal(err)}
 registry:=NewRegistry()
 for _,method:=range []string{host.MethodWorkerRegister,public.MethodWorkerLease,host.MethodWorkerAck,public.MethodWorkerRenew,host.MethodWorkerList,public.MethodWorkerReleaseHold}{
  method:=method
  registry.Register("daemon",method,func(ctx context.Context,params json.RawMessage)(json.RawMessage,error){
   if _,err:=os.Stat(filepath.Join(control,"reopen"));err==nil{if err=os.Remove(filepath.Join(control,"reopen"));err!=nil{t.Fatal(err)};if err=f.store.Close();err!=nil{t.Fatal(err)};reopen()}
   switch method{case host.MethodWorkerRegister:return b.handleRegister(ctx,params);case public.MethodWorkerLease:return b.handleLease(ctx,params);case host.MethodWorkerAck:return b.handleAck(ctx,params);case public.MethodWorkerRenew:return b.handleRenew(ctx,params);case host.MethodWorkerList:return b.handleWorkerList(ctx,params);default:return b.handleReleaseHold(ctx,params)}
  })
 }
 if err:=NewServer("weft-local","1.0.0",[]string{"daemon"},registry).Serve(t.Context(),os.Stdin,os.Stdout);err!=nil{t.Fatal(err)}
}
`

func buildProcessDrainStdioHelper(t *testing.T) string {
	t.Helper()
	nativeProcessRecoveryFixtureHost(t)
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return buildProcessDrainStdioHelperAt(t, root)
}

func buildProcessDrainStdioHelperAt(t *testing.T, root string) string {
	t.Helper()
	// The shared build is keyed on the repository. root names that repository,
	// by any path, including through a symlink.
	want, err := filepath.EvalSymlinks(cliartifact.RepositoryPath("."))
	if err != nil {
		t.Fatal(err)
	}
	got, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("process-drain helper root %s is not the repository %s", got, want)
	}
	// One shared, cached build per gate, under the artifact cache's compile
	// admission, warmed once.
	overlay := map[string][]byte{"plugins/weft-local/pluginserver/process_drain_stdio_probe_test.go": []byte(processDrainStdioHelper)}
	binary := cliartifact.SharedArtifact(t, "./plugins/weft-local/pluginserver", []string{"test", "-c", "-p", "2"}, overlay, []string{"-test.run=^$"})
	list := exec.CommandContext(t.Context(), binary, "-test.list=^TestProcessDrainStdioHelper$")
	listed, err := list.CombinedOutput()
	if err != nil || !slices.Contains(strings.Fields(string(listed)), "TestProcessDrainStdioHelper") {
		t.Fatalf("built provider is missing protocol helper: %v\n%s", err, listed)
	}
	return binary
}

type processDrainStdioProbe struct {
	root, control string
	lease         public.WorkerLeaseResult
	router        *plugin.ComponentRouter
	backend       *pluginWorkerBackend
}

func newProcessDrainStdioProbe(t *testing.T, binary, mode string) processDrainStdioProbe {
	t.Helper()
	control := t.TempDir()
	tr := plugin.NewStdioTransport(binary, "-test.run=^TestProcessDrainStdioHelper$")
	tr.SetEnv("WEFT_PROCESS_DRAIN_PROBE", control)
	tr.SetEnv("WEFT_PROCESS_DRAIN_MODE", mode)
	tr.SetEnv("TMPDIR", control)
	tr.SetEnv("WEFT_WORKER_CREDENTIAL", "")
	// The child exits through os.Exit, so its own temporary directories and
	// isolation teardown never run: everything it writes stays under control,
	// which only this test's TempDir cleanup removes. A parent killed or timed
	// out mid-subtest therefore leaves the whole subtest tree behind.
	//
	// The plugin environment allowlist drops the parent's test isolation. Pass
	// it explicitly, so the child keeps the parent's private home and pinned Go
	// caches instead of setting up a second isolation under its TMPDIR.
	tr.SetEnv(runtimeenv.MarkerEnv, os.Getenv(runtimeenv.MarkerEnv))
	tr.SetEnv("GOCACHE", os.Getenv("GOCACHE"))
	tr.SetEnv("GOMODCACHE", os.Getenv("GOMODCACHE"))
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	if _, err := plugin.ExchangeHandshake(tr, slog.Default(), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	pm := plugin.NewPluginManager()
	manifestBytes, err := os.ReadFile("../../plugins/weft-local/plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest(manifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	pm.InsertTestPlugin("weft-local", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Source: plugin.SourceProject, Manifest: manifest}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: tr})
	t.Cleanup(func() { _ = pm.Close() })
	raw, err := os.ReadFile(filepath.Join(control, "snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		Root  string
		Lease public.WorkerLeaseResult
	}
	if err = json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	router := plugin.NewComponentRouter(pm)
	leaser, _, _ := newPluginWorkerBackend(router)
	return processDrainStdioProbe{root: snapshot.Root, control: control, lease: snapshot.Lease, router: router, backend: leaser.(*pluginWorkerBackend)}
}
func TestReleasedUnknownHoldRefusesDedicatedWorkspaceAfterRestart(t *testing.T) {
	// Registered first, so it runs after every temporary directory this test
	// and its subtests created has been removed.
	t.Cleanup(func() { requireNoTestTempDirs(t) })
	binary := buildProcessDrainStdioHelper(t)
	for _, mode := range []string{"grant", "ack", "grant-unclassified"} {
		t.Run(mode, func(t *testing.T) {
			probe := newProcessDrainStdioProbe(t, binary, mode)
			requireHelperKeptIsolation(t, probe.control)
			capacityCommittedRepo(t, probe.root)
			policy := capturedProcessDrainPolicy(probe.router)
			plan := workerWorkspacePlan{kind: workspaceProjectRoot, policy: "dedicated", labels: map[string]string{coreworker.ProjectRootLabel: probe.root}}
			provisioner, err := buildWorkerProvisioner(t.Context(), plan)
			if err != nil {
				t.Fatal(err)
			}
			identity, err := declaredWorkerWorkspaceIdentity(coreworker.WorkerIdentity{WorkerID: "restarted-worker", MaxParallel: 1, Engines: []string{"codex"}, Labels: plan.labels}, plan.kind, provisioner, policy)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = probe.backend.Register(t.Context(), identity); err != nil {
				t.Fatal(err)
			}
			real, err := bindWorkerWorkspaceAdmission(provisioner, identity, policy, probe.backend)
			if err != nil {
				t.Fatal(err)
			}
			var refusal *WorkerWorkspaceError
			switch mode {
			case "grant-unclassified":
				lease, err := probe.backend.LeaseTask(t.Context())
				if lease != nil || !errors.Is(err, executor.ErrNoTasks) {
					t.Fatalf("operator release bypassed the external-effect fence: %v", err)
				}
			case "grant":
				_, err = probe.backend.LeaseTask(t.Context())
				if !errors.As(err, &refusal) {
					t.Fatalf("pre-grant veto bypassed: %v", err)
				}
			default:
				lease := probe.lease.ToTaskLease()
				binding := executor.LeaseBinding{TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, Run: lease.Run}
				boundContext := executor.WithLeaseBinding(t.Context(), binding)
				// Worker bootstrap renews/rebinds its actual durable grant before
				// provisioning. A cold provider cannot accept a bare stale Ack.
				if _, err := probe.backend.RenewLease(boundContext, binding.Lease); err != nil {
					t.Fatal(err)
				}
				ws, err := real.Provision(executor.WithLeaseBinding(t.Context(), binding), executor.ProvisionOpts{TaskID: binding.TaskID, RunID: binding.Run.RunID, Lease: binding.Lease})
				if ws != nil || !errors.As(err, &refusal) {
					t.Fatalf("real persistent Provision bypassed Ack veto: %v", err)
				}
			}
			dirty, err := os.ReadFile(filepath.Join(probe.root, "dirty.txt"))
			if err != nil || string(dirty) != "retained uncommitted bytes" {
				t.Fatal("retained workspace changed", err)
			}
		})
	}
}

// requireNoTestTempDirs fails when any temporary directory named for this test
// or its subtests survives the test: a helper child's state lives in them.
func requireNoTestTempDirs(t *testing.T) {
	t.Helper()
	prefix := strings.NewReplacer("/", "", "\\", "", ":", "").Replace(strings.SplitN(t.Name(), "/", 2)[0])
	if len(prefix) > 64 {
		prefix = prefix[:64]
	}
	left, err := filepath.Glob(filepath.Join(os.TempDir(), prefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("test left temporary directories: %v", left)
	}
}

// requireHelperKeptIsolation fails when the helper child set up its own test
// isolation instead of inheriting the parent's: a second private home or
// runtime pool under its TMPDIR, and Go caches it had to rediscover.
func requireHelperKeptIsolation(t *testing.T, control string) {
	t.Helper()
	for _, pattern := range []string{"weft-test-home-*", "weft-test-runtime-*"} {
		found, err := filepath.Glob(filepath.Join(control, pattern))
		if err != nil {
			t.Fatal(err)
		}
		if len(found) != 0 {
			t.Errorf("helper child created its own isolation %s: it did not inherit the parent's", filepath.Base(found[0]))
		}
	}
}

func withProcessDrainCLI(t *testing.T, router *plugin.ComponentRouter) {
	t.Helper()
	oldRouter := newOneShotDaemonRouter
	oldDeclared := processDrainListingAdvertised
	oldFleet := workerFleetAdvertised
	newOneShotDaemonRouter = func(_, _, _ string) (*plugin.ComponentRouter, func(), error) { return router, func() {}, nil }
	processDrainListingAdvertised = func() bool { return true }
	workerFleetAdvertised = func() bool { return false }
	t.Cleanup(func() {
		newOneShotDaemonRouter = oldRouter
		processDrainListingAdvertised = oldDeclared
		workerFleetAdvertised = oldFleet
	})
}
func executeProcessDrainList(t *testing.T, jsonOutput bool) (string, string, error) {
	t.Helper()
	if jsonOutput {
		return executeWorkerList(t, "--json")
	}
	return executeWorkerList(t)
}
func TestCrashHoldListJSONThenReleaseWithoutExecutionID(t *testing.T) {
	binary := buildProcessDrainStdioHelper(t)
	probe := newProcessDrainStdioProbe(t, binary, "crash-list")
	withProcessDrainCLI(t, probe.router)
	out, diagnostic, err := executeProcessDrainList(t, true)
	if err != nil || diagnostic != "" {
		t.Fatalf("list failed: %v %s", err, diagnostic)
	}
	var result host.WorkerListResult
	if err = json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	var selected *public.WorkerProcessDrainStatus
	for _, w := range result.Workers {
		for _, entry := range w.ProcessDrains {
			if entry.State == "held_unknown" {
				copy := entry
				selected = &copy
			}
		}
	}
	if selected == nil || selected.ExecutionCorrelation != "unavailable" || selected.ExecutionID != "" || selected.HoldID == "" || selected.HoldRevision == 0 || selected.HeldAt == nil || selected.Drain == nil || selected.Drain.Evidence == nil {
		t.Fatal("unlistable/imaginary crash correlation")
	}
	if strings.Contains(out, `"execution_id"`) {
		t.Fatal("crash listing fabricated execution id")
	}
	text, _, err := executeProcessDrainList(t, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{selected.HoldID, "hold_revision", "age=", "orphan-worker", "held_unknown", `"evidence":[]`} {
		if !strings.Contains(text, part) {
			t.Fatalf("text lost %s", part)
		}
	}
	release := func() (string, error) {
		cmd := newWorkerReleaseHoldCommand()
		var receipt bytes.Buffer
		cmd.SetOut(&receipt)
		cmd.SetErr(io.Discard)
		cmd.SetContext(t.Context())
		cmd.SetArgs([]string{selected.HoldID, "--expected-revision", strconv.FormatUint(selected.HoldRevision, 10), "--reason", "accept risk", "--request-id", releaseCLIOperation, "--json"})
		err := cmd.Execute()
		return receipt.String(), err
	}
	receipt, err := release()
	if err != nil {
		t.Fatal(err)
	}
	committed, err := public.DecodeWorkerReleaseHoldResult([]byte(receipt))
	if err != nil || committed.Replayed || committed.Audit.ExecutionID != "" || committed.Audit.HoldID != selected.HoldID {
		t.Fatal("bad crash release receipt", err)
	}
	if strings.Contains(receipt, `"execution_id"`) {
		t.Fatal("release fabricated execution id")
	}
	if err = os.WriteFile(filepath.Join(probe.control, "reopen"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	again, err := release()
	if err != nil {
		t.Fatal(err)
	}
	replay, err := public.DecodeWorkerReleaseHoldResult([]byte(again))
	if err != nil || !replay.Replayed || !reflect.DeepEqual(committed.Audit, replay.Audit) {
		t.Fatal("durable exact audit replay changed", err)
	}
}
func TestPersistentProjectAdmissionRequiresOriginalBinding(t *testing.T) {
	root := t.TempDir()
	policy := executor.ProcessDrainPolicy{Provider: "provider", HoldsUnknown: true}
	calls := 0
	reporter := &pluginWorkerBackend{drainPolicy: policy, routeFn: func(context.Context, string, any, any) error { calls++; return nil }}
	identity := coreworker.WorkerIdentity{Labels: map[string]string{public.ProcessDrainWorkspaceLabel: public.ProcessDrainWorkspacePersistentRoot}}
	p, err := bindWorkerWorkspaceAdmission(coreworker.NewPersistentProjectProvisioner(root), identity, policy, reporter)
	if err != nil {
		t.Fatal(err)
	}
	if ws, err := p.Provision(t.Context(), executor.ProvisionOpts{TaskID: "task"}); ws != nil || err == nil || calls != 0 {
		t.Fatal("missing binding reached Ack or workspace")
	}
	if _, err = bindWorkerWorkspaceAdmission(coreworker.NewPersistentProjectProvisioner(root), identity, executor.ProcessDrainPolicy{Provider: "other", HoldsUnknown: true}, reporter); err == nil {
		t.Fatal("changed daemon binding accepted")
	}
}

func TestReleasedHoldAllowsExistingManagedWorkspace(t *testing.T) {
	for _, mode := range []string{"isolated", "isolated-unclassified"} {
		t.Run(mode, func(t *testing.T) { testReleasedHoldAllowsExistingManagedWorkspace(t, mode) })
	}
}

func testReleasedHoldAllowsExistingManagedWorkspace(t *testing.T, mode string) {
	probe := newProcessDrainStdioProbe(t, buildProcessDrainStdioHelper(t), mode)
	capacityCommittedRepo(t, probe.root)
	plan := workerWorkspacePlan{kind: workspaceManaged, policy: "worktree", labels: map[string]string{coreworker.ProjectRootLabel: probe.root}}
	p, err := buildWorkerProvisioner(t.Context(), plan)
	if err != nil {
		t.Fatal(err)
	}
	policy := capturedProcessDrainPolicy(probe.router)
	identity, err := declaredWorkerWorkspaceIdentity(coreworker.WorkerIdentity{WorkerID: "restarted-worker", MaxParallel: 1, Engines: []string{"codex"}, Labels: plan.labels}, plan.kind, p, policy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = probe.backend.Register(t.Context(), identity); err != nil {
		t.Fatal(err)
	}
	lease, err := probe.backend.LeaseTask(t.Context())
	if mode == "isolated-unclassified" {
		if lease != nil || !errors.Is(err, executor.ErrNoTasks) {
			t.Fatalf("operator release bypassed the external-effect fence: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	binding := executor.LeaseBinding{TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: lease.Run.Lease, Run: lease.Run}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	if err = probe.backend.AckTask(ctx, lease.LeaseToken); err != nil {
		t.Fatal(err)
	}
	scoped, err := p.(executor.LeaseWorkspaceProvisioner).ScopeManagedLease(binding.Lease, time.Second, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	ws, err := scoped.Provision(ctx, executor.ProvisionOptsFromLease(*lease))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := scoped.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	})
	if ws.RootDir == probe.root || ws.RunID != binding.Run.RunID {
		t.Fatal("isolated successor reused original workspace")
	}
	if _, err = probe.backend.LeaseTask(t.Context()); !errors.Is(err, executor.ErrNoTasks) {
		t.Fatal("more than one successor", err)
	}
	dirty, err := os.ReadFile(filepath.Join(probe.root, "dirty.txt"))
	if err != nil || string(dirty) != "retained uncommitted bytes" {
		t.Fatal("retained bytes changed", err)
	}
}

func TestProcessRecoveryRealProviderRefusesCrossOrigin(t *testing.T) {
	native := nativeProcessRecoveryFixtureHost(t)
	binary := buildProcessDrainStdioHelper(t)
	probe := newProcessDrainStdioProbe(t, binary, "ack")
	for _, field := range []string{"scope", "boot"} {
		t.Run(field, func(t *testing.T) {
			foreign := native
			flip := func(s string) string {
				if s[0] == '0' {
					return "1" + s[1:]
				}
				return "0" + s[1:]
			}
			if field == "scope" {
				foreign.ScopeID = flip(foreign.ScopeID)
			} else {
				foreign.BootID = flip(foreign.BootID)
			}
			withProcessRecoveryIdentity(t, func(context.Context) (public.ProcessHostIdentity, error) { return foreign, nil })
			lease, err := probe.backend.LeaseTask(t.Context())
			var kind interface{ ErrorKind() string }
			if lease != nil || !errors.As(err, &kind) || kind.ErrorKind() != public.ErrorKindProcessRecoveryOriginMismatch {
				t.Fatalf("real provider accepted cross-origin acquisition: field=%s lease=%+v err=%v", field, lease, err)
			}
		})
	}
}
