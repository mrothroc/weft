//go:build darwin || linux

package pluginserver

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/testutil/fixturephase"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

const hardeningFaultWorker = 6

type hardeningProviderReceipt struct {
	Arm, Evidence                string
	Workers, Completed, Renewals int
	Store                        string
}
type hardeningFault struct {
	phase, category string
	cause           error
}

var hardeningFaults = []hardeningFault{
	{"decode", "store_busy", preparationCodedFault(5)},
	{"task_read", "store_busy", preparationCodedFault(6)},
	{"bind", "store_busy", preparationCodedFault(517)},
	{"encode", "deadline_exceeded", context.DeadlineExceeded},
	{"task_read", "context_canceled", context.Canceled},
	{"bind", "binding_error", preparationCodedFault(11)},
	{"decode", "invalid_lease", errors.New("invalid decoded lease control")},
	{"encode", "encoding_error", errors.New("invalid encoded lease control")},
}

type hardeningNativeHeartbeat struct {
	index   int
	release chan struct{}
}
type hardeningNativePool struct {
	writerReleased                         chan struct{}
	renewalRelease                         chan struct{}
	renewalReady                           chan int
	renewalClaimed                         [8]atomic.Bool
	heartbeatClaimed                       [8]atomic.Bool
	monos                                  chan struct{}
	monoCount                              atomic.Int32
	targetTerminals                        chan struct{}
	firstRenewals                          map[string]bool
	finishing                              atomic.Bool
	finalHeartbeats                        chan int
	heartbeatReady                         chan hardeningNativeHeartbeat
	armContention                          atomic.Bool
	failed                                 chan error
	t                                      *testing.T
	root                                   string
	oracle                                 map[string]string
	mu                                     sync.Mutex
	grants, attempts, accepted, executions map[string]int
	workerGrants                           [8]int
	registered                             chan int
	phased                                 chan int
	phaseEpoch                             time.Time
	pollStart                              chan struct{}
	start, first                           chan struct{}
	firstOnce                              sync.Once
	terminal                               chan string
	engineEntered                          chan int
	engineRelease                          [8]chan struct{}
	faults                                 chan string
	firstComplete                          atomic.Bool
	faultIndex                             atomic.Int32
	quiescing                              atomic.Bool
	peerRenew                              chan int
	renewals                               atomic.Int32
	lockWitness                            atomic.Int32
}
type hardeningNativeTransport struct {
	pool        *hardeningNativePool
	registry    *Registry
	backend     *daemonWorkerBackend
	store       *sqlite.SQLiteStore
	index       int
	engines     []string
	heartbeatMu sync.Mutex
	registered  bool
	firstBeat   fixturephase.First
}

func (tr *hardeningNativeTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	p := tr.pool
	if req.Method == hostproto.MethodWorkerHeartbeat && p.finishing.Load() {
		p.finalHeartbeats <- tr.index
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if req.Method == daemonproto.MethodWorkerLease {
		limit := 1
		if tr.index == hardeningFaultWorker {
			limit = 2
		}
		p.mu.Lock()
		full := p.workerGrants[tr.index] >= limit
		p.mu.Unlock()
		if full {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if tr.index >= 6 {
			select {
			case <-p.monos:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		select {
		case <-p.pollStart:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if tr.index != 0 {
			select {
			case <-p.first:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	if req.Method == daemonproto.MethodWorkerComplete {
		var report daemonproto.WorkerCompleteParams
		if err := json.Unmarshal(req.Params, &report); err != nil {
			return nil, err
		}
		p.mu.Lock()
		tr.backend.mu.Lock()
		task := tr.backend.executions[report.ExecutionID].binding.TaskID
		tr.backend.mu.Unlock()
		p.attempts[task]++
		p.mu.Unlock()
	}
	beforeFault := p.faultIndex.Load()
	var sessions map[string]string
	var executionKeys []string
	if req.Method == daemonproto.MethodWorkerLease && tr.index == hardeningFaultWorker && p.firstComplete.Load() && int(beforeFault) < len(hardeningFaults) {
		sessions = tr.sessionSnapshot(ctx)
		tr.backend.mu.Lock()
		for key := range tr.backend.executions {
			executionKeys = append(executionKeys, key)
		}
		tr.backend.mu.Unlock()
		slices.Sort(executionKeys)
	}
	initial := false
	if req.Method == daemonproto.MethodWorkerRenew {
		var params daemonproto.WorkerExecutionBinding
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, err
		}
		p.mu.Lock()
		if p.firstRenewals == nil {
			p.firstRenewals = make(map[string]bool)
		}
		initial = !p.firstRenewals[params.ExecutionID]
		p.firstRenewals[params.ExecutionID] = true
		p.mu.Unlock()
	}
	contendingPeer := false
	if req.Method == daemonproto.MethodWorkerRenew && tr.index != hardeningFaultWorker && (p.armContention.Load() || p.quiescing.Load()) {
		// Join any native heartbeat already inside this peer's store before
		// announcing that its selected renewal is ready for the writer hold.
		tr.heartbeatMu.Lock()
		selected := p.renewalClaimed[tr.index].CompareAndSwap(false, true)
		tr.heartbeatMu.Unlock()
		if selected {
			p.renewalReady <- tr.index
			// The grant transaction proves its reserved writer with a separate
			// native connection before releasing this exact renewal cohort.
			select {
			case <-p.renewalRelease:
				contendingPeer = true
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else {
			select {
			case <-p.writerReleased:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	raw, err := func() (json.RawMessage, error) {
		if contendingPeer {
			if _, err := tr.store.DB().ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
				return nil, err
			}
			defer func() {
				if _, err := tr.store.DB().ExecContext(context.WithoutCancel(ctx), "PRAGMA busy_timeout=5000"); err != nil {
					p.t.Error(err)
				}
			}()
		}
		return tr.sendNative(ctx, req)
	}()
	if contendingPeer {
		var code interface{ Code() int }
		if !errors.As(err, &code) || code.Code()&255 != 5 {
			p.t.Errorf("worker renewal did not reach the held SQLite writer: %T", err)
		}
		// Receipt follows the actual driver refusal, not goroutine admission.
		p.peerRenew <- tr.index
	}
	if req.Method == daemonproto.MethodWorkerRenew && err != nil {
		var diagnostic *workerProtocolCause
		if errors.As(err, &diagnostic) {
			p.t.Logf("native renewal refusal worker=%d initial=%t category=%v phase=%v cause=%v", tr.index, initial, diagnostic.Details["category"], diagnostic.Details["phase"], diagnostic.cause)
		} else {
			p.t.Logf("native renewal refusal worker=%d initial=%t error=%T %v", tr.index, initial, err, err)
		}
	}
	if req.Method == hostproto.MethodWorkerRegister && err == nil && !tr.registered {
		p.registered <- tr.index
		select {
		case <-p.start:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		target := p.phaseEpoch.Add(fixturephase.Offset(fixturephase.Cadence, tr.index, cap(p.registered)))
		if err := fixturephase.Wait(ctx, target); err != nil {
			return nil, err
		}
		tr.registered = true
		tr.firstBeat.Schedule(target.Add(fixturephase.Cadence))
		p.phased <- tr.index
	}
	if req.Method == daemonproto.MethodWorkerLease && err == nil {
		lease, decodeErr := daemonproto.DecodeWorkerLease(raw)
		if decodeErr != nil {
			return nil, decodeErr
		}
		p.mu.Lock()
		p.grants[lease.TaskID]++
		p.workerGrants[tr.index]++
		p.mu.Unlock()
		if p.oracle[lease.TaskID] != lease.RequiredEngine || !slices.Contains(tr.engines, p.oracle[lease.TaskID]) {
			p.t.Errorf("engine membership violated by grant to worker %d", tr.index)
			select {
			case p.failed <- errors.New("engine membership grant assertion failed"):
			default:
			}
		}
		if tr.index == 0 {
			p.firstOnce.Do(func() { close(p.first) })
		}
	}
	if req.Method == daemonproto.MethodWorkerLease && err != nil && tr.index == hardeningFaultWorker && p.faultIndex.Load() > beforeFault {
		var count int
		if readErr := tr.store.DB().QueryRowContext(ctx, "SELECT count(*) FROM task_queue WHERE status='leased' AND leased_by=?", tr.backend.ownerID()).Scan(&count); readErr != nil {
			return nil, readErr
		}
		if count != 0 {
			p.t.Errorf("post-grant preparation failure left %d orphan grants", count)
			select {
			case p.failed <- errors.New("post-grant orphan assertion failed"):
			default:
			}
		}
		var typed *daemonproto.LeaseAcquisitionError
		if !errors.As(err, &typed) || typed.Outcome != "not_granted" || typed.Category != hardeningFaults[beforeFault].category || typed.Phase != hardeningFaults[beforeFault].phase {
			p.t.Errorf("preparation failure lost typed not-granted outcome")
		}

		if !reflect.DeepEqual(sessions, tr.sessionSnapshot(ctx)) {
			p.t.Error("failed preparation changed session state")
		}
		afterKeys := []string{}
		tr.backend.mu.Lock()
		for key := range tr.backend.executions {
			afterKeys = append(afterKeys, key)
		}
		tr.backend.mu.Unlock()
		slices.Sort(afterKeys)
		if !slices.Equal(executionKeys, afterKeys) {
			p.t.Error("failed preparation published execution state")
		}
		p.faults <- fmt.Sprint(p.faultIndex.Load())
	}
	var pe *transport.ProtocolError
	if errors.As(err, &pe) {
		if pe.Code == "INTERNAL" {
			p.t.Errorf("native store error escaped as INTERNAL: method=%s cause=%v", req.Method, errors.Unwrap(err))
			select {
			case p.failed <- errors.New("native INTERNAL assertion failed"):
			default:
			}
		}
		// Exercise the same framed protocol error representation consumed by the
		// production host decoder, with request-bound evidence retained.
		frame, encodeErr := json.Marshal(transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Error: pe})
		if encodeErr != nil {
			return nil, encodeErr
		}
		var received transport.Response
		if decodeErr := json.Unmarshal(frame, &received); decodeErr != nil {
			return nil, decodeErr
		}
		received.Error.CaptureResponseErrorWire(frame, req.RequestID)
		return nil, received.Error
	}
	if err != nil {
		return nil, err
	}
	if req.Method == daemonproto.MethodWorkerRenew {
		p.renewals.Add(1)
	}
	if req.Method == daemonproto.MethodWorkerComplete {
		var report daemonproto.WorkerCompleteParams
		if err := json.Unmarshal(req.Params, &report); err != nil {
			return nil, err
		}
		p.mu.Lock()
		tr.backend.mu.Lock()
		task := tr.backend.executions[report.ExecutionID].binding.TaskID
		tr.backend.mu.Unlock()
		p.accepted[task]++
		p.mu.Unlock()
		if tr.index == hardeningFaultWorker {
			p.firstComplete.Store(true)
			p.targetTerminals <- struct{}{}
		}
		p.terminal <- task
	}

	if req.Method == hostproto.MethodWorkerHeartbeat && tr.index != hardeningFaultWorker && p.armContention.Load() && p.heartbeatClaimed[tr.index].CompareAndSwap(false, true) {
		gate := make(chan struct{})
		p.heartbeatReady <- hardeningNativeHeartbeat{tr.index, gate}
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &plugin.Response{Result: raw}, nil
}

func (tr *hardeningNativeTransport) sendNative(ctx context.Context, req *plugin.Request) (json.RawMessage, error) {
	if req.Method == hostproto.MethodWorkerHeartbeat {
		tr.heartbeatMu.Lock()
		// A released heartbeat can find the controller's previous renewal
		// queued and do nothing. Keep driving that peer until it enlists.
		if tr.pool.quiescing.Load() && (tr.index == hardeningFaultWorker || tr.pool.renewalClaimed[tr.index].Load()) {
			tr.heartbeatMu.Unlock()
			select {
			case <-tr.pool.writerReleased:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else {
			defer tr.heartbeatMu.Unlock()
		}
		if tr.pool.t != nil {
			tr.firstBeat.Observe(tr.pool.t.Log, "Base/Acquisition", "heartbeat", tr.index)
		}
	}
	return tr.registry.HandleRequest(ctx, req.RequestID, req.Component, req.Method, req.Params)
}

func (*hardeningNativeTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (*hardeningNativeTransport) Close() error { return nil }

type hardeningNativeEngine struct {
	pool  *hardeningNativePool
	index int
}

func (e hardeningNativeEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	ctx = execproc.WithProcessIdentityProbe(ctx, procidentity.ExecutionProbe{})
	p := e.pool
	p.mu.Lock()
	p.executions[lease.TaskID]++
	ordinal := p.executions[lease.TaskID]
	p.mu.Unlock()
	if ordinal != 1 {
		return gate.StageOutput{}, errors.New("duplicate engine execution")
	}
	//nolint:gosec // G702: parent writes and warms this private fake engine with WriteFakeEngine; no caller-selected program.
	cmd := exec.CommandContext(ctx, os.Getenv("GO_WORKER_HARDENING_ENGINE"))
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
	cmd.Dir = ws.RootDir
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
		return gate.StageOutput{}, errors.New("fake engine did not reach barrier")
	}
	if e.index < 6 && p.monoCount.Add(1) == 6 {
		close(p.monos)
	}
	p.engineEntered <- e.index
	select {
	case <-p.engineRelease[e.index]:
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

type hardeningNativeWorkspace struct{ root string }

func (p hardeningNativeWorkspace) Provision(_ context.Context, o executor.ProvisionOpts) (*executor.Workspace, error) {
	root, err := os.MkdirTemp(p.root, "workspace-")
	if err != nil {
		return nil, err
	}
	return &executor.Workspace{RootDir: root, TaskID: o.TaskID}, nil
}
func (hardeningNativeWorkspace) Cleanup(_ context.Context, ws *executor.Workspace) error {
	return os.RemoveAll(ws.RootDir)
}

func hardeningAwait[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(30 * time.Second):
		t.Fatal("capstone phase receipt missing")
		var zero T
		return zero
	}
}

func TestHardeningContentionHeartbeatKeepsDrivingRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := &hardeningNativePool{writerReleased: make(chan struct{})}
		pool.quiescing.Store(true)
		tr := &hardeningNativeTransport{pool: pool, registry: NewRegistry()}
		calls := 0
		tr.registry.Register("daemon", hostproto.MethodWorkerHeartbeat, func(context.Context, json.RawMessage) (json.RawMessage, error) {
			calls++
			return json.RawMessage(`{"ok":true}`), nil
		})
		req := &plugin.Request{Component: "daemon", Method: hostproto.MethodWorkerHeartbeat}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		// The first released heartbeat found an earlier renewal queued.
		// A later heartbeat must still reach the host to drive selection.
		if _, err := tr.Send(ctx, req); err != nil || calls != 1 {
			t.Fatalf("heartbeat parked before its renewal was selected: native calls=%d, err=%v", calls, err)
		}
		pool.renewalClaimed[tr.index].Store(true)
		if _, err := tr.Send(ctx, req); !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
			t.Fatalf("heartbeat reached native storage after renewal selection: native calls=%d, err=%v", calls, err)
		}
	})
}

func TestWorkerHardeningProviderCompanion(t *testing.T) {
	if os.Getenv("GO_WORKER_HARDENING_ACTIVE") != "1" {
		t.Skip("private capstone companion")
	}
	if os.Getenv("GO_WEFT_TEST_ISOLATED") != "1" || os.Getenv("GO_WORKER_HARDENING_CASE") != "Base/Acquisition" {
		t.Fatal("invalid isolated case bootstrap")
	}
	root := hardeningProviderBootstrap(t)
	p := &hardeningNativePool{t: t, root: root, writerReleased: make(chan struct{}), renewalRelease: make(chan struct{}), renewalReady: make(chan int, 8), monos: make(chan struct{}), targetTerminals: make(chan struct{}, 2), heartbeatReady: make(chan hardeningNativeHeartbeat, 8), finalHeartbeats: make(chan int, 8), oracle: make(map[string]string), grants: make(map[string]int), attempts: make(map[string]int), accepted: make(map[string]int), executions: make(map[string]int), registered: make(chan int, 8), phased: make(chan int, 8), pollStart: make(chan struct{}), start: make(chan struct{}), first: make(chan struct{}), terminal: make(chan string, 64), failed: make(chan error, 16), engineEntered: make(chan int, 64), faults: make(chan string, 16), peerRenew: make(chan int, 64)}
	raw, err := hardeningReadFile(filepath.Clean(filepath.Join(root, "engine-oracle.json")))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &p.oracle); err != nil {
		t.Fatal(err)
	}
	firstEngine, err := hardeningReadFile(filepath.Clean(filepath.Join(root, "first-engine.txt")))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 8)
	var fenceStore *sqlite.SQLiteStore
	for i := range 8 {
		hostAt := time.Now()
		p.engineRelease[i] = make(chan struct{})
		store, err := sqlite.New(filepath.Join(root, ".weft", "sdlc.db"), root, false)
		if err != nil {
			t.Fatal(err)
		}

		var sequence int
		var schema, file string
		if err := store.DB().QueryRowContext(t.Context(), "PRAGMA database_list").Scan(&sequence, &schema, &file); err != nil {
			t.Fatal(err)
		}
		if schema != "main" || filepath.Clean(file) != filepath.Join(root, ".weft", "sdlc.db") {
			t.Fatal("workers do not share the same native store file")
		}
		store.DB().SetMaxOpenConns(1)
		t.Cleanup(func() { _ = store.Close() })
		if i == 0 {
			fenceStore = store
		}
		native, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
		if err != nil {
			t.Fatal(err)
		}
		backend, err := hardeningProviderBackend(native)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("cost_phase worker=%d phase=native-host-start wall_seconds=%.6f", i, time.Since(hostAt).Seconds())
		engines := []string{"engine-a"}
		if i >= 3 && i < 6 {
			engines = []string{"engine-b"}
		}
		if i >= 6 {
			engines = []string{"engine-a", "engine-b"}
		}
		if string(firstEngine) == "engine-b" {
			for n, engine := range engines {
				if engine == "engine-a" {
					engines[n] = "engine-b"
				} else {
					engines[n] = "engine-a"
				}
			}
		}
		registry := NewRegistry()
		// Bind the real lazy registrar to this exact backend in the private copy.
		hardeningBackendOverride = backend
		hardeningRegister(registry, native)
		// Resolve synchronously before the next instance; no mutable factory binding
		// is shared by active workers.
		identity := worker.WorkerIdentity{WorkerID: fmt.Sprintf("contender-%d", i), Engines: engines, MaxParallel: 1, Labels: map[string]string{worker.ProjectRootLabel: root, daemonproto.ProcessDrainWorkspaceLabel: daemonproto.ProcessDrainWorkspaceLeaseIsolated}}
		registeredAt := time.Now()
		registration, _ := json.Marshal(hostproto.WorkerRegisterParams{Identity: identity})
		if _, err := registry.HandleRequest(t.Context(), "pre-register", "daemon", hostproto.MethodWorkerRegister, registration); err != nil {
			t.Fatal(err)
		}
		t.Logf("cost_phase worker=%d phase=registrations wall_seconds=%.6f", i, time.Since(registeredAt).Seconds())
		hardeningBackendOverride = nil
		if i == hardeningFaultWorker {
			backend.leasePreparationProbe = func(phase string) error {
				phases := hardeningFaults
				index := int(p.faultIndex.Load())
				if !p.firstComplete.Load() || index >= len(phases) || phase != phases[index].phase {
					return nil
				}
				if index == 0 {
					p.armContention.Store(false)
					db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "sdlc.db"))
					if err != nil {
						return err
					}
					defer func() { _ = db.Close() }() // Best-effort cleanup; operation results are checked separately.
					db.SetMaxOpenConns(1)
					if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
						return err
					}
					_, busy := db.ExecContext(ctx, "BEGIN IMMEDIATE")
					if busy == nil {
						_, rollbackErr := db.ExecContext(ctx, "ROLLBACK")
						witnessErr := errors.Join(errors.New("real SQLite writer contention witness missing"), rollbackErr)
						p.failed <- witnessErr
						return witnessErr
					}
					var code interface{ Code() int }
					if !errors.As(busy, &code) || code.Code()&255 != 5 {
						witnessErr := fmt.Errorf("unexpected writer witness: %w", busy)
						p.failed <- witnessErr
						return witnessErr
					}
					p.lockWitness.Add(1)
					// The native BUSY receipt above establishes the hold before any
					// selected renewal is allowed to enter its production handler.
					close(p.renewalRelease)
					peers := map[int]bool{}
					for len(peers) < 7 {
						index := hardeningAwait(t, p.peerRenew)
						if peers[index] {
							t.Fatal("duplicate selected renewal receipt")
						}
						peers[index] = true
					}
					p.quiescing.Store(false)
					close(p.writerReleased)
				}
				p.faultIndex.Add(1)
				return phases[index].cause
			}
		}
		tr := &hardeningNativeTransport{pool: p, registry: registry, backend: backend, store: store, index: i, engines: engines}
		manifest, err := plugin.ParseManifest(weftlocal.ManifestYAML)
		if err != nil {
			t.Fatal(err)
		}
		manager := plugin.NewPluginManager()
		manager.InsertTestPlugin(manifest.Name, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: manifest, Source: plugin.SourceProject}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: tr})
		leaser, reporter, lifecycle := cli.NewPluginWorkerBackend(plugin.NewComponentRouter(manager))
		loop := worker.NewWorkerLoop(leaser, reporter, lifecycle, func(name string) (executor.RuntimeEngine, error) {
			if !slices.Contains(engines, name) {
				return nil, errors.New("engine factory mismatch")
			}
			return hardeningNativeEngine{p, i}, nil
		}, hardeningNativeWorkspace{root}, nil, identity, 1, 250*time.Millisecond, 250*time.Millisecond)
		go func() { done <- loop.Run(ctx) }()
	}
	defer func() {
		cancel()
		for range 8 {
			if err := hardeningAwait(t, done); err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		}
	}()
	registered := map[int]bool{}
	for range 8 {
		registered[hardeningAwait(t, p.registered)] = true
	}
	if len(registered) != 8 {
		t.Fatal("registration cohort incomplete")
	}
	hardeningFenceControl(t, root, fenceStore)
	if t.Failed() {
		t.FailNow()
	}
	p.phaseEpoch = time.Now()
	close(p.start)
	for range 8 {
		_ = hardeningPoolAwait(t, p, p.phased)
	}
	close(p.pollStart)
	entered := map[int]bool{}
	for len(entered) < 8 {
		entered[hardeningPoolAwait(t, p, p.engineEntered)] = true
	}

	p.armContention.Store(true)
	prepared := make([]hardeningNativeHeartbeat, 7)
	for i := range 7 {
		prepared[i] = hardeningAwait(t, p.heartbeatReady)
	}
	// Every peer heartbeat has returned from native SQL and is parked here.
	// Once each peer supplies its renewal, stop its subsequent heartbeats
	// from occupying that renewal connection.
	p.quiescing.Store(true)
	for _, beat := range prepared {
		close(beat.release)
	}
	renewalPeers := map[int]bool{}
	for len(renewalPeers) < 7 {
		index := hardeningAwait(t, p.renewalReady)
		if renewalPeers[index] {
			t.Fatal("duplicate selected renewal admission")
		}
		renewalPeers[index] = true
	}
	close(p.engineRelease[hardeningFaultWorker])
	for range len(hardeningFaults) {
		_ = hardeningPoolAwait(t, p, p.faults)
	}
	// Join the target's original and recovered row before the other terminal
	// writers start. Admission refusal is a separately bound release arm.
	for range 2 {
		_ = hardeningPoolAwait(t, p, p.targetTerminals)
	}
	for i := range 8 {
		if i != hardeningFaultWorker {
			close(p.engineRelease[i])
		}
	}

	for range len(p.oracle) {
		_ = hardeningPoolAwait(t, p, p.terminal)
	}
	p.finishing.Store(true)
	for range 8 {
		_ = hardeningAwait(t, p.finalHeartbeats)
	}
	p.mu.Lock()
	for task := range p.oracle {
		if p.grants[task] != 1 || p.executions[task] != 1 || p.attempts[task] != 1 || p.accepted[task] != 1 {
			t.Errorf("exactly-once violated: grants=%d engines=%d calls=%d accepted=%d", p.grants[task], p.executions[task], p.attempts[task], p.accepted[task])
		}
	}
	for _, count := range p.workerGrants {
		if count == 0 {
			t.Error("worker did not lease real work")
		}
	}
	p.mu.Unlock()
	if int(p.faultIndex.Load()) != len(hardeningFaults) || p.lockWitness.Load() == 0 {
		t.Fatal("fault/contention coverage incomplete")
	}
	receipt := hardeningProviderReceipt{Arm: "Base/Acquisition", Evidence: "Composed", Workers: 8, Completed: len(p.oracle), Renewals: int(p.renewals.Load()), Store: filepath.Join(root, ".weft", "sdlc.db")}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := hardeningWriteFile(filepath.Clean(os.Getenv("GO_WORKER_HARDENING_RECEIPT")), encoded, 0600); err != nil {
		t.Fatal(err)
	}
}

func (tr *hardeningNativeTransport) sessionSnapshot(ctx context.Context) map[string]string {
	p := tr.pool
	p.mu.Lock()
	ids := []any{}
	for id := range p.oracle {
		if p.grants[id] == 0 {
			ids = append(ids, id)
		}
	}
	p.mu.Unlock()
	out := make(map[string]string)
	if len(ids) == 0 {
		return out
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := tr.store.DB().QueryContext(ctx, "SELECT id,status||'|'||metadata_json||'|'||updated_at FROM work_sessions WHERE task_id IN ("+marks+") ORDER BY id", ids...)
	if err != nil {
		p.t.Error(err)
		return out
	}
	defer func() { _ = rows.Close() }() // Best-effort cleanup; operation results are checked separately.
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			p.t.Error(err)
			return out
		}
		out[id] = state
	}
	if err := rows.Err(); err != nil {
		p.t.Error(err)
	}
	return out
}
func hardeningFenceControl(t *testing.T, root string, store *sqlite.SQLiteStore) {
	t.Helper()
	id, err := hardeningReadFile(filepath.Clean(filepath.Join(root, "fence-control.txt")))
	if err != nil {
		t.Fatal(err)
	}
	native, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	b, err := newTestDaemonWorkerBackend(native)
	if err != nil {
		t.Fatal(err)
	}
	// Only this explicit predecessor fixture uses the existing non-holding policy.
	// All eight ordinary worker bindings retain the production holding policy.
	b.processDrainDeclared = false
	identity := worker.WorkerIdentity{WorkerID: "predecessor-control", Engines: []string{"engine-a", "engine-b"}, MaxParallel: 1, Labels: map[string]string{worker.ProjectRootLabel: root}}
	// Non-managed re-grant control: an expired tmpdir grant is held under its
	// recorded allocation instead, so this predecessor registers project_root.
	identity.Labels[daemonproto.ExternalEffectWorkspaceKindLabel] = daemonproto.ExternalEffectWorkspaceProject
	if _, err := b.handleRegister(t.Context(), redispatchRaceJSON(t, hostproto.WorkerRegisterParams{Identity: identity})); err != nil {
		t.Fatal(err)
	}
	clock := &renewalClock{now: time.Now().UTC()}
	if err := b.ownerLeaser().ConfigureLeaseClock(4*time.Second, clock.read); err != nil {
		t.Fatal(err)
	}
	host, err := procidentity.ProcessHostIdentity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	acquire := func() daemonproto.WorkerLeaseResult {
		raw, err := b.handleLease(t.Context(), redispatchRaceJSON(t, daemonproto.WorkerLeaseParams{RunContractVersion: hostproto.RunContractVersion, ProcessDrainVersion: 1, ProcessHost: host}))
		if err != nil {
			t.Fatal(err)
		}
		lease, err := daemonproto.DecodeWorkerLease(raw)
		if err != nil {
			t.Fatal(err)
		}
		return lease
	}
	first := acquire()
	if first.TaskID != string(id) {
		t.Fatal("fence control did not acquire its independently ordered row")
	}
	old := executor.LeaseRef{Token: first.LeaseToken, Generation: first.LeaseGeneration}
	if err := b.ownerLeaser().DeclineLease(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Millisecond)
	current := acquire()
	if current.LeaseToken != first.LeaseToken || current.LeaseGeneration == first.LeaseGeneration {
		t.Fatal("control did not regrant the same row")
	}
	ref := executor.LeaseRef{Token: current.LeaseToken, Generation: current.LeaseGeneration}
	snapshot := func() string {
		var state string
		if err := store.DB().QueryRowContext(t.Context(), "SELECT status||'|'||leased_by||'|'||lease_generation||'|'||lease_expires_at FROM task_queue WHERE id=?", ref.Token).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	clock.advance(time.Millisecond)
	before := snapshot()
	// Reach the real SQL identity predicate without an additional run-echo guard
	// masking removal of either token or generation. Also test the full predecessor.
	for _, forged := range []executor.LeaseRef{{Token: ref.Token + "-missing", Generation: ref.Generation}, old} {
		if _, err := b.ownerLeaser().RenewLease(t.Context(), forged); err == nil {
			t.Error("SQL acquisition identity fence accepted a stale reference")
		}
		if snapshot() != before {
			t.Error("refused stale reference changed current owner or expiry")
		}
	}
	oldBinding := executor.LeaseBinding{Run: first.Run, ExecutionID: first.ExecutionID, TaskID: first.TaskID, Lease: old}
	if _, err := b.ownerLeaser().RenewLease(executor.WithLeaseBinding(t.Context(), oldBinding), old); err == nil {
		t.Error("full predecessor renewed a successor")
	}
	if snapshot() != before {
		t.Error("predecessor changed successor authority")
	}
	binding := daemonproto.WorkerExecutionBinding{ExecutionID: current.ExecutionID, Lease: &ref, Run: &current.Run}
	if _, err := b.handleAck(t.Context(), redispatchRaceJSON(t, hostproto.LeaseTokenParams{WorkerExecutionBinding: binding, LeaseToken: ref.Token})); err != nil {
		t.Fatal(err)
	}
	if _, err := b.handleComplete(t.Context(), redispatchRaceJSON(t, daemonproto.WorkerCompleteParams{WorkerExecutionBinding: binding, LeaseToken: ref.Token, Result: executor.RunResult{Success: true}})); err != nil {
		t.Fatal(err)
	}
	t.Log("token, generation and real predecessor fence controls joined")
}

func hardeningPoolAwait[T any](t *testing.T, p *hardeningNativePool, ch <-chan T) T {
	t.Helper()
	select {
	case err := <-p.failed:
		t.Fatal(err)
	case value := <-ch:
		return value
	case <-time.After(30 * time.Second):
		t.Fatal("native cohort phase missing")
	}
	var zero T
	return zero
}
