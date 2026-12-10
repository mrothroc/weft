//go:build darwin || linux

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/testutil/fixturephase"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/runcomposition"
)

// No lease bearer is written to the capacity ledger or failure diagnostics.
type hardeningCapacityUnit struct {
	WorkerID, TaskID, ExecutionID, RunID, LeaseID, Generation string
	Held                                                      bool
	Drain                                                     *public.ProcessDrain
	Reports                                                   int
}
type hardeningCapacityReceipt struct {
	Arm, Evidence, Store                    string
	Workers, Instances, Completed, Renewals int
	Units                                   []hardeningCapacityUnit
	Holds                                   []public.WorkerProcessDrainStatus
}
type hardeningCapacityOracle struct{ First, Next []string }
type hardeningCapacityPoll struct {
	Index int
	Lease *executor.TaskLease
	Err   error
}
type hardeningCapacityTerminal struct {
	Index int
	Err   error
}

type hardeningCapacityWave struct {
	t            *testing.T
	ctx          context.Context
	cancel       context.CancelFunc
	registered   chan int
	phased       chan int
	phaseEpoch   time.Time
	pollStart    chan struct{}
	start        chan struct{}
	polls        chan hardeningCapacityPoll
	entered      chan int
	terminals    chan hardeningCapacityTerminal
	heartbeats   chan int
	renewalReady chan int
	retired      chan int
	renewals     atomic.Int32
	done         chan error
	release      chan struct{}
	park         atomic.Bool
	released     sync.Once
	joined       bool
	started      int
	backends     []*hardeningCapacityBackend
	units        []hardeningCapacityUnit
	mu           sync.Mutex
}

// Embedding preserves the actual backend's optional interfaces. Only these
// explicitly named calls add barriers/observations; each delegates unchanged.
type hardeningCapacityBackend struct {
	*pluginWorkerBackend
	wave       *hardeningCapacityWave
	index      int
	polled     atomic.Bool
	renewals   atomic.Int32
	acquired   atomic.Bool
	secondPoll atomic.Bool
	registered bool
	firstBeat  fixturephase.First
}

func (b *hardeningCapacityBackend) Register(ctx context.Context, id worker.WorkerIdentity) (worker.RegisterResponse, error) {
	response, err := b.pluginWorkerBackend.Register(ctx, id)
	if err == nil && response.Accepted && !b.registered {
		b.wave.registered <- b.index
		select {
		case <-b.wave.start:
		case <-ctx.Done():
			return response, ctx.Err()
		}
		target := b.wave.phaseEpoch.Add(fixturephase.Offset(fixturephase.Cadence, b.index, cap(b.wave.registered)))
		if err := fixturephase.Wait(ctx, target); err != nil {
			return response, err
		}
		b.registered = true
		b.firstBeat.Schedule(target.Add(fixturephase.Cadence))
		b.wave.phased <- b.index
	}
	return response, err
}
func (b *hardeningCapacityBackend) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	if !b.polled.CompareAndSwap(false, true) {
		if b.acquired.Load() && b.secondPoll.CompareAndSwap(false, true) {
			b.wave.retired <- b.index
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	select {
	case <-b.wave.pollStart:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	lease, err := b.pluginWorkerBackend.LeaseTask(ctx)
	if err == nil && lease != nil {
		b.acquired.Store(true)
		binding := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
		b.wave.mu.Lock()
		b.wave.units[b.index] = hardeningCapacityUnit{WorkerID: fmt.Sprintf("capacity-worker-%d", b.index), TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, RunID: lease.Run.RunID, LeaseID: worker.LeaseID(binding), Generation: binding.Generation}
		b.wave.mu.Unlock()
	}
	b.wave.polls <- hardeningCapacityPoll{b.index, lease, err}
	return lease, err
}
func (b *hardeningCapacityBackend) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	ack, err := b.pluginWorkerBackend.RenewLease(ctx, ref)
	if err == nil {
		b.wave.renewals.Add(1)
		if b.renewals.Add(1) == 2 {
			b.wave.renewalReady <- b.index
		}
	}
	return ack, err
}
func (b *hardeningCapacityBackend) Heartbeat(ctx context.Context) (worker.HeartbeatResponse, error) {
	b.firstBeat.Observe(b.wave.t.Log, "G/Composed", "heartbeat", b.index)
	response, err := b.pluginWorkerBackend.Heartbeat(ctx)
	if b.wave.park.Load() && err == nil {
		b.wave.heartbeats <- b.index
		<-ctx.Done() // Park after the actual native receipt, never inside store SQL.
	}
	return response, err
}
func (b *hardeningCapacityBackend) Complete(ctx context.Context, token string, result executor.RunResult) error {
	drain := executor.ProcessDrainEvidenceFromContext(ctx)
	err := b.pluginWorkerBackend.Complete(ctx, token, result)
	b.terminal(drain, err)
	return err
}
func (b *hardeningCapacityBackend) Fail(ctx context.Context, token, reason string) error {
	return b.FailWithDrain(ctx, token, reason, executor.ProcessDrainEvidenceFromContext(ctx))
}
func (b *hardeningCapacityBackend) FailWithDrain(ctx context.Context, token, reason string, d executor.DrainEvidence) error {
	err := b.pluginWorkerBackend.FailWithDrain(ctx, token, reason, d)
	b.terminal(d, err)
	return err
}
func (b *hardeningCapacityBackend) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	return b.EscalateWithDrain(ctx, token, event, executor.ProcessDrainEvidenceFromContext(ctx))
}
func (b *hardeningCapacityBackend) EscalateWithDrain(ctx context.Context, token string, event executor.EscalationEvent, d executor.DrainEvidence) error {
	err := b.pluginWorkerBackend.EscalateWithDrain(ctx, token, event, d)
	b.terminal(d, err)
	return err
}
func (b *hardeningCapacityBackend) terminal(d executor.DrainEvidence, err error) {
	copy := executor.CloneDrainEvidence(&d)
	b.wave.mu.Lock()
	unit := &b.wave.units[b.index]
	unit.Reports++
	unit.Drain = &public.ProcessDrain{State: copy.State, Evidence: copy.Evidence, Reason: copy.Reason}
	b.wave.mu.Unlock()
	b.wave.terminals <- hardeningCapacityTerminal{b.index, err}
}

type hardeningCapacityWorkspace struct{ root string }

func (p hardeningCapacityWorkspace) identity(index int, engines []string) worker.WorkerIdentity {
	return worker.WorkerIdentity{WorkerID: fmt.Sprintf("capacity-worker-%d", index), Engines: engines, MaxParallel: 1, Labels: map[string]string{
		worker.ProjectRootLabel:                 p.root,
		public.ProcessDrainWorkspaceLabel:       public.ProcessDrainWorkspaceLeaseIsolated,
		public.ExternalEffectWorkspaceKindLabel: public.ExternalEffectWorkspaceTmpdir,
		// Acquisition records each tmpdir run's allocation under this root and
		// refuses a tmpdir registration without one.
		public.ExternalEffectRuntimeLocatorLabel: filepath.Join(p.root, "tmpdir-allocations"),
	}}
}

func (p hardeningCapacityWorkspace) Provision(_ context.Context, o executor.ProvisionOpts) (*executor.Workspace, error) {
	root, err := os.MkdirTemp(p.root, "capacity-work-")
	return &executor.Workspace{RootDir: root, TaskID: o.TaskID}, err
}
func (p hardeningCapacityWorkspace) Cleanup(_ context.Context, ws *executor.Workspace) error {
	relative, err := filepath.Rel(p.root, ws.RootDir)
	if err != nil || !filepath.IsLocal(relative) {
		return errors.New("workspace escaped capacity fixture")
	}
	files, err := os.OpenRoot(p.root)
	if err != nil {
		return err
	}
	defer func() { _ = files.Close() }() // Preserve cleanup result; directory-handle close is best effort.
	return files.RemoveAll(relative)
}

type hardeningCapacityEngine struct {
	wave  *hardeningCapacityWave
	index int
	probe execproc.ProcessIdentityProbe
}

func (e hardeningCapacityEngine) Execute(ctx context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	ctx = execproc.WithProcessIdentityProbe(ctx, e.probe)
	//nolint:gosec // G702: parent writes and warms this private fake engine with WriteFakeEngine; no installed program participates.
	cmd := exec.CommandContext(ctx, os.Getenv("GO_WORKER_HARDENING_ENGINE"))
	cmd.Dir = ws.RootDir
	ready, output, err := os.Pipe()
	if err != nil {
		return gate.StageOutput{}, err
	}
	defer func() { _ = ready.Close(); _ = output.Close() }() // Best-effort owned descriptor cleanup.
	input, err := cmd.StdinPipe()
	if err != nil {
		return gate.StageOutput{}, err
	}
	defer func() { _ = input.Close() }() // Best-effort owned descriptor cleanup after join.
	cmd.ExtraFiles = []*os.File{output}
	execproc.ConfigureCommand(cmd)
	if err := execproc.StartObserved(ctx, cmd); err != nil {
		return gate.StageOutput{}, err
	}
	_ = output.Close() // The started child owns its duplicate.
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = execproc.WaitObserved(ctx, cmd)
		}
	}() // Only this test's started child.
	line, err := bufio.NewReader(ready).ReadString('\n')
	if err != nil || line != "ready\n" {
		return gate.StageOutput{}, errors.New("capacity fake-engine barrier missing")
	}
	e.wave.entered <- e.index
	select {
	case <-e.wave.release:
	case <-ctx.Done():
		return gate.StageOutput{}, ctx.Err()
	}
	if _, err := fmt.Fprintln(input, "complete"); err != nil {
		return gate.StageOutput{}, err
	}
	_ = input.Close()
	err = execproc.WaitObserved(ctx, cmd)
	return gate.StageOutput{Data: "capacity fixture result"}, err
}

func hardeningCapacityAwait[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(60 * time.Second):
		t.Fatal("hang watchdog: capacity phase missing")
		var zero T
		return zero
	}
}
func hardeningCapacityStart(t *testing.T, root string, probes []*heldSlotCensusProbe) *hardeningCapacityWave {
	t.Helper()
	defer hardeningHostPhase(t, "registrations-cohort")()
	ctx, cancel := context.WithCancel(t.Context())
	w := &hardeningCapacityWave{t: t, ctx: ctx, cancel: cancel, registered: make(chan int, 8), phased: make(chan int, 8), start: make(chan struct{}), pollStart: make(chan struct{}), polls: make(chan hardeningCapacityPoll, 8), entered: make(chan int, 8), terminals: make(chan hardeningCapacityTerminal, 16), heartbeats: make(chan int, 8), renewalReady: make(chan int, 8), retired: make(chan int, 8), done: make(chan error, 8), release: make(chan struct{}), units: make([]hardeningCapacityUnit, 8)}
	t.Cleanup(func() { w.unblock(); w.stop(t) })
	for i := range 8 {
		b := &hardeningCapacityBackend{pluginWorkerBackend: hardeningNativeBackend(t), wave: w, index: i}
		w.backends = append(w.backends, b)
		engines := []string{"engine-a"}
		if i >= 3 && i < 6 {
			engines = []string{"engine-b"}
		}
		if i >= 6 {
			engines = []string{"engine-a", "engine-b"}
		}
		engines = append(engines, fmt.Sprintf("capacity-%d", i))
		workspace := hardeningCapacityWorkspace{root}
		identity := workspace.identity(i, engines)
		loop := worker.NewWorkerLoop(b, b, b, func(name string) (executor.RuntimeEngine, error) {
			if !slices.Contains(engines, name) {
				return nil, errors.New("capacity engine selection mismatch")
			}
			return hardeningCapacityEngine{w, i, probes[i]}, nil
		}, workspace, nil, identity, 1, time.Millisecond, 5*time.Millisecond)
		runcomposition.NewCapabilities(b.router).ConfigurePool(loop)
		w.started++
		t.Cleanup(func() { w.unblock(); w.stop(t) })
		go func() { w.done <- loop.Run(ctx) }()
	}
	registered := map[int]bool{}
	for range 8 {
		registered[hardeningCapacityAwait(t, w.registered)] = true
	}
	if len(registered) != 8 {
		t.Fatal("capacity registration cohort incomplete")
	}
	w.phaseEpoch = time.Now()
	close(w.start)
	for range 8 {
		_ = hardeningCapacityAwait(t, w.phased)
	}
	close(w.pollStart)
	return w
}
func (w *hardeningCapacityWave) unblock() { w.released.Do(func() { close(w.release) }) }
func (w *hardeningCapacityWave) stop(t *testing.T) {
	defer hardeningHostPhase(t, "teardown")()
	t.Helper()
	if w.joined {
		return
	}
	w.cancel()
	for range w.started {
		if err := hardeningCapacityAwait(t, w.done); err != nil && !errors.Is(err, context.Canceled) {
			t.Error("capacity worker did not drain", err)
		}
	}
	w.joined = true
}
func (w *hardeningCapacityWave) seal(t *testing.T, expected int) []hardeningCapacityUnit {
	t.Helper()
	terminals := map[int]bool{}
	for range expected {
		terminal := hardeningCapacityAwait(t, w.terminals)
		if terminal.Err != nil || terminals[terminal.Index] {
			t.Fatal("capacity terminal was refused or duplicated", terminal.Err)
		}
		terminals[terminal.Index] = true
	}
	// This is a real same-loop permit-return witness: a successor poll cannot
	// begin until the production semaphore slot has been returned. No native
	// acquisition is made by this parked second poll.
	returned := map[int]bool{}
	for range 4 {
		index := hardeningCapacityAwait(t, w.retired)
		if index%2 != 0 || returned[index] {
			t.Fatal("local capacity return did not match the released partition")
		}
		returned[index] = true
	}
	w.park.Store(true)
	parked := map[int]bool{}
	for range 8 {
		parked[hardeningCapacityAwait(t, w.heartbeats)] = true
	}
	if len(parked) != 8 {
		t.Fatal("capacity heartbeat cohort incomplete")
	}
	w.stop(t) // Join real workers before counting terminal and capacity units.
	select {
	case <-w.retired:
		t.Fatal("local capacity return overlapped held capacity")
	default:
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var units []hardeningCapacityUnit
	for _, u := range w.units {
		if u.TaskID == "" {
			continue
		}
		if u.Reports != 1 || u.Drain == nil {
			t.Fatal("capacity acquisition did not settle exactly once")
		}
		units = append(units, u)
	}
	return units
}

func hardeningCapacityList(t *testing.T, b *pluginWorkerBackend) host.WorkerListResult {
	t.Helper()
	var raw json.RawMessage
	if err := b.routeDirect(t.Context(), host.MethodWorkerList, host.WorkerListParams{IncludeProcessDrains: true}, &raw); err != nil {
		t.Fatal("capacity public listing failed", err)
	}
	listed, err := host.DecodeWorkerListResult(raw, true)
	if err != nil {
		t.Fatal("capacity public listing decode failed", err)
	}
	return listed
}

// The expected held/released sets come from independently selected probe arms,
// never from presence/absence in the provider projection being checked.
func hardeningCapacityInventory(units []hardeningCapacityUnit, listed host.WorkerListResult) error {
	expected := map[string]hardeningCapacityUnit{}
	for _, u := range units {
		if u.LeaseID == "" || u.TaskID == "" || u.Reports != 1 || u.Drain == nil {
			return errors.New("capacity ledger contains an unsettled acquisition")
		}
		key := u.WorkerID + "/" + u.LeaseID
		if _, ok := expected[key]; ok {
			return errors.New("capacity ledger duplicates an acquisition")
		}
		expected[key] = u
	}
	seen := map[string]bool{}
	for _, w := range listed.Workers {
		for _, h := range w.ProcessDrains {
			key := w.WorkerID + "/" + h.LeaseID
			u, ok := expected[key]
			if !ok || !u.Held || seen[key] {
				return errors.New("capacity inventory duplicates or overlaps released capacity")
			}
			if w.ProcessDrainMode != "hold_v1" || h.Provider == "" || h.State != "held_unknown" || h.HoldID == "" || h.HoldRevision != 1 || h.TaskID != u.TaskID || h.ExecutionID != u.ExecutionID || h.RunID != u.RunID || h.ExecutionCorrelation != "available" || h.HeldAt == nil || h.ObservedAt.IsZero() || listed.ObservedAt == nil || listed.ObservedAt.Before(*h.HeldAt) || !reflect.DeepEqual(h.Drain, u.Drain) {
				return errors.New("capacity inventory lost held acquisition evidence")
			}
			seen[key] = true
		}
	}
	for key, u := range expected {
		if u.Held && !seen[key] {
			return errors.New("capacity inventory omitted a held acquisition")
		}
		if u.Held && u.Drain.State != "unknown" || !u.Held && u.Drain.State != "proven_drained" {
			return errors.New("capacity settlement contradicts selected probe arm")
		}
	}
	return nil
}

func TestWorkerHardeningCaptureCompanion(t *testing.T) {
	if os.Getenv("GO_WORKER_HARDENING_ACTIVE") != "1" {
		t.Skip("private capacity companion")
	}
	if os.Getenv("GO_WORKER_HARDENING_CASE") != "G" {
		t.Fatal("unbound capture companion arm")
	}
	hardeningHostBootstrap(t)
	root := os.Getenv("WEFT_PROJECT_ROOT")
	raw, err := hardeningReadFile(filepath.Join(root, "capacity-oracle.json"))
	if err != nil {
		t.Fatal(err)
	}
	var oracle hardeningCapacityOracle
	if json.Unmarshal(raw, &oracle) != nil || len(oracle.First) != 8 || len(oracle.Next) != 8 {
		t.Fatal("capacity input oracle missing")
	}
	firstProbes, nextProbes := make([]*heldSlotCensusProbe, 8), make([]*heldSlotCensusProbe, 8)
	var releaseProbes []func()
	for i := range 8 {
		firstProbes[i] = &heldSlotCensusProbe{entered: make(chan context.Context, 1), release: make(chan struct{}), returned: make(chan struct{})}
		nextProbes[i] = &heldSlotCensusProbe{}
		nextProbes[i].calls.Store(1) // All successor engines use the native healthy census.
		if i%2 == 0 {
			firstProbes[i].calls.Store(1)
		} else {
			p := firstProbes[i]
			release := sync.OnceFunc(func() { close(p.release) })
			releaseProbes = append(releaseProbes, release)
			t.Cleanup(func() {
				release()
				if p.calls.Load() > 0 {
					hardeningCapacityAwait(t, p.returned)
				}
			})
		}
	}
	var units []hardeningCapacityUnit
	totalRenewals := 0
	var before host.WorkerListResult
	t.Run("initial-workers", func(t *testing.T) {
		w := hardeningCapacityStart(t, root, firstProbes)
		for range 8 {
			p := hardeningCapacityAwait(t, w.polls)
			if p.Err != nil || p.Lease == nil || p.Lease.TaskID != oracle.First[p.Index] || p.Lease.RequiredEngine != fmt.Sprintf("capacity-%d", p.Index) {
				t.Fatal("initial capacity acquisition mismatch", p.Err)
			}
		}
		for i := range 8 {
			if i%2 == 1 {
				sample := hardeningCapacityAwait(t, firstProbes[i].entered)
				select {
				case <-sample.Done():
					if !errors.Is(sample.Err(), context.DeadlineExceeded) {
						t.Fatal("census probe did not exhaust its passed deadline")
					}
				case <-w.ctx.Done():
					t.Fatal(w.ctx.Err())
				}
			}
		}
		entered := map[int]bool{}
		for range 8 {
			entered[hardeningCapacityAwait(t, w.entered)] = true
		}
		if len(entered) != 8 {
			t.Fatal("eight capacity engines did not start")
		}
		renewed := map[int]bool{}
		for range 8 {
			renewed[hardeningCapacityAwait(t, w.renewalReady)] = true
		}
		if len(renewed) != 8 {
			t.Fatal("capacity peers did not renew while censuses remained gated")
		}
		w.unblock()
		units = w.seal(t, 8)
		totalRenewals += int(w.renewals.Load())
		for i := range units {
			u := &units[i]
			index, err := strconv.Atoi(strings.TrimPrefix(u.WorkerID, "capacity-worker-"))
			if err != nil {
				t.Fatal(err)
			}
			u.Held = index%2 == 1
			if u.Held && (u.Drain.State != "unknown" || len(u.Drain.Evidence) != 1 || !u.Drain.Evidence[0].Joined || u.Drain.Evidence[0].DrainKnown || u.Drain.Evidence[0].InitialSample == nil || !strings.Contains(u.Drain.Evidence[0].Reason, "initial_sample_error=1")) {
				t.Fatal("capacity census stall lost frozen unknown evidence")
			}
		}
		before = hardeningCapacityList(t, w.backends[0].pluginWorkerBackend)
	})
	if t.Failed() {
		return
	}
	t.Run("restarted-workers", func(t *testing.T) {
		w := hardeningCapacityStart(t, root, nextProbes)
		for range 8 {
			p := hardeningCapacityAwait(t, w.polls)
			if p.Index%2 == 1 {
				if p.Lease != nil || !errors.Is(p.Err, executor.ErrNoTasks) {
					t.Fatal("held capacity admitted compatible successor")
				}
			} else if p.Err != nil || p.Lease == nil || p.Lease.TaskID != oracle.Next[p.Index] {
				t.Fatal("released capacity did not admit compatible successor", p.Err)
			}
		}
		for range 4 {
			_ = hardeningCapacityAwait(t, w.entered)
		}
		w.unblock()
		units = append(units, w.seal(t, 4)...)
		totalRenewals += int(w.renewals.Load())
		if len(units) != 12 {
			t.Fatal("capacity acquisition census incomplete")
		}
		if err := hardeningCapacityInventory(units, before); err != nil {
			t.Fatal(err)
		}
		current := hardeningCapacityList(t, w.backends[0].pluginWorkerBackend)
		if err := hardeningCapacityInventory(units, current); err != nil {
			t.Fatal(err)
		}
		for _, release := range releaseProbes {
			release()
		}
		for i := range 8 {
			if i%2 == 1 {
				hardeningCapacityAwait(t, firstProbes[i].returned)
			}
		}
		// Accessible probe-return stability only. The separate core test owns its
		// later private exit-mark join and frozen-snapshot assertion.
		after := hardeningCapacityList(t, w.backends[0].pluginWorkerBackend)
		if err := hardeningCapacityInventory(units, after); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(current.Workers, after.Workers) {
			t.Fatal("probe return changed persisted capacity evidence")
		}
		receipt := hardeningCapacityReceipt{Arm: "G", Evidence: "Composed", Store: filepath.Join(root, ".weft", "sdlc.db"), Workers: 8, Instances: 16, Completed: 8, Renewals: totalRenewals, Units: units}
		for _, worker := range after.Workers {
			receipt.Holds = append(receipt.Holds, worker.ProcessDrains...)
		}
		data, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{filepath.Join(root, "capacity-ledger.json"), os.Getenv("GO_WORKER_HARDENING_RECEIPT")} {
			if err := hardeningWriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		t.Log("arm=G evidence=Composed/cli-capacity workers=8 instances=16 acquired=12 released=8 held=4 probe-return-joined=4")
	})
}

func TestWorkerHardeningCapacityDeclaresTmpdir(t *testing.T) {
	workspace := hardeningCapacityWorkspace{t.TempDir()}
	identity := workspace.identity(0, []string{"fixture"})
	if got := identity.Labels[public.ExternalEffectWorkspaceKindLabel]; got != public.ExternalEffectWorkspaceTmpdir {
		t.Errorf("temporary-directory worker kind = %q, want %q", got, public.ExternalEffectWorkspaceTmpdir)
	}
	if got := identity.Labels[public.ProcessDrainWorkspaceLabel]; got != public.ProcessDrainWorkspaceLeaseIsolated {
		t.Errorf("process-drain profile = %q, want %q", got, public.ProcessDrainWorkspaceLeaseIsolated)
	}
}

// Pure instrument checks, with synthetic values only; these do not supply
// worker-capacity or private core-freeze evidence.
func TestWorkerHardeningCapacityInventory(t *testing.T) {
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	held := hardeningCapacityUnit{WorkerID: "held-worker", TaskID: "held-task", ExecutionID: "held-execution", RunID: "held-run", LeaseID: "held-fingerprint", Generation: "1", Held: true, Reports: 1, Drain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{{Nonce: "held-launch", Joined: true}}}}
	released := hardeningCapacityUnit{WorkerID: "released-worker", TaskID: "released-task", ExecutionID: "released-execution", RunID: "released-run", LeaseID: "released-fingerprint", Generation: "1", Reports: 1, Drain: &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "released-launch", NotStarted: true, DrainKnown: true}}}}
	status := public.WorkerProcessDrainStatus{Provider: "provider", HoldID: "held-slot", HoldRevision: 1, TaskID: held.TaskID, ExecutionID: held.ExecutionID, RunID: held.RunID, LeaseID: held.LeaseID, State: "held_unknown", ExecutionCorrelation: "available", HeldAt: &at, ObservedAt: at, Drain: held.Drain}
	listing := func(statuses ...public.WorkerProcessDrainStatus) host.WorkerListResult {
		return host.WorkerListResult{ObservedAt: &at, Workers: []host.WorkerListItem{{WorkerID: held.WorkerID, ProcessDrainMode: "hold_v1", ProcessDrains: statuses}}}
	}
	units := []hardeningCapacityUnit{released, held}
	if err := hardeningCapacityInventory(units, listing(status)); err != nil {
		t.Fatal("valid capacity partition rejected", err)
	}
	tests := []struct {
		name  string
		units []hardeningCapacityUnit
		list  host.WorkerListResult
		want  string
	}{
		{"omitted", units, listing(), "capacity inventory omitted a held acquisition"},
		{"duplicate", units, listing(status, status), "capacity inventory duplicates or overlaps released capacity"},
		{"missing-terminal", []hardeningCapacityUnit{released}, listing(status), "capacity inventory duplicates or overlaps released capacity"},
		{"duplicate-ledger", []hardeningCapacityUnit{held, held}, listing(status), "capacity ledger duplicates an acquisition"},
	}
	changed := status
	changed.Drain = released.Drain
	tests = append(tests, struct {
		name  string
		units []hardeningCapacityUnit
		list  host.WorkerListResult
		want  string
	}{"changed-evidence", units, listing(changed), "capacity inventory lost held acquisition evidence"})
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := hardeningCapacityInventory(test.units, test.list)
			if err == nil || err.Error() != test.want {
				t.Fatalf("capacity oracle did not reject %s: %v", test.name, err)
			}
		})
	}
}
