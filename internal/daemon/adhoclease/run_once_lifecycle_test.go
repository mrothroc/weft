//go:build darwin || linux

package adhoclease_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/procidentity"
)

type lifecycleEngine struct {
	ready          chan *executor.Workspace
	stopped        chan struct{}
	duration       time.Duration
	after          func(context.Context, *executor.Workspace) error
	calls          atomic.Int32
	semantic       bool
	release        chan struct{}
	beforeComplete func()
}

func (e *lifecycleEngine) Execute(ctx context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.calls.Add(1)
	defer close(e.stopped)
	e.ready <- ws
	if e.semantic {
		select {
		case <-ctx.Done():
			return gate.StageOutput{}, ctx.Err()
		case <-e.release:
		}
		if e.beforeComplete != nil {
			e.beforeComplete()
		}
		if err := os.WriteFile(filepath.Join(ws.RootDir, "content"), []byte("semantic result\n"), 0600); err != nil {
			return gate.StageOutput{}, err
		}
		out, err := exec.CommandContext(ctx, "git", "-C", ws.RootDir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qam", "semantic result").CombinedOutput()
		return gate.StageOutput{Stage: "work", Data: string(out)}, err
	}
	if e.duration == 0 {
		result := execproc.Run(ctx, execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", "sh -c 'sleep 30 & wait' & wait"}, Dir: ws.RootDir, WaitDelay: time.Second})
		if e.after != nil {
			return gate.StageOutput{}, errors.Join(result.Err, e.after(context.WithoutCancel(ctx), ws))
		}
		return gate.StageOutput{}, result.Err
	}
	timer := time.NewTimer(e.duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return gate.StageOutput{}, ctx.Err()
	case <-timer.C:
	}
	result := execproc.Run(ctx, execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", `i=0; while [ "$i" -lt 100000 ]; do i=$((i+1)); done; printf 'delivered\n' >> content; exec git -c maintenance.auto=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam delivered`}, Dir: ws.RootDir, WaitDelay: time.Second})
	return gate.StageOutput{Stage: "work", Data: "committed fixture delivery"}, result.Err
}

type lifecycleRun struct {
	f           *fixture
	g           adhoclease.Grant
	e           *lifecycleEngine
	lease       executor.TaskLease
	runner      *worker.RunOnceExecutor
	t           *testing.T
	tree        chan []execproc.ProcessIdentity
	probeErrors chan error
	authority   worker.TaskLeaser
}

func newLifecycleRun(t *testing.T, wrappers ...func(executor.EventSink) executor.EventSink) *lifecycleRun {
	return newLifecycleRunWithProvider(t, nil, wrappers...)
}

func newLifecycleRunWithProvider(t *testing.T, wrap func(executor.LeaseWorkspaceProvisioner) executor.LeaseWorkspaceProvisioner, wrappers ...func(executor.EventSink) executor.EventSink) *lifecycleRun {
	return buildLifecycleRun(t, false, wrap, wrappers...)
}
func newSemanticRun(t *testing.T, wrap func(executor.LeaseWorkspaceProvisioner) executor.LeaseWorkspaceProvisioner, wrappers ...func(executor.EventSink) executor.EventSink) *lifecycleRun {
	return buildLifecycleRun(t, true, wrap, wrappers...)
}
func buildLifecycleRun(t *testing.T, semantic bool, wrap func(executor.LeaseWorkspaceProvisioner) executor.LeaseWorkspaceProvisioner, wrappers ...func(executor.EventSink) executor.EventSink) *lifecycleRun {
	t.Helper()
	f := newFixture(t)
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	if !semantic {
		f.config.Now = nil
	}
	var err error
	f.store, err = adhoclease.Open(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	f.request.TTL = 2 * time.Second
	f.request.Cadence = 100 * time.Millisecond
	if semantic {
		f.request.TTL = time.Until(lifecycleDeadline(t))
		f.request.Cadence = f.request.TTL / 2
	}
	git := func(args ...string) {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", f.request.SourceRoot}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(f.request.SourceRoot, "content"), []byte("initial\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	g := f.grant(t)
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{SourceRoot: g.SourceRoot, BaseDir: f.config.Layout.Workspaces()})
	if err != nil {
		t.Fatal(err)
	}
	provider = f.store.GuardWorkspace(g, provider.(executor.LeaseWorkspaceProvisioner))
	if wrap != nil {
		provider = wrap(provider.(executor.LeaseWorkspaceProvisioner))
	}
	reporter := f.store.NewReporter(g, nil)
	engine := &lifecycleEngine{ready: make(chan *executor.Workspace, 1), stopped: make(chan struct{}), semantic: semantic, release: make(chan struct{})}
	factory := worker.EngineFactory(func(string) (executor.RuntimeEngine, error) { return engine, nil })
	capabilities := runcomposition.NewCapabilities(nil)
	lease := executor.TaskLease{Run: g.Run, LeaseToken: g.Run.Lease.Token, LeaseGeneration: g.Run.Lease.Generation, ExecutionID: g.OwnerID, TaskSpec: []byte(`{"task":{"title":"fixture","description":"fixture"}}`), LeaseTimeout: g.TTL, RequiredEngine: "fixture", Contract: executor.TaskContract{WorkspaceMode: "worktree", ExecutionTimeout: time.Until(lifecycleDeadline(t))}}
	config := worker.RunOnceConfig{Reporter: reporter, Provisioner: provider, EngineFactory: factory, Gates: capabilities.GateRunner(), Workflow: capabilities.Workflow(reporter, factory, provider)}
	if len(wrappers) > 0 {
		config.WrapSink = wrappers[0]
	}
	runner := worker.NewRunOnceExecutor(config)
	r := &lifecycleRun{f: f, g: g, e: engine, lease: lease, runner: runner, t: t, tree: make(chan []execproc.ProcessIdentity, 1), probeErrors: make(chan error, 1)}
	if semantic {
		r.authority, err = newSemanticAuthority(g, f.config.Now)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		r.authority = &timedAuthority{authority: f.store.Authority(g), t: t, grant: g}
	}
	return r
}

type lifecycleObservation struct {
	o   worker.RunObservation
	err error
}

func (r *lifecycleRun) start(ctx context.Context) <-chan lifecycleObservation {
	return r.startWithAuthority(ctx, r.authority)
}
func (r *lifecycleRun) startWithAuthority(parent context.Context, authority worker.TaskLeaser) <-chan lifecycleObservation {
	ctx, cancel := context.WithCancel(parent)
	joined := make(chan struct{})
	result := make(chan lifecycleObservation, 1)
	r.t.Cleanup(func() { cancel(); <-joined })
	go func() {
		defer close(joined)
		defer close(result)
		ctx := r.f.store.ProcessContext(ctx, r.g)
		ctx = execproc.WithProcessIdentityProbe(ctx, &treeEventProbe{delegate: procidentity.ExecutionProbe{}, tree: r.tree, errors: r.probeErrors})
		o, err := r.runner.RunOnce(ctx, worker.RunInput{Lease: r.lease, Authority: authority, RenewalCadence: r.g.Cadence, NextSequence: 1})
		if timed, ok := authority.(*timedAuthority); ok {
			timed.report(err)
		}
		result <- lifecycleObservation{o, err}
	}()
	return result
}
func lifecycleReady(t *testing.T, r *lifecycleRun) *executor.Workspace {
	t.Helper()
	ctx, cancel := lifecycleWaitContext(t)
	defer cancel()
	select {
	case ws := <-r.e.ready:
		return ws
	case <-ctx.Done():
		t.Fatal("engine never started:", ctx.Err())
		return nil
	}
}
func lifecycleJoined(t *testing.T, r *lifecycleRun, result <-chan lifecycleObservation) lifecycleObservation {
	t.Helper()
	ctx, cancel := lifecycleWaitContext(t)
	defer cancel()
	select {
	case got := <-result:
		select {
		case <-r.e.stopped:
		default:
			t.Fatal("engine not joined")
		}
		if r.e.calls.Load() != 1 {
			t.Fatal("engine ran twice")
		}
		return got
	case <-ctx.Done():
		t.Fatal("run did not stop:", ctx.Err())
		return lifecycleObservation{}
	}
}
func terminalRows(t *testing.T, r *lifecycleRun) int {
	t.Helper()
	var n int
	if err := r.f.db.QueryRow("SELECT count(*) FROM adhoc_operations WHERE run_id=? AND kind IN ('complete','fail','escalate')", r.g.Run.RunID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func TestAdhocLeaseLossNoWrites(t *testing.T) {
	r := newLifecycleRun(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	op := operation(t, "fixture_write")
	private := executor.WithLeaseBinding(t.Context(), r.g.Binding())
	if err := r.f.store.RecordIntent(private, r.g, op, adhoclease.Active); err != nil {
		t.Fatal(err)
	}
	attempted := make(chan error, 1)
	r.e.after = func(ctx context.Context, ws *executor.Workspace) error {
		err := r.f.store.WithGrantEffect(ctx, r.g, op, adhoclease.Active, func() error {
			return os.WriteFile(filepath.Join(ws.RootDir, "forbidden"), []byte("late mutation"), 0600)
		})
		attempted <- err
		return nil
	}
	result := r.start(ctx)
	ws := lifecycleReady(t, r)
	owned := waitOwnedTree(t, r)
	positive := operation(t, "positive_write")
	if err := r.f.store.RecordIntent(private, r.g, positive, adhoclease.Active); err != nil {
		t.Fatal(err)
	}
	if err := r.f.store.WithGrantEffect(private, r.g, positive, adhoclease.Active, func() error {
		return os.WriteFile(filepath.Join(ws.RootDir, "positive"), []byte("admitted write"), 0600)
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.f.store.Fence(private, r.g); err != nil {
		t.Fatal(err)
	}
	got := lifecycleJoined(t, r, result)
	assertOwnedGone(t, owned)
	var lost *executor.LeaseLostError
	if !errors.As(got.err, &lost) {
		t.Fatalf("missing typed loss: %v", got.err)
	}
	if err := <-attempted; err == nil {
		t.Error("stale generation admitted a physical write")
	}
	if _, err := os.Stat(filepath.Join(ws.RootDir, "forbidden")); !os.IsNotExist(err) {
		t.Fatalf("post-loss physical write occurred: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(ws.RootDir, "positive")); err != nil || string(data) != "admitted write" {
		t.Fatal("missing physical-write positive control")
	}
	if terminalRows(t, r) != 0 || got.o.Terminal.Attempted {
		t.Fatal("lease loser submitted fallback terminal")
	}
}
func TestAdhocRenewalAcrossTTLs(t *testing.T) {
	r := newLifecycleRun(t)
	r.e.duration = 2*r.g.TTL + 300*time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start := time.Now()
	result := r.start(ctx)
	ws := lifecycleReady(t, r)
	got := lifecycleJoined(t, r, result)
	if got.err != nil || !got.o.Terminal.Confirmed || got.o.Terminal.Kind != executor.TerminalReportComplete || terminalRows(t, r) != 1 {
		t.Fatalf("renewed run did not complete: %v %+v", got.err, got.o.Terminal)
	}
	if time.Since(start) <= r.g.TTL {
		t.Fatal("run never exceeded TTL")
	}
	if _, err := os.Stat(ws.RootDir); !os.IsNotExist(err) {
		t.Fatal("completed per-lease workspace not removed")
	}
	if ws.RootDir == r.g.SourceRoot {
		t.Fatal("engine ran in live checkout")
	}
}

// stoppedHeartbeatTransport loses requests after a real bootstrap renewal.
// It never returns an invented acknowledgement or updates authority while paused.
type stoppedHeartbeatTransport struct {
	authority *adhoclease.Authority
	paused    atomic.Bool
	mu        sync.Mutex
}

func (a *stoppedHeartbeatTransport) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	return a.authority.LeaseTask(ctx)
}
func (a *stoppedHeartbeatTransport) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	a.mu.Lock()
	if a.paused.Load() {
		a.mu.Unlock()
		<-ctx.Done()
		return worker.LeaseRenewal{}, ctx.Err()
	}
	defer a.mu.Unlock()
	return a.authority.RenewLease(ctx, ref)
}
func (a *stoppedHeartbeatTransport) pause() { a.mu.Lock(); defer a.mu.Unlock(); a.paused.Store(true) }
func TestAdhocHeartbeatStoppedExpires(t *testing.T) {
	r := newLifecycleRun(t)
	transport := &stoppedHeartbeatTransport{authority: r.f.store.Authority(r.g)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := r.startWithAuthority(ctx, transport)
	ws := lifecycleReady(t, r)
	owned := waitOwnedTree(t, r)
	transport.pause() // Join any admitted renewal before freezing the expiry control.
	var before string
	if err := r.f.db.QueryRow("SELECT expires_at FROM adhoc_grants WHERE lease_token=?", r.g.Run.Lease.Token).Scan(&before); err != nil {
		t.Fatal(err)
	}
	got := lifecycleJoined(t, r, result)
	var lost *executor.LeaseLostError
	if !errors.As(got.err, &lost) {
		t.Fatalf("lost heartbeat did not stop run: %v", got.err)
	}
	assertOwnedGone(t, owned)
	// Missing renewals may stop execution before expiry. At the real TTL boundary,
	// the store independently refuses an effect and cannot extend the deadline.
	deadline, err := timefmt.Parse(before)
	if err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(time.Until(deadline.Add(30 * time.Millisecond)))
	defer timer.Stop()
	<-timer.C
	after := ""
	if err := r.f.db.QueryRow("SELECT expires_at FROM adhoc_grants WHERE lease_token=?", r.g.Run.Lease.Token).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("stopped heartbeat renewed authority: before=%s after=%s", before, after)
	}
	op := operation(t, "expired_write")
	expiryErr := r.f.store.RecordIntent(executor.WithLeaseBinding(t.Context(), r.g.Binding()), r.g, op, adhoclease.Active)
	var expired *executor.LeaseLostError
	if !errors.As(expiryErr, &expired) || expired.Loss.Reason != executor.LeaseLossExpired {
		t.Fatalf("past-TTL authority did not expire: %v", expiryErr)
	}
	if terminalRows(t, r) != 0 || got.o.Terminal.Attempted {
		t.Fatal("heartbeat loss submitted fallback terminal")
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatal("expired owner removed recovery workspace")
	}
}
func TestAdhocCancellationOwnedProcessIntegration(t *testing.T) {
	r := newLifecycleRun(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := r.start(ctx)
	ws := lifecycleReady(t, r)
	owned := waitOwnedTree(t, r)
	cancel()
	got := lifecycleJoined(t, r, result)
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("missing interruption: %v", got.err)
	}
	assertOwnedGone(t, owned)
	if terminalRows(t, r) != 0 || got.o.Terminal.Attempted {
		t.Fatal("interruption fabricated provider report")
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatal("interruption did not retain recovery workspace")
	}
}
func waitOwnedTree(t *testing.T, r *lifecycleRun) []execproc.ProcessIdentity {
	t.Helper()
	ctx, cancel := lifecycleWaitContext(t)
	defer cancel()
	select {
	case owned := <-r.tree:
		t.Cleanup(func() { cleanupOwnedProcesses(t, owned) })
		return owned
	case err := <-r.probeErrors:
		t.Fatal("independent process census unavailable:", err)
	case <-r.e.stopped:
		t.Fatal("no independent engine parent/child/grandchild positive control: engine stopped before census event")
	case <-ctx.Done():
		t.Fatal("no independent engine parent/child/grandchild positive control:", ctx.Err())
	}
	return nil
}
func assertOwnedGone(t *testing.T, owned []execproc.ProcessIdentity) {
	t.Helper()
	census, err := (procidentity.ExecutionProbe{}).Census(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range owned {
		alive := false
		for _, live := range census {
			if live.PID == want.PID && live.Birth == want.Birth && !live.Zombie {
				alive = true
				t.Errorf("owned process survives: PID %d birth %s", live.PID, live.Birth)
			}
		}
		if !alive {
			t.Logf("owned PID %d birth %s: no surviving live identity", want.PID, want.Birth)
		}
	}
}
