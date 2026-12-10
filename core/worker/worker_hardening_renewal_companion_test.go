package worker

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/testutil/fixturephase"
)

type hardeningCoreWorkspace struct{ root string }

func (p hardeningCoreWorkspace) Provision(_ context.Context, o executor.ProvisionOpts) (*executor.Workspace, error) {
	root, err := os.MkdirTemp(p.root, "workspace-")
	if err != nil {
		return nil, err
	}
	return &executor.Workspace{RootDir: root, TaskID: o.TaskID}, nil
}
func (hardeningCoreWorkspace) Cleanup(_ context.Context, ws *executor.Workspace) error {
	return os.RemoveAll(ws.RootDir)
}

type hardeningCoreEngine struct {
	entered chan<- string
	release <-chan struct{}
	probe   execproc.ProcessIdentityProbe
	started func()
}

func (e hardeningCoreEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	ctx = execproc.WithProcessIdentityProbe(ctx, e.probe)
	//nolint:gosec // G702: parent writes and warms this private fake engine with WriteFakeEngine; no caller-selected program.
	cmd := exec.CommandContext(ctx, os.Getenv("GO_WORKER_HARDENING_ENGINE"))
	cmd.Dir = ws.RootDir
	ready, writer, err := os.Pipe()
	if err != nil {
		return gate.StageOutput{}, err
	}
	defer func() { _ = ready.Close() }()  // Best-effort cleanup; operation results are checked separately.
	defer func() { _ = writer.Close() }() // Best-effort cleanup; operation results are checked separately.
	input, err := cmd.StdinPipe()
	if err != nil {
		return gate.StageOutput{}, err
	}
	cmd.ExtraFiles = []*os.File{writer}
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = os.Stderr
	execproc.ConfigureCommand(cmd)
	if err := execproc.StartObserved(ctx, cmd); err != nil {
		return gate.StageOutput{}, err
	}
	_ = writer.Close()
	defer func() {
		_ = input.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = execproc.WaitObserved(ctx, cmd)
		}
	}()
	line, err := bufio.NewReader(ready).ReadString('\n')
	if err != nil || line != "ready\n" {
		return gate.StageOutput{}, errors.New("fake engine barrier missing")
	}
	if e.started != nil {
		e.started()
	}
	e.entered <- lease.TaskID
	select {
	case <-e.release:
	case <-ctx.Done():
		return gate.StageOutput{}, ctx.Err()
	}
	if _, err := fmt.Fprintln(input, "complete"); err != nil {
		return gate.StageOutput{}, err
	}
	_ = input.Close()
	if err := execproc.WaitObserved(ctx, cmd); err != nil {
		return gate.StageOutput{}, err
	}
	return gate.StageOutput{Data: output.String()}, nil
}
func hardeningCoreAwait[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(30 * time.Second):
		t.Fatal("core companion phase missing")
		var zero T
		return zero
	}
}
func hardeningCoreIdentity(i int, root string) WorkerIdentity {
	engines := []string{"engine-a"}
	if i >= 3 && i < 6 {
		engines = []string{"engine-b"}
	}
	if i >= 6 {
		engines = []string{"engine-a", "engine-b"}
	}
	return WorkerIdentity{WorkerID: fmt.Sprintf("renewing-%d", i), Engines: engines, MaxParallel: 1, Labels: map[string]string{ProjectRootLabel: root, daemonproto.ProcessDrainWorkspaceLabel: daemonproto.ProcessDrainWorkspaceLeaseIsolated}}
}
func hardeningCoreOracle(t *testing.T, root string) map[string]string {
	t.Helper()
	data, err := hardeningReadFile(filepath.Clean(filepath.Join(root, "engine-oracle.json")))
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string)
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func hardeningCoreClock(t *testing.T, path string, at time.Time) {
	t.Helper()
	data, err := json.Marshal(at)
	if err != nil {
		t.Fatal(err)
	}
	temp := path + ".new"
	if err := hardeningWriteFile(filepath.Clean(temp), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := hardeningRename(filepath.Clean(temp), filepath.Clean(path)); err != nil {
		t.Fatal(err)
	}
}
func hardeningWriterCall(t *testing.T, c *hardeningClient, method string) {
	t.Helper()
	var ok bool
	if err := c.call(t.Context(), method, nil, &ok); err != nil || !ok {
		t.Fatalf("real writer %s: %v", method, err)
	}
}
func hardeningControllerIdle(t *testing.T, c *renewalController) {
	t.Helper()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for c.queued.Load() {
		select {
		case <-timer.C:
			t.Fatal("actual controller did not finish campaign")
		default:
			runtime.Gosched()
		}
	}
}
func hardeningController(t *testing.T, w *WorkerLoop) *renewalController {
	t.Helper()
	handles := w.snapshotHandles()
	if len(handles) != 1 {
		t.Fatalf("worker has %d handles", len(handles))
	}
	handles[0].mu.Lock()
	c := handles[0].renewal
	handles[0].mu.Unlock()
	if c == nil {
		t.Fatal("actual controller not attached")
	}
	return c
}
func hardeningCoreReceipt(t *testing.T, arm, root string, completed, renewals int) {
	t.Helper()
	data, err := json.Marshal(struct {
		Arm, Evidence                string
		Workers, Completed, Renewals int
		Store                        string
	}{arm, "Composed", 8, completed, renewals, filepath.Join(root, ".weft", "sdlc.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := hardeningWriteFile(filepath.Clean(os.Getenv("GO_WORKER_HARDENING_RECEIPT")), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerHardeningRenewalCompanion(t *testing.T) {
	if os.Getenv("GO_WORKER_HARDENING_ACTIVE") != "1" {
		t.Skip("private capstone companion")
	}
	if os.Getenv("GO_WEFT_TEST_ISOLATED") != "1" {
		t.Fatal("core helper requires isolated parent")
	}
	hardeningCoreBootstrap(t)
	root := os.Getenv("WEFT_PROJECT_ROOT")
	arm := os.Getenv("GO_WORKER_HARDENING_CASE")
	if root == "" {
		t.Fatal("missing native project")
	}
	switch arm {
	case "Base/RenewalClock":
		hardeningInjectedClock(t, root, arm)
	case "B/RecoveryLoad", "B/RecoveryLoad/ForcedStall":
		hardeningRealClock(t, root, arm)
	default:
		t.Fatal("unbound core companion arm")
	}
}

func hardeningInjectedClock(t *testing.T, root, arm string) {
	joins := newHardeningClientJoins(t)
	defer hardeningCorePhase(t, "scenario")()
	oracle := hardeningCoreOracle(t, root)
	var observations sync.Mutex
	calls, accepted, inflight, renewals := make([]int, 8), make([]int, 8), make([]int, 8), make([]int, 8)
	ackAt := make([]time.Time, 8)
	busyCalls := make([]int, 8)
	nativeClock := filepath.Join(root, "native-clock.json")
	t.Setenv("GO_WORKER_HARDENING_CLOCK", nativeClock)
	var at time.Time
	clocks := make([]*initialRenewalClock, 8)
	controlled := make([]*renewalDeadlineClock, 8)
	loops := make([]*WorkerLoop, 8)
	clients := make([]*hardeningClient, 8)
	handles := make([]*LeaseHandle, 8)
	leases := make([]*executor.TaskLease, 8)
	entered := make(chan string, 8)
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	outcomes := make(chan error, 8)
	for i := range 8 {
		client := newHardeningClient(t, joins)
		client.controlled = true
		client.completeBefore = func() { observations.Lock(); calls[i]++; observations.Unlock() }
		client.completeHook = func(err error) {
			if err == nil {
				observations.Lock()
				accepted[i]++
				observations.Unlock()
			}
		}
		client.renewalBefore = func() {
			observations.Lock()
			inflight[i]++
			if inflight[i] != 1 {
				t.Error("native renewal attempts overlapped")
			}
			observations.Unlock()
		}

		clients[i] = client
		identity := hardeningCoreIdentity(i, root)
		registered, err := client.Register(t.Context(), identity)
		if err != nil || !registered.Accepted {
			t.Fatal("native registration refused", err)
		}
		engine := hardeningCoreEngine{entered: entered, release: release, probe: hardeningProcessProbe{client}}
		loops[i] = NewWorkerLoop(client, client, client, func(name string) (executor.RuntimeEngine, error) {
			if !slices.Contains(identity.Engines, name) {
				return nil, errors.New("engine mismatch")
			}
			return engine, nil
		}, hardeningCoreWorkspace{root}, nil, identity, 1, time.Millisecond, time.Millisecond)
		loops[i].runs.cadence = 100 * time.Millisecond
	}
	at = time.Now().UTC()
	hardeningCoreClock(t, nativeClock, at)
	// Single-role workers acquire before dual-role workers; each holds its own
	// real row before any engine starts, so the cohort cannot starve a role.
	for _, i := range []int{0, 3, 1, 4, 2, 5, 6, 7} {
		lease, err := clients[i].LeaseTask(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if oracle[lease.TaskID] != lease.RequiredEngine || !slices.Contains(loops[i].identity.Engines, oracle[lease.TaskID]) {
			t.Fatal("native grant violates independent engine inventory")
		}
		captured, h, err := loops[i].captureExecution(t.Context(), lease, nil)
		if err != nil {
			t.Fatal(err)
		}
		handles[i], leases[i] = h, captured
		t.Cleanup(func() { loops[i].retireExecution(h) })
		c := newRenewalController(h, clients[i], 100*time.Millisecond)
		clock := &initialRenewalClock{}
		control := installRenewalDeadlineClock(c, clock)
		clock.nanos.Store(at.UnixNano())
		clocks[i], controlled[i] = clock, control

		clients[i].renewalHook = func(ack LeaseRenewal, err error) {
			observations.Lock()
			inflight[i]--
			expected := ackAt[i]
			if err == nil {
				renewals[i]++
			} else if executor.IsRenewalTransient(err, handles[i].Binding()) {
				busyCalls[i]++
			} else {
				t.Error("native injected-clock renewal lost transient classification")
			}
			observations.Unlock()
			if err == nil && !ack.ServerTime.Equal(expected) {
				t.Error("native provider did not acknowledge the coordinated clock")
			}
		}
		observations.Lock()
		ackAt[i] = clock.now()
		observations.Unlock()
		c.now = clock.now
		c.schedule = func(time.Duration, func()) renewalTimer { return renewalManualTimer{} }
		c.observer = newLeaseRenewalObserver()
		if err := c.admit(lease.LeaseTimeout, false); err != nil {
			t.Fatal(err)
		}
		_ = hardeningCoreAwait(t, control.contexts)
		h.mu.Lock()
		h.renewal = c
		h.mu.Unlock()
		t.Cleanup(c.stop)
	}
	for i := range 8 {
		go func() { outcomes <- loops[i].executionLoop(handles[i]).runTaskBody(handles[i].Context(), leases[i]) }()
	}
	seen := map[string]bool{}
	for range 8 {
		seen[hardeningCoreAwait(t, entered)] = true
	}
	if len(seen) != 8 {
		t.Fatal("engine cohort incomplete")
	}
	// Commit real acknowledgments at a coordinated later instant. Park their
	// publication, then cross cadence while both confirmed windows remain live.
	for i := range 8 {
		controlled[i].advance(100 * time.Millisecond)
		observations.Lock()
		ackAt[i] = clocks[i].now()
		observations.Unlock()
	}
	hardeningCoreClock(t, nativeClock, clocks[0].now())
	writerHeld := false
	defer func() {
		if writerHeld {
			hardeningWriterCall(t, clients[0], "WriterEnd")
		}
	}()
	epochs := make([]uint64, 8)
	deadlines := make([]time.Time, 8)
	for i := range 8 {
		c := handles[i].renewal
		c.mu.Lock()
		epochs[i], deadlines[i] = c.epoch, c.deadline
		c.mu.Unlock()
		clients[i].holdNext.Store(true)
		loops[i].renewLiveLeases()
	}
	publications := make([]hardeningReply, 8)
	for i := range 8 {
		publications[i] = hardeningCoreAwait(t, clients[i].prepared)
		if publications[i].Error != nil || len(publications[i].Values) != 1 {
			t.Fatal("committed native renewal publication missing")
		}
		var ack LeaseRenewal
		if json.Unmarshal(publications[i].Values[0], &ack) != nil || ack.Lease != handles[i].Binding().Lease || !ack.ServerTime.Equal(clocks[i].now()) || ack.ExpiresAt.Sub(ack.ServerTime) != fixturephase.LeaseTTL {
			t.Fatal("committed native acknowledgment did not match coordinated clock")
		}
	}
	for i := range 8 {
		rpc := hardeningCoreAwait(t, controlled[i].contexts)
		controlled[i].advance(300 * time.Millisecond)
		if rpc.Err() != nil || !clocks[i].now().Before(deadlines[i]) || handles[i].LossError() != nil {
			t.Fatal("past-cadence publication revoked confirmed native authority")
		}
	}
	hardeningCoreClock(t, nativeClock, clocks[0].now())
	for i := range 8 {
		if err := clients[i].releasePublication(publications[i].ID); err != nil {
			t.Fatal(err)
		}
		c := handles[i].renewal
		hardeningControllerIdle(t, c)
		c.mu.Lock()
		epoch, deadline := c.epoch, c.deadline
		c.mu.Unlock()
		if epoch != epochs[i]+1 || !deadline.After(deadlines[i]) || handles[i].LossError() != nil {
			t.Fatal("native reply after cadence was not accepted without loss")
		}
	}
	observations.Lock()
	for i := range 8 {
		ackAt[i] = clocks[i].now()
	}
	observations.Unlock()
	// Independently exhaust a native transient campaign under the still-live
	// confirmed deadline. Keeping the writer held makes all four attempts real.
	hardeningBusyMode(t, root, true)
	hardeningWriterCall(t, clients[0], "WriterBegin")
	writerHeld = true
	hardeningWriterCall(t, clients[0], "WriterProbe")
	for i := range 8 {
		loops[i].renewLiveLeases()
	}
	for i := range 8 {
		c := handles[i].renewal
		hardeningControllerIdle(t, c)
		observations.Lock()
		busy := busyCalls[i]
		observations.Unlock()
		if busy != 4 {
			t.Fatal("native transient campaign did not make four real attempts")
		}
		if handles[i].LossError() != nil || !clocks[i].now().Before(c.deadline) {
			t.Fatal("transient campaign exhaustion revoked unexpired authority")
		}
	}
	hardeningBusyMode(t, root, false)
	hardeningWriterCall(t, clients[0], "WriterEnd")
	writerHeld = false
	for i := range 8 {
		loops[i].renewLiveLeases()
	}
	for i := range 8 {
		hardeningControllerIdle(t, handles[i].renewal)
		if handles[i].LossError() != nil {
			t.Fatal("native authority did not recover")
		}
	}
	close(release)
	for range 8 {
		if err := hardeningCoreAwait(t, outcomes); err != nil {
			t.Fatal(err)
		}
	}
	observations.Lock()
	total := 0
	for i := range 8 {
		if calls[i] != 1 || accepted[i] != 1 || inflight[i] != 0 || renewals[i] < 3 {
			t.Errorf("injected-clock completion/renewal ledger worker=%d calls=%d accepted=%d inflight=%d renewals=%d", i, calls[i], accepted[i], inflight[i], renewals[i])
		}
		total += renewals[i]
	}
	observations.Unlock()
	hardeningCoreReceipt(t, arm, root, 8, total)
}

type hardeningAckRecord struct {
	Start, Receipt time.Time
	Ack            LeaseRenewal
	Err            error
}

// This observation projection omits lease tokens and all task/session content.
type hardeningDeadlineRecord struct {
	Worker, Round                                                    int
	Start, Receipt, ServerTime, ExpiresAt, Prior, Accepted, Observed time.Time
	Epoch                                                            uint64
	Transient                                                        bool
}
type hardeningHeartbeat struct {
	Index         int
	Release, Next chan struct{}
}

const (
	hardeningHeartbeatWaiting  = "waiting_next_tick"
	hardeningHeartbeatCalling  = "rpc_in_flight"
	hardeningHeartbeatParked   = "parked_for_release"
	hardeningHeartbeatReleased = "released"
)

type hardeningRenewalObservation struct {
	lastRequest time.Time
	rpcInFlight bool
	heartbeat   string
}

func hardeningRealClock(t *testing.T, root, arm string) {
	joins := newHardeningClientJoins(t)
	defer hardeningCorePhase(t, "scenario")()
	requests, publish := hardeningRecoveryControl(t)
	oracle := hardeningCoreOracle(t, root)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clients := make([]*hardeningClient, 8)
	loops := make([]*WorkerLoop, 8)
	var cohortArmed atomic.Bool
	register := make(chan int, 8)
	start := make(chan struct{})
	var phaseEpoch time.Time
	heartbeats := make(chan hardeningHeartbeat, 8)
	entered := make(chan string, 8)
	release := make(chan struct{})
	outcomes := make(chan error, 8)
	leaseGates := make([]chan struct{}, 8)
	for i := range 8 {
		leaseGates[i] = make(chan struct{})
	}
	order := []int{0, 3, 1, 4, 2, 5, 6, 7}
	next := map[int]int{}
	for n := 0; n < 7; n++ {
		next[order[n]] = order[n+1]
	}
	terminals := make(chan error, 8)
	var mu sync.Mutex
	raw := make([][]hardeningAckRecord, 8)
	var observed [8]hardeningRenewalObservation
	setHeartbeat := func(i int, state string) {
		mu.Lock()
		observed[i].heartbeat = state
		mu.Unlock()
	}
	logStall := func() {
		t.Helper()
		mu.Lock()
		snapshot := observed
		mu.Unlock()
		for i, worker := range snapshot {
			start := "none"
			if !worker.lastRequest.IsZero() {
				start = worker.lastRequest.UTC().Format(time.RFC3339Nano)
			}
			t.Logf("renewal stall worker=%d last_renewal_start=%s rpc_in_flight=%t heartbeat=%s", i, start, worker.rpcInFlight, worker.heartbeat)
		}
	}
	calls, accepted := make([]int, 8), make([]int, 8)
	grantCounts := make(map[string]int)
	for i := range 8 {
		setHeartbeat(i, hardeningHeartbeatWaiting)
		c := newHardeningClient(t, joins)
		clients[i] = c
		identity := hardeningCoreIdentity(i, root)
		var registered bool
		var firstBeat fixturephase.First
		c.registerHook = func(ctx context.Context) error {
			if registered {
				return nil
			}
			register <- i
			select {
			case <-start:
			case <-ctx.Done():
				return ctx.Err()
			}
			target := phaseEpoch.Add(fixturephase.Offset(fixturephase.Cadence, i, len(clients)))
			if err := fixturephase.Wait(ctx, target); err != nil {
				return err
			}
			registered = true
			firstBeat.Schedule(target.Add(fixturephase.Cadence))
			return nil
		}
		// The heartbeat loop owns this pointer. The coordinator only closes
		// channels: it cannot let a queued next tick steal the DB connection
		// from the current renewal while the test owns the SQLite writer.
		var nextHeartbeat <-chan struct{}
		c.heartbeatBefore = func() {
			setHeartbeat(i, hardeningHeartbeatWaiting)
			if nextHeartbeat != nil {
				select {
				case <-nextHeartbeat:
				case <-ctx.Done():
				}
			}
			firstBeat.Observe(t.Log, arm, "heartbeat", i)
			setHeartbeat(i, hardeningHeartbeatCalling)
		}
		c.heartbeatHook = func(err error) {
			if err != nil || !cohortArmed.Load() {
				setHeartbeat(i, hardeningHeartbeatWaiting)
				return
			}
			gate := make(chan struct{})
			next := make(chan struct{})
			nextHeartbeat = next
			setHeartbeat(i, hardeningHeartbeatParked)
			select {
			case heartbeats <- hardeningHeartbeat{i, gate, next}:
			case <-ctx.Done():
				return
			}
			select {
			case <-gate:
			case <-ctx.Done():
			}
		}
		c.leaseGate = leaseGates[i]
		var once sync.Once
		c.leaseHook = func(lease *executor.TaskLease, err error) {
			if err != nil {
				return
			}
			if oracle[lease.TaskID] != lease.RequiredEngine || !slices.Contains(identity.Engines, oracle[lease.TaskID]) {
				t.Error("engine membership violated by native grant")
			}
			mu.Lock()
			grantCounts[lease.TaskID]++
			mu.Unlock()

		}
		c.renewalBefore = func() {
			mu.Lock()
			observed[i].lastRequest = time.Now()
			observed[i].rpcInFlight = true
			mu.Unlock()
		}
		c.renewalHook = func(ack LeaseRenewal, err error) {
			mu.Lock()
			observed[i].rpcInFlight = false
			raw[i] = append(raw[i], hardeningAckRecord{observed[i].lastRequest, time.Now(), ack, err})
			mu.Unlock()
		}
		c.completeBefore = func() { mu.Lock(); calls[i]++; mu.Unlock() }
		c.completeHook = func(err error) {
			if err == nil {
				mu.Lock()
				accepted[i]++
				mu.Unlock()
			}

			terminals <- err
		}
		engine := hardeningCoreEngine{entered: entered, release: release, probe: hardeningProcessProbe{c}, started: func() {
			once.Do(func() {
				if after, ok := next[i]; ok {
					close(leaseGates[after])
				}
			})
		}}
		loops[i] = NewWorkerLoop(c, c, c, func(name string) (executor.RuntimeEngine, error) {
			if !slices.Contains(identity.Engines, name) {
				return nil, errors.New("engine mismatch")
			}
			return engine, nil
		}, hardeningCoreWorkspace{root}, nil, identity, 1, time.Millisecond, 5*time.Millisecond)
		go func() { outcomes <- loops[i].Run(ctx) }()
	}
	joined := false
	defer func() {
		cancel()
		if !joined {
			for range 8 {
				_ = hardeningCoreAwait(t, outcomes)
			}
		}
	}()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	for range 8 {
		_ = hardeningCoreAwait(t, register)
	}
	phaseEpoch = time.Now()
	close(start)
	close(leaseGates[0])
	seen := map[string]bool{}
	for range 8 {
		seen[hardeningCoreAwait(t, entered)] = true
	}
	if len(seen) != 8 {
		t.Fatal("eight real engines did not start")
	}
	cohortArmed.Store(true)
	firstCohort := make([]hardeningHeartbeat, 8)
	for i := range 8 {
		firstCohort[i] = hardeningCoreAwait(t, heartbeats)
	}
	controllers := make([]*renewalController, 8)
	initial := make([]time.Time, 8)
	extensions := make([]int, 8)
	offsets := make([]int, 8)
	begun := time.Now()
	for i := range 8 {
		controllers[i] = hardeningController(t, loops[i])
		hardeningControllerIdle(t, controllers[i])
		controllers[i].mu.Lock()
		initial[i] = controllers[i].deadline
		controllers[i].mu.Unlock()
		mu.Lock()
		offsets[i] = len(raw[i])
		mu.Unlock()
	}
	ledger := []hardeningDeadlineRecord{}
	totalRenewals := 0
	round := 0
	finished := false
	// Renew for longer than the renewal window, so the initial deadline is
	// outlived by more than two lease lifetimes before the evidence check.
	for !finished || time.Since(begun) <= fixturephase.RenewalWindow || round <= 40 || slices.Contains(extensions, 0) {
		cohort := make([]hardeningHeartbeat, 8)
		if round == 0 {
			copy(cohort, firstCohort)
		} else {
			for j := range 8 {
				cohort[j] = hardeningCoreAwait(t, heartbeats)
			}
		}
		if round == 1 && arm == "B/RecoveryLoad/ForcedStall" {
			finishWriterHold := hardeningForceWriterHold(t, clients[0])
			defer finishWriterHold()
			hardeningWriterCall(t, clients[0], "WriterProbe")
		}
		prior := make([]time.Time, 8)
		epochs := make([]uint64, 8)
		for i := range 8 {
			controllers[i].mu.Lock()
			prior[i], epochs[i] = controllers[i].deadline, controllers[i].epoch
			controllers[i].mu.Unlock()
		}
		now := time.Now()
		for i, deadline := range prior {
			if !now.Before(deadline) {
				logStall()
				t.Fatalf("confirmed deadline elapsed before test writer admission: worker=%d deadline=%s now=%s parent=%v loss=%v", i, deadline, now, ctx.Err(), controllers[i].handle.LossError())
			}
		}
		trigger := time.Now()
		slices.SortFunc(cohort, func(a, b hardeningHeartbeat) int { return cmp.Compare(a.Index, b.Index) })
		for _, beat := range cohort {
			target := trigger.Add(fixturephase.Offset(fixturephase.Cadence, beat.Index, len(cohort)))
			if err := fixturephase.Wait(ctx, target); err != nil {
				t.Fatal(err)
			}
			setHeartbeat(beat.Index, hardeningHeartbeatReleased)
			close(beat.Release)
		}
		// Wait for each actual heartbeat-triggered campaign to enter the leaser,
		// then join its existing queued flag before reading accepted authority.
		for i := range 8 {
			// Hang backstop only: receipts/queued flags advance the round.
			timer := time.NewTimer(30 * time.Second)
			for {
				mu.Lock()
				count := len(raw[i])
				mu.Unlock()
				if count > offsets[i] {
					break
				}
				if controllers[i].handle.LossError() != nil {
					logStall()
					t.Fatalf("rolling renewal missing at the confirmed deadline: worker=%d now=%s parent=%v loss=%v", i, time.Now(), ctx.Err(), controllers[i].handle.LossError())
				}
				select {
				case <-timer.C:
					logStall()
					t.Fatal("hang watchdog: heartbeat omitted rolling renewal")
				default:
					runtime.Gosched()
				}
			}
			timer.Stop()
			hardeningControllerIdle(t, controllers[i])
			c := controllers[i]
			c.mu.Lock()
			deadline, epoch := c.deadline, c.epoch
			c.mu.Unlock()
			if c.handle.LossError() != nil {
				logStall()
				t.Fatal("long-running native lease lost under contention")
			}
			mu.Lock()
			records := append([]hardeningAckRecord(nil), raw[i][offsets[i]:]...)
			offsets[i] = len(raw[i])
			mu.Unlock()
			success := 0
			for _, record := range records {
				ledger = append(ledger, hardeningDeadlineRecord{i, round, record.Start, record.Receipt, record.Ack.ServerTime, record.Ack.ExpiresAt, prior[i], deadline, time.Now(), epoch, record.Err != nil})
				if record.Err != nil {
					if !executor.IsRenewalTransient(record.Err, c.handle.Binding()) {
						t.Fatal("renewal failed without matching transient")
					}
					continue
				}
				success++
				totalRenewals++
				validity := record.Ack.ExpiresAt.Sub(record.Ack.ServerTime)
				margin := min(validity/100, 100*time.Millisecond)
				if validity != fixturephase.LeaseTTL || deadline.Before(trigger.Add(validity-margin)) || deadline.After(record.Start.Add(validity-margin)) {
					t.Fatal("accepted deadline did not retain the conservative request-start window")
				}

				if record.Ack.Lease != c.handle.Binding().Lease || !record.Receipt.Before(prior[i]) || !record.Start.Before(prior[i]) || !record.Receipt.Before(deadline) {
					logStall()
					t.Fatal("renewal receipt missed the confirmed deadline")
				}
			}
			if epoch != epochs[i]+uint64(success) || !time.Now().Before(prior[i]) || !time.Now().Before(deadline) {
				logStall()
				t.Fatal("accepted renewal crossed confirmed authority")
			}
			if success > 0 {
				extensions[i]++
				if !deadline.After(prior[i]) {
					t.Fatal("accepted renewal did not extend authority")
				}
			}
			t.Logf("deadline ledger worker=%d round=%d prior=%s accepted=%s epoch=%d receipts=%d", i, round, prior[i].UTC().Format(time.RFC3339Nano), deadline.UTC().Format(time.RFC3339Nano), epoch, len(records))
		}
		// Opening the next native heartbeat is ordered after this campaign's
		// accepted deadline/epoch ledger; no timer or sleep advances a round.
		for _, beat := range cohort {
			setHeartbeat(beat.Index, hardeningHeartbeatWaiting)
			close(beat.Next)
		}
		round++
		if round == 1 {
			publish("ready", hardeningRecoveryDeadlines(controllers))
		}
		// Only a sealed round of eight accepted deadline/epoch observations
		// acknowledges the owner's checkpoint. No timer advances this barrier.
		select {
		case command := <-requests:
			switch command {
			case "checkpoint":
				publish("checkpoint", hardeningRecoveryDeadlines(controllers))
			case "finish":
				finished = true
			default:
				t.Fatal("unknown recovery load command")
			}
		default:
		}
	}
	for i := range 8 {
		if extensions[i] < 3 || !time.Now().After(initial[i].Add(2*fixturephase.LeaseTTL)) {
			t.Fatal("multi-TTL renewal evidence incomplete")
		}
	}
	close(release)

	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	complete := 0
	for complete < 8 {
		select {
		case err := <-terminals:
			if err != nil {
				t.Fatal(err)
			}
			complete++
		case beat := <-heartbeats:
			close(beat.Release)
			close(beat.Next)
		case <-timer.C:
			t.Fatal("long-running terminal receipts missing")
		}
	}
	// Park the next completed heartbeat from every worker before cancellation.
	// Native store calls have returned; shutdown cannot create a store refusal
	// by canceling a heartbeat underneath its SQL evaluation.
	final := map[int]bool{}
	for len(final) < 8 {
		beat := hardeningCoreAwait(t, heartbeats)
		if final[beat.Index] {
			t.Fatal("duplicate final heartbeat")
		}
		final[beat.Index] = true
	}
	cancel()
	for range 8 {
		if err := hardeningCoreAwait(t, outcomes); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	joined = true
	mu.Lock()
	defer mu.Unlock()
	for i := range 8 {
		if calls[i] != 1 || accepted[i] != 1 {
			t.Fatal("long lease did not complete exactly once")
		}
	}
	for task := range oracle {
		if grantCounts[task] != 1 {
			t.Fatal("long lease row was re-leased")
		}
	}
	data, err := json.Marshal(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if err := hardeningWriteFile(filepath.Clean(filepath.Join(root, "deadline-ledger.json")), data, 0600); err != nil {
		t.Fatal(err)
	}
	hardeningCoreReceipt(t, arm, root, 8, totalRenewals)
}

func hardeningForceWriterHold(t *testing.T, client *hardeningClient) func() {
	t.Helper()
	hardeningWriterCall(t, client, "WriterBegin")
	heldAt := time.Now()
	return func() {
		defer hardeningWriterCall(t, client, "WriterEnd")
		// Keep the independently verified writer held beyond the real fixture
		// lease even if the assertion fires at its conservative deadline.
		if remaining := time.Until(heldAt.Add(fixturephase.LeaseTTL + fixturephase.Cadence)); remaining > 0 {
			timer := time.NewTimer(remaining)
			defer timer.Stop()
			<-timer.C
		}
		hardeningWriterCall(t, client, "WriterProbe")
		t.Logf("forced renewal writer held since=%s duration=%s", heldAt.UTC().Format(time.RFC3339Nano), time.Since(heldAt))
	}
}

// Separate inherited pipes carry test coordination; provider traffic continues
// through the production transport and decoder adapter on its original pipes.
func hardeningRecoveryControl(t *testing.T) (<-chan string, func(string, []time.Time)) {
	t.Helper()
	if err := syscall.SetNonblock(3, true); err != nil {
		t.Fatal(err)
	}
	input, output := os.NewFile(3, "recovery-commands"), os.NewFile(4, "recovery-events")
	if input == nil || output == nil {
		t.Fatal("missing recovery load control pipes")
	}
	commands := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		reader := transport.NewReader(input)
		for {
			raw, err := reader.ReadFrame()
			if err != nil {
				return // Owner closes its pipe after joining the child.
			}
			var command string
			if json.Unmarshal(raw, &command) != nil {
				return
			}
			select {
			case commands <- command:
			case <-t.Context().Done():
				return
			}
			if command == "finish" {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = input.Close() // Unblock an owned reader during failed-test teardown.
		<-done
		_ = output.Close() // Best-effort owned pipe cleanup after publication.
	})
	writer := transport.NewWriter(output)
	return commands, func(event string, deadlines []time.Time) {
		if err := writer.WriteFrame(struct {
			Kind      string
			Deadlines []time.Time
		}{event, deadlines}); err != nil {
			t.Fatal(err)
		}
	}
}

func hardeningBusyMode(t *testing.T, root string, enabled bool) {
	t.Helper()
	path := filepath.Join(root, "native-busy-zero")
	if enabled {
		if err := hardeningWriteFile(filepath.Clean(path), nil, 0600); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := hardeningRemove(path); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func hardeningRecoveryDeadlines(controllers []*renewalController) []time.Time {
	deadlines := make([]time.Time, len(controllers))
	for i, c := range controllers {
		c.mu.Lock()
		deadlines[i] = c.deadline
		c.mu.Unlock()
	}
	return deadlines
}
