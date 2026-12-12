package cli

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// The overlay adds a helper to a temporary build of the real pluginserver test
// package. No helper source or binary is written into the checkout, and the
// helper can use that package's existing isolated SQLite/bridge fixture.
const schedulerRenewalStdioHelper = `package pluginserver
import (
 "context"
 "encoding/json"
 "errors"
 "os"
 "path/filepath"
 "testing"
 "time"
 "wefthq.dev/weft/core/plugin/daemonproto"
 hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
 weftlocal "wefthq.dev/weft/plugins/weft-local"
)
func TestSchedulerRenewalStdioHelper(t *testing.T) {
 root:=os.Getenv("WEFT_RENEWAL_PROBE_ROOT")
 if root=="" {return}
 f:=newRedispatchFixture(t)
 id:=f.createTask(t,"stdio renewal")
 ctx,cancel:=context.WithCancel(context.Background());defer cancel()
 f.backend.queue=weftlocal.NewSDLCQueueProvider(ctx,f.store,f.backend.claimer,schedulerAgentID,1800*time.Millisecond,time.Hour)
 r:=NewRegistry()
 s:=struct {
  TaskID string
  ReleaseID string
  Token string
  ExpiresAt time.Time
  Extends int
  Acks int
  Reaped int
  ClaimedBy string
  Status string
 }{TaskID:id,ReleaseID:f.releaseID}
 write:=func(name string,value any) error {
  data,err:=json.Marshal(value);if err!=nil{return err}
  path:=filepath.Join(root,name)
  if err=os.WriteFile(path+".tmp",data,0600);err!=nil{return err}
  return os.Rename(path+".tmp",path)
 }
 snapshot:=func() error {
  task,err:=f.store.GetTask(ctx,id);if err!=nil{return err}
  s.ClaimedBy=task.ClaimedBy;s.Status=string(task.Status);return write("snapshot",s)
 }
 // The keyless contract read can overlap Extend. Keep it out of the
 // snapshot writer shared by globally ordered v1 leases and commands
 // for this one acquisition. It changes no observed state.
 r.Register(hostproto.ComponentDaemon,daemonproto.MethodSchedulerLifecycleContract,f.backend.handleLifecycleContract)
 methods:=map[string]MethodHandler{
 daemonproto.MethodSchedulerLifecycleApply:f.backend.handleLifecycleApply,
 daemonproto.MethodSchedulerLeaseLost:f.backend.handleLeaseLost,
 daemonproto.MethodSchedulerLease:f.backend.handleLease,
  daemonproto.MethodSchedulerExtend:f.backend.handleExtend,
  daemonproto.MethodSchedulerAck:f.backend.handleAck,
  daemonproto.MethodSchedulerNack:f.backend.handleNack,
  daemonproto.MethodSchedulerFail:f.backend.handleFail,
 }
 for method,handler:=range methods {
  r.Register(hostproto.ComponentDaemon,method,func(ctx context.Context,params json.RawMessage)(json.RawMessage,error){
   control,_:=os.ReadFile(filepath.Join(root,"control"));mode:=string(control)
   if method==daemonproto.MethodSchedulerLease && mode=="reap" {
    summary,err:=f.backend.queue.ReapExpiredLeases(ctx)
    deferredOnly:=summary.Deferred>0&&summary.Released==0&&summary.Retired==0&&!errors.Is(err,context.DeadlineExceeded)&&!errors.Is(err,context.Canceled)
    if err!=nil&&!deferredOnly{return nil,err}
    s.Reaped+=summary.Released
   }
   if method==daemonproto.MethodSchedulerExtend {
    s.Extends++
    if mode=="exit" {if err:=snapshot();err!=nil{return nil,err};os.Exit(0)}
    if mode=="unknown" {
     var p daemonproto.SchedulerExtendParams;if err:=json.Unmarshal(params,&p);err!=nil{return nil,err}
     if _,err:=f.backend.queue.UpdateAcquisition(ctx,p.Acquisition,daemonproto.MethodSchedulerNack,0);err!=nil{return nil,err}
    }
   }
   result,err:=handler(ctx,params)
   if err==nil {
    if method==daemonproto.MethodSchedulerLease {
     var lease daemonproto.SchedulerWorkLease;if e:=json.Unmarshal(result,&lease);e!=nil{return nil,e}
     s.Token=lease.LeaseToken;s.ExpiresAt=lease.ExpiresAt
    }
    if method==daemonproto.MethodSchedulerExtend {
     var reply daemonproto.SchedulerExtendResult;if e:=json.Unmarshal(result,&reply);e!=nil{return nil,e}
     s.ExpiresAt=reply.ExpiresAt
    }
    if method==daemonproto.MethodSchedulerAck {s.Acks++}
   }
   if e:=snapshot();e!=nil{return nil,e}
   if method==daemonproto.MethodSchedulerExtend && mode=="delay" {
    if e:=write("delayed",true);e!=nil{return nil,e}
    timer:=time.NewTicker(time.Millisecond);defer timer.Stop()
    for {if _,e:=os.Stat(filepath.Join(root,"release"));e==nil{break};select{case <-timer.C:case <-ctx.Done():return nil,ctx.Err()}}
    if e:=write("late-reply",true);e!=nil{return nil,e}
   }
   return result,err
  })
 }
 if err:=snapshot();err!=nil{t.Fatal(err)}
 if err:=NewServer("renewal-fixture","1.0.0",[]string{"daemon"},r).Serve(ctx,os.Stdin,os.Stdout);err!=nil{t.Fatal(err)}
}
`

type stdioRenewalSnapshot struct {
	TaskID, ReleaseID, Token string
	ExpiresAt                time.Time
	Extends, Acks, Reaped    int
	ClaimedBy, Status        string
}

func buildSchedulerRenewalStdioHelper(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "probe_test.go")
	if err = os.WriteFile(source, []byte(schedulerRenewalStdioHelper), 0600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(root, "plugins", "weft-local", "pluginserver", "renewal_stdio_probe_test.go"): source}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "overlay.json")
	if err = os.WriteFile(path, overlay, 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "renewal-plugin")
	build := exec.CommandContext(t.Context(), "go", "test", "-c", "-overlay", path, "-o", binary, "./plugins/weft-local/pluginserver")
	build.Dir = root
	if out, err := cliartifact.RunSharedCompile(t.Context(), build); err != nil {
		t.Fatalf("build real stdio renewal helper: %v\n%s", err, out)
	}
	// Pay the first-exec scan before starting the handshake budget.
	warm := exec.CommandContext(t.Context(), binary, "-test.run=^$")
	if out, err := warm.CombinedOutput(); err != nil {
		t.Fatalf("warm stdio helper: %v\n%s", err, out)
	}
	return binary
}

type schedulerStdioProbe struct {
	root    string
	backend *pluginSchedulerBackend
}

func (p schedulerStdioProbe) control(t *testing.T, mode string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(p.root, "control"), []byte(mode), 0600); err != nil {
		t.Fatal(err)
	}
}
func (p schedulerStdioProbe) snapshot(t *testing.T) stdioRenewalSnapshot {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(p.root, "snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	var s stdioRenewalSnapshot
	if err = json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}
func (p schedulerStdioProbe) marker(name string) bool {
	_, err := os.Stat(filepath.Join(p.root, name))
	return err == nil
}
func (p schedulerStdioProbe) release(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(p.root, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
}
func newSchedulerStdioProbe(t *testing.T, binary string) schedulerStdioProbe {
	t.Helper()
	root := t.TempDir()
	childTemp := filepath.Join(root, "tmp")
	if err := os.Mkdir(childTemp, 0700); err != nil {
		t.Fatal(err)
	}
	tr := plugin.NewStdioTransport(binary, "-test.run=^TestSchedulerRenewalStdioHelper$")
	tr.SetEnv("WEFT_RENEWAL_PROBE_ROOT", root)
	tr.SetEnv("TMPDIR", childTemp)
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	if _, err := plugin.ExchangeHandshake(tr, slog.Default(), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Source: plugin.SourceProject, Dir: root, Manifest: &plugin.Manifest{Name: "renewal-fixture", Version: "1.0.0", Transport: "stdio", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true}})}}, tr)
	t.Cleanup(func() { _ = pm.Close() })
	p := schedulerStdioProbe{root: root, backend: newPluginSchedulerBackend(plugin.NewComponentRouter(pm))}
	waitCLIRenewal(t, "plugin fixture did not initialize", func() bool { return p.marker("snapshot") })
	return p
}
func (p schedulerStdioProbe) owner(t *testing.T) (*scheduler.QueueLeaseOwner, daemon.WorkLease) {
	t.Helper()
	s := p.snapshot(t)
	ctx, cancel := context.WithTimeout(t.Context(), cliRenewalWaitBudget)
	t.Cleanup(cancel)
	lease, err := p.backend.Lease(ctx, daemon.FrontierWindow{IDs: []string{s.ReleaseID}})
	if err != nil {
		t.Fatalf("owner lease: no reply within %s: %v", cliRenewalWaitBudget, err)
	}
	owner, err := scheduler.NewQueueLeaseOwner(ctx, p.backend, lease, time.Minute, scheduler.QueueLeaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Retire)
	return owner, lease
}

func TestSchedulerRenewal_StdioLiveAndSettlement(t *testing.T) {
	cliartifact.ParallelProcess(t)
	p := newSchedulerStdioProbe(t, buildSchedulerRenewalStdioHelper(t))
	owner, lease := p.owner(t)
	beginWork := daemonLifecycleBeginWorkSession(p.backend.router)
	sessionID, err := beginWork(owner.Context(), lease.Item.Key, "renewal-fixture", lease.RepoRoot)
	if err != nil || sessionID == "" {
		t.Fatalf("begin work for live stdio acquisition: session=%q err=%v", sessionID, err)
	}
	waitCLIRenewal(t, "original stdio acquisition did not expire", func() bool {
		return time.Now().After(lease.ExpiresAt)
	})
	p.control(t, "reap")
	reapCtx, reapCancel := context.WithTimeout(t.Context(), cliRenewalWaitBudget)
	_, err = p.backend.Lease(reapCtx, daemon.FrontierWindow{IDs: []string{p.snapshot(t).ReleaseID}})
	reapCancel()
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lease after reap: no reply within %s", cliRenewalWaitBudget)
	}
	if !errors.Is(err, daemon.ErrNoWork) {
		t.Fatalf("running task leasable after original expiry: %v", err)
	}
	s := p.snapshot(t)
	if s.Reaped != 0 || s.ClaimedBy != "daemon" || s.Status != "claimed" || s.Extends < 3 || !s.ExpiresAt.After(time.Now()) {
		t.Fatalf("running claim was released: %+v", s)
	}
	// Delay an accepted extension reply; Ack must wait behind the real server
	// request, while stopping local renewal cancels only the host wait.
	p.control(t, "delay")
	waitCLIRenewal(t, "renewal request did not reach stdio barrier", func() bool { return p.marker("delayed") })
	owner.StopMaintenance()
	ack := make(chan error, 1)
	go func() {
		lifecycle := newPluginLifecycleBackend(p.backend.router)
		if err := lifecycle.CompleteTask(owner.Context(), lease.Item.Key, "completed under live stdio authority"); err != nil {
			ack <- err
			return
		}
		ack <- p.backend.Ack(owner.Context(), lease.LeaseToken)
	}()
	select {
	case err := <-ack:
		t.Fatalf("Ack passed blocked provider request: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	p.release(t)
	select {
	case err := <-ack:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Ack did not finish after extension reply")
	}
	owner.Retire()
	before := p.snapshot(t)
	if before.Acks != 1 {
		t.Fatalf("missing stdio settlement: %+v", before)
	}
	timer := time.NewTimer(700 * time.Millisecond)
	defer timer.Stop()
	<-timer.C
	if after := p.snapshot(t); after.Extends != before.Extends {
		t.Fatal("settled owner resumed renewal after late reply")
	}
	if _, err = p.backend.Extend(owner.Context(), lease.LeaseToken, time.Second); err == nil {
		t.Fatalf("settled token mapping=%v, want ErrLeaseUnknown", err)
	}
}

func TestSchedulerRenewal_StdioLossStopsMaintenance(t *testing.T) {
	cliartifact.ParallelProcess(t)
	binary := buildSchedulerRenewalStdioHelper(t)
	for _, mode := range []string{"unknown", "delay", "exit"} {
		t.Run(mode, func(t *testing.T) {
			p := newSchedulerStdioProbe(t, binary)
			owner, _ := p.owner(t)
			p.control(t, mode)
			waitCLIRenewal(t, "stdio loss did not cancel attempt", func() bool { return owner.Context().Err() != nil })
			if owner.CanSettle() || !owner.MaintenanceClosed() {
				t.Fatal("lost acquisition retained fallback authority or maintenance")
			}
			if mode == "delay" {
				if !p.marker("delayed") {
					t.Fatal("expiry did not cross an in-flight provider reply")
				}
				p.release(t)
				waitCLIRenewal(t, "delayed reply not released", func() bool { return p.marker("late-reply") })
			}
			before := p.snapshot(t)
			timer := time.NewTimer(700 * time.Millisecond)
			defer timer.Stop()
			<-timer.C
			after := p.snapshot(t)
			if after.Extends != before.Extends || after.Acks != 0 {
				t.Fatalf("loss launched replacement maintenance or settlement: before=%+v after=%+v", before, after)
			}
		})
	}
}

// Only the first extension reaches the real backend, so a later pending remote
// mutation cannot be mistaken for the host's confirmed acknowledgment below.
type stdioAcknowledgmentQueue struct {
	daemon.Queue
	calls  atomic.Int32
	expiry time.Time
}

func (q *stdioAcknowledgmentQueue) Extend(ctx context.Context, token string, by time.Duration) (time.Time, error) {
	if q.calls.Add(1) > 1 {
		<-ctx.Done()
		return time.Time{}, ctx.Err()
	}
	e, err := q.Queue.Extend(ctx, token, by)
	q.expiry = e
	return e, err
}
func TestSchedulerRenewal_StdioAcknowledgedDeadline(t *testing.T) {
	cliartifact.ParallelProcess(t)
	p := newSchedulerStdioProbe(t, buildSchedulerRenewalStdioHelper(t))
	s := p.snapshot(t)
	lease, err := p.backend.Lease(t.Context(), daemon.FrontierWindow{IDs: []string{s.ReleaseID}})
	if err != nil {
		t.Fatal(err)
	}
	q := &stdioAcknowledgmentQueue{Queue: p.backend}
	var window time.Duration
	var capture sync.Once
	now := func() time.Time { at := time.Now(); capture.Do(func() { window = lease.ExpiresAt.Sub(at) }); return at }
	owner, err := scheduler.NewQueueLeaseOwner(t.Context(), q, lease, time.Minute, scheduler.QueueLeaseOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Retire()
	owner.StopMaintenance()
	// Shared-clock stdio preserves the provider's expiry, with both the clock
	// tolerance and worker margin deducted from its locally usable authority.
	tau := min(window/100, 100*time.Millisecond)
	if q.expiry.IsZero() || q.expiry.Sub(owner.Deadline()) < tau+tau/2 {
		t.Fatalf("stdio acknowledgment did not reserve tolerance plus margin: expiry=%s deadline=%s tolerance=%s", q.expiry, owner.Deadline(), tau)
	}
}

// cliRenewalWaitBudget is the per-round-trip wait budget for the stdio renewal
// fixture. Every host wait that could otherwise block forever uses it.
const cliRenewalWaitBudget = 12 * time.Second

func waitCLIRenewal(t *testing.T, description string, condition func() bool) {
	t.Helper()
	deadline := time.NewTimer(cliRenewalWaitBudget)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !condition() {
		select {
		case <-deadline.C:
			t.Fatal(description)
		case <-tick.C:
		}
	}
}
