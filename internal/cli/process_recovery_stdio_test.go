//go:build darwin || linux

package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

const recoveryStdioChildSource = `package pluginserver
import (
 "context"
 "encoding/json"
 "database/sql"
 "time"
 "fmt"
 "io"
 "os"
 "path/filepath"
 "testing"
 "wefthq.dev/weft/core/execproc"
 "wefthq.dev/weft/core/executor"
 "wefthq.dev/weft/core/timefmt"
 "wefthq.dev/weft/plugins/weft-local/internal/storage"
 public "wefthq.dev/weft/core/plugin/daemonproto"
 host "wefthq.dev/weft/internal/daemon/daemonproto"
 weftlocal "wefthq.dev/weft/plugins/weft-local"
 "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
 "wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)
type recoveryChildState struct {Root,DB string; Status public.WorkerProcessDrainStatus}
func signalRecoveryCommitted(t *testing.T,audit *executionMutationAudit){
 t.Helper()
 audit.check(t)
 if t.Failed(){
  fmt.Fprintln(os.Stderr,"recovery child mutation gate audit failed; refusing readiness")
  for _,entry:=range audit.snapshot(t){fmt.Fprintln(os.Stderr,"leaked execution mutation gate:",entry)}
  os.Exit(1)
 }
 if _,err:=fmt.Fprintln(os.Stdout,"RECOVERY_COMMITTED");err!=nil{t.Fatal(err)}
}
func waitForRecoveryKill(t *testing.T){
 t.Helper()
 // Waiting on t.Context().Done() here deadlocks: testing cancels it only in
 // cleanup (Go 1.27.3 testing/testing.go:1806-1807), and this child has no test alarm.
 // After the historical database closes, runtime/proc.go:6519 can report
 // "all goroutines are asleep - deadlock!"; runtime/panic.go:1459 exits 2.
 // Wait on the parent's open control pipe instead, until the required SIGKILL.
 var one [1]byte
 _,err:=io.ReadFull(os.Stdin,one[:])
 t.Fatalf("parent control read returned before SIGKILL: %v",err)
}
func TestRecoveryStdioChild(t *testing.T){
 control:=os.Getenv("WEFT_RECOVERY_TEST_CONTROL");if control==""{return}
 audit:=newExecutionMutationAudit()
 t.Cleanup(func(){audit.check(t)})
 statePath:=filepath.Join(control,"state.json")
 var state recoveryChildState
 if os.Getenv("WEFT_RECOVERY_TEST_MODE")=="historical"{
  state.Root=filepath.Join(control,"project");state.DB=filepath.Join(control,"legacy.db")
  if err:=os.MkdirAll(state.Root,0700);err!=nil{t.Fatal(err)}
  db,err:=sql.Open("sqlite",state.DB);if err!=nil{t.Fatal(err)}
  ddl,err:=os.ReadFile("../../plugins/weft-local/internal/storage/sqlite/testdata/process_recovery_v71.sql");if err!=nil{t.Fatal(err)}
  if _,err=db.Exec(string(ddl));err!=nil{t.Fatal(err)}
  at:=time.Date(2026,10,1,12,0,0,123,time.UTC)
  h:=storage.ProcessHold{ID:"historical",Provider:"weft-local",WorkerID:"worker",Root:state.Root,HostNamespace:"local",QueueID:"historical",TaskID:"historical",RunID:"historical",Attempt:2,ExecutionID:"historical",Lease:executor.LeaseRef{Token:"historical",Generation:"7"},MaterialRoot:state.Root,HeldAt:at,ObservedAt:&at,Drain:public.ProcessDrain{State:"unknown",Evidence:[]execproc.ProcessEvidence{},Reason:"historical evidence"},CheckpointState:"absent"}
  binding,_:=json.Marshal(h);drain,_:=json.Marshal(h.Drain)
  if _,err=db.Exec("INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,run_id,run_attempt,placement,project_root,process_drain_hold_required) VALUES('historical','historical','{}','leased','worker',7,'historical',2,'pool',?,1)",state.Root);err!=nil{t.Fatal(err)}
  if _,err=db.Exec("INSERT INTO worker_process_holds(hold_id,provider,worker_id,registered_root,host_namespace,queue_id,task_id,run_id,run_attempt,execution_id,lease_token,lease_generation,retirement_generation,session_id,workspace_id,workspace_root,material_root,held_at,observed_at,binding_json,process_drain_json,checkpoint_state) VALUES('historical','weft-local','worker',?,'local','historical','historical','historical',2,'historical','historical',7,7,'','','',?,?,?,?,?,'absent')",state.Root,state.Root,timefmt.Format(at),timefmt.Format(at),binding,string(drain));err!=nil{t.Fatal(err)}
  if err=db.Close();err!=nil{t.Fatal(err)}
  state.Status=public.WorkerProcessDrainStatus{HoldID:h.ID,HoldRevision:1,HeldAt:&at,Drain:&h.Drain}
  body,err:=json.Marshal(state);if err!=nil{t.Fatal(err)}
  if err=os.WriteFile(statePath,body,0600);err!=nil{t.Fatal(err)}
  signalRecoveryCommitted(t,audit)
  waitForRecoveryKill(t)
 }
 if os.Getenv("WEFT_RECOVERY_TEST_MODE")=="seed"{
  f:=newTerminalLockFixture(t,audit)
  binding:=executor.LeaseBinding{TaskID:f.lease.TaskID,ExecutionID:f.lease.ExecutionID,Lease:f.lease.Run.Lease,Run:f.lease.Run}
  p:=public.WorkerProcessRecordParams{Version:1,Host:processRecoveryFixtureHost(t),Binding:binding,Record:public.ProcessLaunchRecord{Nonce:"crash-launch",Phase:"launch_pending"}}
  redispatchRaceMustCall(t,f.b.handleProcessRecord,p)
  n:=uint64(0)
  p.Record=public.ProcessLaunchRecord{Nonce:"crash-launch",Phase:"finished",Uncertainty:"none",OutageCount:&n,Evidence:&execproc.ProcessEvidence{Nonce:"crash-launch",NotStarted:true,DrainKnown:true}}
  redispatchRaceMustCall(t,f.b.handleProcessRecord,p)
  drain:=public.ProcessDrain{State:"unknown",Reason:"retained before provider crash",Evidence:[]execproc.ProcessEvidence{*p.Record.Evidence}}
  redispatchRaceMustCall(t,f.b.handleFail,public.WorkerFailParams{WorkerExecutionBinding:redispatchRaceBinding(f.lease),LeaseToken:f.lease.LeaseToken,Reason:"EXECUTION_TIMEOUT",ProcessDrain:&drain})
  raw:=redispatchRaceMustCall(t,f.b.handleWorkerList,host.WorkerListParams{IncludeProcessDrains:true,IncludeProcessRecovery:true})
  listed,err:=host.DecodeWorkerListResultForRecovery(raw);if err!=nil{t.Fatal(err)}
  for _,w:=range listed.Workers{for _,status:=range w.ProcessDrains{state.Status=status}}
  if state.Status.HoldID==""{t.Fatal("seed did not commit hold")}
  var seq int;var name string
  if err=f.store.DB().QueryRow("PRAGMA database_list").Scan(&seq,&name,&state.DB);err!=nil{t.Fatal(err)}
  state.Root=f.root
  body,err:=json.Marshal(state);if err!=nil{t.Fatal(err)}
  if err=os.WriteFile(statePath,body,0600);err!=nil{t.Fatal(err)}
  signalRecoveryCommitted(t,audit)
  waitForRecoveryKill(t)
 }
 body,err:=os.ReadFile(statePath);if err!=nil{t.Fatal(err)};if err=json.Unmarshal(body,&state);err!=nil{t.Fatal(err)}
 store,err:=storeinit.OpenSQLite(state.DB,state.Root,false);if err!=nil{t.Fatal(err)};defer func(){_ = store.Close()}()
 if _,ok:=store.(*sqlite.SQLiteStore);!ok{t.Fatal("native reopen missing")}
 p,err:=weftlocal.New("",weftlocal.WithStore(store),weftlocal.WithProjectRoot(state.Root));if err!=nil{t.Fatal(err)}
 if os.Getenv("WEFT_RECOVERY_TEST_MODE")=="admit"{
  b,err:=newDaemonWorkerBackend(p);if err!=nil{t.Fatal(err)}
  audit.track(t,b)
  begin,err:=public.ProcessRecoveryBeginOperationID(os.Getenv("WEFT_RECOVERY_FINISH_ID"));if err!=nil{t.Fatal(err)}
  request:=public.WorkerProcessRecoveryApplyParams{Version:1,Action:"begin_census",HoldID:state.Status.HoldID,ExpectedHoldRevision:state.Status.HoldRevision,OperationID:begin,RecoveryDigest:state.Status.Recovery.Digest,Host:processRecoveryFixtureHost(t)}
  redispatchRaceMustCall(t,b.handleProcessRecoveryApply,request)
  signalRecoveryCommitted(t,audit)
  waitForRecoveryKill(t)
 }
 registry:=NewRegistry();RegisterDaemonWorkerHandlers(registry,p,func(registration DaemonWorkerRegistration){
  build:=registration.backend.build
  registration.backend.build=func()(*daemonWorkerBackend,error){
   b,err:=build();if err!=nil{return nil,err}
   return audit.track(t,b),nil
  }
 })
 role:=os.Getenv("WEFT_RECOVERY_TEST_RACE_ROLE")
 if role!=""{
  method:=public.MethodWorkerProcessRecoveryApply;if role=="release"{method=public.MethodWorkerReleaseHold}
  original:=registry.handlers[key("daemon",method)]
  registry.Register("daemon",method,func(ctx context.Context,params json.RawMessage)(json.RawMessage,error){
   gated:=role=="release"
   if role=="census"{request,err:=public.DecodeWorkerProcessRecoveryApplyParams(params);if err!=nil{return nil,err};gated=request.Action=="finish_census"}
   if gated{
    entered,err:=os.OpenFile(filepath.Join(control,"entered-"+role),os.O_WRONLY,0600);if err!=nil{return nil,err}
    _,err=entered.Write([]byte{1});_ = entered.Close();if err!=nil{return nil,err}
    permit,err:=os.OpenFile(filepath.Join(control,"permit-"+role),os.O_RDONLY,0600);if err!=nil{return nil,err}
    var one [1]byte;_,err=io.ReadFull(permit,one[:]);_ = permit.Close();if err!=nil{return nil,err}
   }
   return original(ctx,params)
  })
 }

 if err=NewServer("weft-local","1.0.0",[]string{"daemon"},registry).Serve(context.Background(),os.Stdin,os.Stdout);err!=nil{t.Fatal(err)}
}
`

type recoveryCrashSnapshot struct {
	Root, DB string
	Status   public.WorkerProcessDrainStatus
}

func buildRecoveryStdioChild(t *testing.T) string {
	t.Helper()
	nativeProcessRecoveryFixtureHost(t)
	// One shared, cached build per gate, under the artifact cache's compile
	// admission; callers only run it, with their own control directories.
	overlay := map[string][]byte{"plugins/weft-local/pluginserver/recovery_stdio_child_test.go": []byte(recoveryStdioChildSource)}
	return cliartifact.SharedArtifact(t, "./plugins/weft-local/pluginserver", []string{"test", "-c", "-p", "1"}, overlay, nil)
}
func crashRecoveryProvider(t *testing.T, binary string) (string, recoveryCrashSnapshot) {
	t.Helper()
	control := t.TempDir()
	return control, killRecoveryChild(t, binary, control, "seed")
}
func killRecoveryChild(t *testing.T, binary, control, mode string) recoveryCrashSnapshot {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestRecoveryStdioChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), "WEFT_RECOVERY_TEST_CONTROL="+control, "WEFT_RECOVERY_TEST_MODE="+mode, "WEFT_WORKER_CREDENTIAL=", "TMPDIR="+control)
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	joined := false
	var waitErr error
	join := func() {
		if cmd.Process != nil && !joined {
			_ = cmd.Process.Kill()
			waitErr = cmd.Wait()
			joined = true
		}
	}
	defer join()
	fail := func(format string, args ...any) {
		t.Helper()
		// Wait joins stderr's copier before reading its buffer, including on
		// readiness failure while the child may still be writing diagnostics.
		join()
		t.Fatalf("%s\nchild exit status: %v (wait: %v)\nchild stderr:\n%s", fmt.Sprintf(format, args...), cmd.ProcessState, waitErr, diagnostic.String())
	}
	controlPipe, err := cmd.StdinPipe()
	if err != nil {
		fail("provider control pipe: %v", err)
	}
	defer func() { _ = controlPipe.Close() }()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fail("provider stdout pipe: %v", err)
	}
	if err = cmd.Start(); err != nil {
		fail("provider start: %v", err)
	}
	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		if scanner.Scan() {
			ready <- scanner.Text()
		} else {
			ready <- ""
		}
	}()
	select {
	case line := <-ready:
		if line != "RECOVERY_COMMITTED" {
			fail("provider readiness %q", line)
		}
	case <-time.After(30 * time.Second):
		fail("provider readiness timeout")
	}
	var snapshot recoveryCrashSnapshot
	raw, err := os.ReadFile(filepath.Join(control, "state.json"))
	if err != nil {
		fail("read provider state: %v", err)
	}
	if err = json.Unmarshal(raw, &snapshot); err != nil {
		fail("decode provider state: %v", err)
	}
	if err = cmd.Process.Kill(); err != nil {
		fail("kill provider: %v", err)
	}
	waitErr = cmd.Wait()
	joined = true
	var exit *exec.ExitError
	if !errors.As(waitErr, &exit) || exit.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		fail("provider not killed: %v", waitErr)
	}
	return snapshot
}
func reopenRecoveryProvider(t *testing.T, binary, control string, role ...string) *plugin.ComponentRouter {
	t.Helper()
	tr := plugin.NewStdioTransport(binary, "-test.run=^TestRecoveryStdioChild$", "-test.count=1")
	tr.SetEnv("WEFT_RECOVERY_TEST_CONTROL", control)
	tr.SetEnv("WEFT_RECOVERY_TEST_MODE", "serve")
	if len(role) != 0 {
		tr.SetEnv("WEFT_RECOVERY_TEST_RACE_ROLE", role[0])
	}
	tr.SetEnv("WEFT_WORKER_CREDENTIAL", "")
	tr.SetEnv("TMPDIR", control)
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	if _, err := plugin.ExchangeHandshake(tr, slog.Default(), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	caps := []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainHold}, {Name: public.CapabilityProcessDrainRecovery}}
	pm.InsertTestPlugin("weft-local", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Source: plugin.SourceProject, Manifest: &plugin.Manifest{Name: "weft-local", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: caps}})}}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: tr})
	return plugin.NewComponentRouter(pm)
}
func recoveryStdioApply(t *testing.T, router *plugin.ComponentRouter, p public.WorkerProcessRecoveryApplyParams) (public.WorkerProcessRecoveryApplyResult, error) {
	t.Helper()
	var raw json.RawMessage
	if err := routeDaemonMethod(t.Context(), router, "worker-operator", public.MethodWorkerProcessRecoveryApply, p, &raw, func(e error) error { return e }); err != nil {
		return public.WorkerProcessRecoveryApplyResult{}, err
	}
	return public.DecodeWorkerProcessRecoveryApplyResult(raw)
}
func releaseStdioCommand(t *testing.T, hold string, revision uint64, operation ...string) (string, error) {
	t.Helper()
	cmd := newWorkerReleaseHoldCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetContext(t.Context())
	id := uuid.NewString()
	if len(operation) != 0 {
		id = operation[0]
	}
	cmd.SetArgs([]string{hold, "--expected-revision", strconv.FormatUint(revision, 10), "--reason", "explicit race decision", "--request-id", id, "--json"})
	err := cmd.Execute()
	return out.String(), err
}
func recoveryStdioBegin(t *testing.T, router *plugin.ComponentRouter, status public.WorkerProcessDrainStatus) public.WorkerProcessRecoveryApplyParams {
	t.Helper()
	if status.Recovery == nil {
		t.Fatal("recovery inventory missing")
	}
	finishID := uuid.NewString()
	beginID, err := public.ProcessRecoveryBeginOperationID(finishID)
	if err != nil {
		t.Fatal(err)
	}
	p := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: status.HoldID, ExpectedHoldRevision: status.HoldRevision, OperationID: beginID, RecoveryDigest: status.Recovery.Digest, Host: nativeProcessRecoveryFixtureHost(t)}
	if _, err := recoveryStdioApply(t, router, p); err != nil {
		t.Fatal(err)
	}
	p.Action, p.OperationID, p.CensusID, p.ExpectedHoldRevision = "finish_census", finishID, p.OperationID, p.ExpectedHoldRevision+1
	p.Observation = status.Recovery
	p.Drain = &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{*status.Recovery.Launches[0].Evidence}}
	return p
}
func TestProcessRecoveryCrashListEvidenceAndAge(t *testing.T) {
	binary := buildRecoveryStdioChild(t)
	control, saved := crashRecoveryProvider(t, binary)
	router := reopenRecoveryProvider(t, binary, control)
	withProcessDrainCLI(t, router)
	out, _, err := executeProcessDrainList(t, true)
	if err != nil {
		t.Fatal(err)
	}
	var listed host.WorkerListResult
	if err = json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range listed.Workers {
		for _, h := range w.ProcessDrains {
			if h.HoldID != saved.Status.HoldID {
				continue
			}
			found = true
			a, _ := json.Marshal(h.Drain)
			b, _ := json.Marshal(saved.Status.Drain)
			if h.HoldRevision != saved.Status.HoldRevision || h.HeldAt == nil || !h.HeldAt.Equal(*saved.Status.HeldAt) || !bytes.Equal(a, b) {
				t.Fatal("crash changed retained hold evidence or age anchor")
			}
		}
	}
	if !found {
		t.Fatal("committed hold lost after provider SIGKILL")
	}
	text, _, err := executeProcessDrainList(t, false)
	if err != nil || !strings.Contains(text, "age=") || !strings.Contains(text, "crash-launch") || !strings.Contains(text, saved.Status.HoldID) {
		t.Fatal("crash listing lost evidence or age", err)
	}
}
func TestProcessRecoveryFinishRacesShippedReleaseCommand(t *testing.T) {
	binary := buildRecoveryStdioChild(t)
	for _, winner := range []string{"census", "release"} {
		t.Run(winner, func(t *testing.T) {
			control, saved := crashRecoveryProvider(t, binary)
			entered, permit := map[string]*os.File{}, map[string]*os.File{}
			for _, role := range []string{"census", "release"} {
				for _, prefix := range []string{"entered-", "permit-"} {
					path := filepath.Join(control, prefix+role)
					if err := syscall.Mkfifo(path, 0600); err != nil {
						t.Fatal(err)
					}
					file, err := os.OpenFile(path, os.O_RDWR, 0600)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = file.Close() })
					if prefix == "entered-" {
						entered[role] = file
					} else {
						permit[role] = file
					}
				}
			}
			censusRouter := reopenRecoveryProvider(t, binary, control, "census")
			releaseRouter := reopenRecoveryProvider(t, binary, control, "release")
			withProcessDrainCLI(t, releaseRouter)
			finish := recoveryStdioBegin(t, censusRouter, saved.Status)
			var proofResult public.WorkerProcessRecoveryApplyResult
			var waiverOutput string
			results := map[string]chan error{"census": make(chan error, 1), "release": make(chan error, 1)}
			go func() {
				var err error
				proofResult, err = recoveryStdioApply(t, censusRouter, finish)
				results["census"] <- err
			}()
			go func() {
				var err error
				waiverOutput, err = releaseStdioCommand(t, finish.HoldID, finish.ExpectedHoldRevision)
				results["release"] <- err
			}()
			for _, role := range []string{"census", "release"} {
				ready := make(chan error, 1)
				go func() { var one [1]byte; _, err := io.ReadFull(entered[role], one[:]); ready <- err }()
				select {
				case err := <-ready:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(30 * time.Second):
					t.Fatal("stdio contender did not enter provider", role)
				}
			}
			if _, err := permit[winner].Write([]byte{1}); err != nil {
				t.Fatal(err)
			}
			won := <-results[winner]
			loser := "release"
			if winner == "release" {
				loser = "census"
			}
			if _, err := permit[loser].Write([]byte{1}); err != nil {
				t.Fatal(err)
			}
			lost := <-results[loser]
			if won != nil || lost == nil {
				t.Fatal("census/release command did not apply exactly once", won, lost)
			}
			read := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "read_receipt", HoldID: finish.HoldID, ExpectedHoldRevision: finish.ExpectedHoldRevision, OperationID: finish.OperationID, Host: finish.Host}
			savedReceipt, readErr := recoveryStdioApply(t, censusRouter, read)
			if winner == "census" {
				if proofResult.State != "proven_drained" || proofResult.ResultingHoldRevision != 3 || readErr != nil || !savedReceipt.Replayed {
					t.Fatal("census winner lost its one resolution receipt", readErr)
				}
			} else {
				waiver, decodeErr := public.DecodeWorkerReleaseHoldResult([]byte(waiverOutput))
				var missing *plugin.ProtocolError
				if decodeErr != nil || waiver.Audit.ResultingHoldRevision != 3 || !errors.As(readErr, &missing) || missing.ErrorKind() != public.ErrorKindProcessRecoveryReceiptNotFound {
					t.Fatal("losing census wrote a receipt or waiver receipt changed", readErr, decodeErr)
				}
			}
			if winner == "census" {
				var code interface{ ExitCode() int }
				if !errors.As(lost, &code) || code.ExitCode() != 4 {
					t.Fatal("losing release command did not conflict", lost)
				}
			} else {
				var code *plugin.ProtocolError
				if !errors.As(lost, &code) || code.ErrorKind() != public.ErrorKindProcessHoldConflict {
					t.Fatal("losing census did not conflict", lost)
				}
			}
		})
	}
}

func TestProcessRecoveryCrashThenStaleReleaseCommand(t *testing.T) {
	binary := buildRecoveryStdioChild(t)
	for _, stage := range []string{"admitted", "recovered"} {
		t.Run(stage, func(t *testing.T) {
			control, saved := crashRecoveryProvider(t, binary)
			router := reopenRecoveryProvider(t, binary, control)
			withProcessDrainCLI(t, router)
			finish := recoveryStdioBegin(t, router, saved.Status)
			if stage == "recovered" {
				if _, err := recoveryStdioApply(t, router, finish); err != nil {
					t.Fatal(err)
				}
			}
			out, err := releaseStdioCommand(t, saved.Status.HoldID, saved.Status.HoldRevision)
			var code interface{ ExitCode() int }
			if !errors.As(err, &code) || code.ExitCode() != 4 || !strings.Contains(out, "process_hold_conflict") {
				t.Fatal("stale release command failed to preserve revision refusal", out, err)
			}
		})
	}
}

func TestProcessRecoveryAdmittedCrashCannotResample(t *testing.T) {
	binary := buildRecoveryStdioChild(t)
	control, saved := crashRecoveryProvider(t, binary)
	finishID := uuid.NewString()
	t.Setenv("WEFT_RECOVERY_FINISH_ID", finishID)
	killRecoveryChild(t, binary, control, "admit")
	router := reopenRecoveryProvider(t, binary, control)
	samples, lists := 0, 0
	ports := workerRecoverHoldPorts{Binding: router.Binding("daemon"), Identity: procidentity.ProcessHostIdentity, Apply: func(_ context.Context, p public.WorkerProcessRecoveryApplyParams) (public.WorkerProcessRecoveryApplyResult, error) {
		return recoveryStdioApply(t, router, p)
	}, List: func(context.Context, host.WorkerListParams) (host.WorkerListResult, error) {
		lists++
		return host.WorkerListResult{}, errors.New("pending receipt cannot authorize inventory replacement")
	}, Census: func(context.Context, public.ProcessRecoveryRecord) ([]execproc.ProcessIdentity, error) {
		samples++
		return nil, nil
	}}
	cmd := newWorkerRecoverHoldCommand(ports)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetContext(t.Context())
	cmd.SetArgs([]string{saved.Status.HoldID, "--expected-revision", "1", "--request-id", finishID, "--json"})
	err := cmd.Execute()
	var exit interface{ ExitCode() int }
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || samples != 0 || lists != 0 {
		t.Fatal("admitted crash authorized resampling", err, samples, lists)
	}
}

func TestProcessRecoveryCLIUsesDurableStdioPorts(t *testing.T) {
	binary := buildRecoveryStdioChild(t)
	control, saved := crashRecoveryProvider(t, binary)
	router := reopenRecoveryProvider(t, binary, control)
	finishID := uuid.NewString()
	beginID, err := public.ProcessRecoveryBeginOperationID(finishID)
	if err != nil {
		t.Fatal(err)
	}
	lists, samples := 0, 0
	premature := false
	ports := workerRecoverHoldPorts{Binding: router.Binding("daemon"), Identity: procidentity.ProcessHostIdentity, Apply: func(_ context.Context, p public.WorkerProcessRecoveryApplyParams) (public.WorkerProcessRecoveryApplyResult, error) {
		return recoveryStdioApply(t, router, p)
	}, List: func(ctx context.Context, p host.WorkerListParams) (host.WorkerListResult, error) {
		lists++
		var raw json.RawMessage
		if err := routeDaemonMethod(ctx, router, "worker-operator", host.MethodWorkerList, p, &raw, func(err error) error { return err }); err != nil {
			return host.WorkerListResult{}, err
		}
		return host.DecodeWorkerListResultForRecovery(raw)
	}, Census: func(context.Context, public.ProcessRecoveryRecord) ([]execproc.ProcessIdentity, error) {
		samples++
		begin := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "read_receipt", HoldID: saved.Status.HoldID, ExpectedHoldRevision: 1, OperationID: beginID, Host: saved.Status.Recovery.Host}
		receipt, err := recoveryStdioApply(t, router, begin)
		if err != nil || !receipt.Replayed || receipt.Action != "begin_census" {
			premature = true
			return nil, errors.New("sample lacks durable begin receipt")
		}
		return nil, nil
	}}
	for _, replayed := range []bool{false, true} {
		cmd := newWorkerRecoverHoldCommand(ports)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(io.Discard)
		cmd.SetContext(t.Context())
		cmd.SetArgs([]string{saved.Status.HoldID, "--expected-revision", "1", "--request-id", finishID, "--json"})
		if err := cmd.Execute(); err != nil {
			t.Fatal("stdio recovery command failed", err, out.String())
		}
		receipt, err := public.DecodeWorkerProcessRecoveryApplyResult(out.Bytes())
		if err != nil || receipt.State != "proven_drained" || receipt.Replayed != replayed || receipt.CensusID != beginID || receipt.ResultingHoldRevision != 3 || lists != 1 || samples != 1 || premature {
			t.Fatal("stdio command lost exact receipt or resampled", err, out.String(), lists, samples)
		}
	}
}

func TestReleaseHoldCommandAfterV71RecoveryUpgrade(t *testing.T) {
	binary := buildRecoveryStdioChild(t)
	control := t.TempDir()
	saved := killRecoveryChild(t, binary, control, "historical")
	router := reopenRecoveryProvider(t, binary, control)
	withProcessDrainCLI(t, router)
	out, _, err := executeProcessDrainList(t, true)
	if err != nil {
		t.Fatal(err)
	}
	var listed host.WorkerListResult
	if err = json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range listed.Workers {
		for _, h := range w.ProcessDrains {
			if h.HoldID == saved.Status.HoldID {
				found = h.HoldRevision == 1 && h.Recovery == nil && h.State == "held_unknown" && h.HeldAt != nil && h.HeldAt.Equal(*saved.Status.HeldAt)
			}
		}
	}
	if !found {
		t.Fatal("upgrade failed to list held historical command target", out)
	}
	p := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: saved.Status.HoldID, ExpectedHoldRevision: 1, OperationID: uuid.NewString(), Host: nativeProcessRecoveryFixtureHost(t), RecoveryDigest: strings.Repeat("c", 64)}
	_, err = recoveryStdioApply(t, router, p)
	var refusal *plugin.ProtocolError
	if !errors.As(err, &refusal) || refusal.ErrorKind() != public.ErrorKindProcessHoldConflict {
		t.Fatal("upgraded record-free hold accepted census", err)
	}
	out, err = releaseStdioCommand(t, saved.Status.HoldID, 1)
	if err != nil {
		t.Fatal("shipped command cannot release upgraded historical hold", err, out)
	}
	receipt, err := public.DecodeWorkerReleaseHoldResult([]byte(out))
	if err != nil || receipt.Audit.ResultingHoldRevision != 2 || receipt.Audit.Disposition != "operator_released_unproven" {
		t.Fatal("upgraded historical command lost audit", err, out)
	}
	out, err = releaseStdioCommand(t, saved.Status.HoldID, 1, receipt.Audit.OperationID)
	if err != nil {
		t.Fatal("historical command retry failed", err, out)
	}
	replayed, err := public.DecodeWorkerReleaseHoldResult([]byte(out))
	before, _ := json.Marshal(receipt.Audit)
	after, _ := json.Marshal(replayed.Audit)
	if err != nil || !replayed.Replayed || !bytes.Equal(before, after) {
		t.Fatal("historical command replay changed audit", err, out)
	}
}
