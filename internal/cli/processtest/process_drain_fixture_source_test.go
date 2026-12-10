package processtest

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
 f:=newTerminalLockFixture(t,audit)
 originalTask,err:=f.store.GetTask(t.Context(),f.taskID);if err!=nil{t.Fatal(err)}
 dbpath:=filepath.Join(f.root,"escalate-crash.db")
 var future public.WorkerLeaseResult
 var b *daemonWorkerBackend
 register:=func(backend *daemonWorkerBackend,profile string){
  redispatchRaceMustCall(t,backend.handleRegister,host.WorkerRegisterParams{Identity:coreworker.WorkerIdentity{WorkerID:"restarted-worker",MaxParallel:1,Engines:[]string{"codex"},Labels:map[string]string{coreworker.ProjectRootLabel:f.root,public.ProcessDrainWorkspaceLabel:profile}}})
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
 }
 if err:=os.WriteFile(filepath.Join(f.root,"dirty.txt"),[]byte("retained uncommitted bytes"),0600);err!=nil{t.Fatal(err)}
 if err:=f.store.Close();err!=nil{t.Fatal(err)}
 reopen:=func(){
  opened,err:=storeinit.OpenSQLite(dbpath,f.root,false);if err!=nil{t.Fatal(err)}
  f.store=opened.(*sqlite.SQLiteStore)
  plugin,err:=weftlocal.New("",weftlocal.WithStore(opened),weftlocal.WithProjectRoot(f.root));if err!=nil{t.Fatal(err)}
  b,err=newDaemonWorkerBackend(plugin);if err!=nil{t.Fatal(err)};audit.track(t,b);b.processDrainDeclared=true
  if mode!="crash-list"{profile:=public.ProcessDrainWorkspacePersistentRoot;if mode=="isolated"{profile=public.ProcessDrainWorkspaceLeaseIsolated};register(b,profile)}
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
