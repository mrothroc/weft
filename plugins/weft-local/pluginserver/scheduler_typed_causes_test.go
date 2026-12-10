//go:build unix

package pluginserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/pi"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/testutil/nativecapture"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// The fixture uses the sanctioned embedded provider transport, with actual
// framing and JSON serialization on both sides, so Go error identity cannot
// leak across the observation boundary. Handlers and error mapping are real.
type schedulerCauseWire struct {
	transport *plugin.EmbeddedTransport
	mu        sync.Mutex
	methods   map[uintptr]string
	calls     map[string]int
	last      map[string]string
	renewals  []string
}

func newSchedulerCauseWire(t *testing.T, f *redispatchFixture, b *schedulerExecutionBridge) *schedulerCauseWire {
	t.Helper()
	w := &schedulerCauseWire{transport: plugin.NewEmbeddedTransport(), methods: map[uintptr]string{}, calls: map[string]int{}, last: map[string]string{}}
	t.Cleanup(func() { _ = w.transport.Close() })
	for name, handler := range map[string]MethodHandler{
		hostproto.MethodWorkerAck: b.b.handleAck, daemonproto.MethodWorkerRenew: b.b.handleRenew, daemonproto.MethodWorkerDecline: b.b.handleDecline,
		hostproto.MethodWorkerProgress: b.b.handleProgress, daemonproto.MethodWorkerComplete: b.b.handleComplete, daemonproto.MethodWorkerFail: b.b.handleFail,
		daemonproto.MethodWorkerEscalate: b.b.handleEscalate, daemonproto.MethodWorkerWorkflowState: b.b.handleWorkflowState, hostproto.MethodWorkerGateEvaluation: b.b.handleGateEvaluation,
		daemonproto.MethodWorkerLeaseLost: b.b.handleLeaseLost, hostproto.MethodDaemonLock: b.b.handleExecutionLock, hostproto.MethodDaemonUnlock: b.b.handleExecutionUnlock,
		daemonproto.MethodWorkerRunState: b.b.handleRunState,
	} {
		w.methods[reflect.ValueOf(handler).Pointer()] = name
		if e := w.transport.RegisterHandler("daemon", name, plugin.HandlerFunc(handler)); e != nil {
			t.Fatal(e)
		}
	}
	provider, e := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.store.WorkflowProjectRoot()))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = provider.Close() })
	if e = w.transport.RegisterHandler("daemon", hostproto.MethodRunContract, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		return provider.HandleComponentRequest(ctx, "daemon", hostproto.MethodRunContract, raw)
	}); e != nil {
		t.Fatal(e)
	}
	b.wire = func(ctx context.Context, fn func(context.Context, json.RawMessage) (json.RawMessage, error), raw json.RawMessage) (json.RawMessage, error) {
		name := w.methods[reflect.ValueOf(fn).Pointer()]
		if name == "" {
			return nil, fmt.Errorf("unregistered wire handler")
		}
		return w.call(ctx, name, raw)
	}
	return w
}
func (w *schedulerCauseWire) call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	req := plugin.Request{Type: plugin.TypeRequest, RequestID: "typed-" + method, Component: "daemon", Method: method, Params: raw}
	var frame bytes.Buffer
	if e := transport.NewWriter(&frame).WriteFrame(req); e != nil {
		return nil, e
	}
	encoded, e := transport.NewReader(&frame).ReadFrame()
	if e != nil {
		return nil, e
	}
	var received plugin.Request
	if e = json.Unmarshal(encoded, &received); e != nil {
		return nil, e
	}
	response, e := w.transport.Send(ctx, &received)
	if e != nil {
		var pe *transport.ProtocolError
		if !errors.As(e, &pe) {
			return nil, e
		}
		response = &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Error: pe}
	}
	frame.Reset()
	if e = transport.NewWriter(&frame).WriteFrame(response); e != nil {
		return nil, e
	}
	encoded, e = transport.NewReader(&frame).ReadFrame()
	if e != nil {
		return nil, e
	}
	var decoded plugin.Response
	if e = json.Unmarshal(encoded, &decoded); e != nil {
		return nil, e
	}
	w.mu.Lock()
	w.calls[method]++
	w.last[method] = string(encoded)
	if method == daemonproto.MethodWorkerRenew && len(w.renewals) < 8 {
		w.renewals = append(w.renewals, string(encoded))
	}
	w.mu.Unlock()
	return hostproto.DecodeDaemonResponse(method, &decoded)
}
func (w *schedulerCauseWire) count(method string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls[method]
}

type schedulerSessionGate struct {
	root    string
	calls   int
	removed int
}

func (g *schedulerSessionGate) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	g.calls++
	files, e := filepath.Glob(filepath.Join(g.root, ".weft", "run-sessions", "*", "*.jsonl"))
	if e != nil {
		return nil, e
	}
	for _, p := range files {
		if e = os.Remove(p); e != nil {
			return nil, e
		}
		g.removed++
	}
	return &gate.RunResult{Accepted: false, Results: []gate.GateResult{{GateName: "inspect", Passed: false, Violations: []gate.Violation{{Type: "correctness", Severity: "error", Description: "retry in the same session"}}}}}, nil
}

// schedulerUnavailableCensus keeps real owned-leader identity and signalling,
// but supplies the evidence failure this loss test must tolerate. No host-wide
// census timing is part of the lease-loss contract; unknown never means gone.
type schedulerUnavailableCensus struct{ native procidentity.ExecutionProbe }

func (p schedulerUnavailableCensus) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	return p.native.Capture(ctx, pid)
}
func (p schedulerUnavailableCensus) SignalOwned(ctx context.Context, id execproc.ProcessIdentity) error {
	return p.native.SignalOwned(ctx, id)
}
func (schedulerUnavailableCensus) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	return nil, errors.New("controlled loss census unavailable")
}

func TestSchedulerProducer_TypedCausesAcrossBoundary(t *testing.T) {
	for _, kind := range []string{"session", "timeout", "audit", "loss", "loss_running"} {
		t.Run(kind, func(t *testing.T) {
			runningLoss := kind == "loss_running"
			kind = strings.TrimSuffix(kind, "_running")
			var f *redispatchFixture
			var b *schedulerExecutionBridge
			var lease daemonproto.WorkerLeaseResult
			switch kind {
			case "session":
				workflow := strings.Replace(schedulerParityWorkflow, "executor_action: execute}", "executor_action: execute, execution: {session_affinity: in_progress}}", 1)
				f, b, lease = schedulerConfiguredWorkflowLease(t, workflow, dispatch.ConfigSnapshot{ExecutorDefaults: executor.ExecutionSettingsSnapshot{"engine": {Adapter: "pi", Model: "fixture"}}})
			case "timeout":
				f, b, lease = schedulerConfiguredWorkflowLease(t, schedulerParityWorkflow, dispatch.ConfigSnapshot{ExecutionTimeout: 250 * time.Millisecond})
			default:
				f, b, lease = schedulerParityLease(t)
			}
			wire := newSchedulerCauseWire(t, f, b)
			root := f.store.WorkflowProjectRoot()
			var engine executor.RuntimeEngine
			var record *schedulerRecordingCLI
			var gates executor.GateRunnerIface = &schedulerParityGates{}
			config := worker.RunOnceConfig{Reporter: b, Provisioner: renewalWorkspace{root: root}, Locker: b, LockerID: "host-worker"}
			var sessionGate *schedulerSessionGate
			var auditMarker string
			var ready chan struct{}
			var cliReady chan int
			var proof *schedulerProcessProof
			if kind == "session" {
				gitfixture.Init(t, root, gitfixture.InitOptions{})
				base, e := filepath.EvalSymlinks(t.TempDir())
				if e != nil {
					t.Fatal(e)
				}
				if e = os.Chmod(base, 0700); e != nil {
					t.Fatal(e)
				}
				provisioner, e := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: base, SourceRoot: root})
				if e != nil {
					t.Fatal(e)
				}
				config.Provisioner = provisioner
				binary, capture := nativecapture.NewNativeCapture(t, `session=''
while [ "$#" -gt 0 ]; do
 case "$1" in --session) session="$2"; shift;; esac
 shift
done
if [ -n "$session" ]; then
 printf '{"type":"session","version":3,"id":"typed-session","timestamp":"2026-10-20T00:00:00.000Z","cwd":"%s"}\n' "$PWD" > "$session"
 printf '%s\n' '{"type":"model_change","provider":"fixture","modelId":"fixture"}' >> "$session"
fi
`+executortest.PiStreamScript(executortest.PiSuccess("first output")))
				reg := iexecutor.NewExecutorRegistry()
				reg.RegisterAdapter("pi", pi.NewWorkerAdapterFactory(false, executor.VerbosityQuiet, func(string) (string, error) { return binary, nil }))
				if e := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "engine", Adapter: "pi", Model: "fixture", MaxConcurrent: 1}}); e != nil {
					t.Fatal(e)
				}
				factory := runcomposition.EngineFactoryFromRegistry(reg)
				sessionGate = &schedulerSessionGate{root: root}
				gates = sessionGate
				config.EngineFactory = factory
				config.CapabilityFactory = (runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}).PoolCapabilityFactory(wire.call)
				t.Cleanup(func() { t.Logf("native capture=%s", capture) })
			} else {
				script := "#!/bin/sh\ncat >/dev/null\nprintf 'typed cause engine output'\n"
				if kind == "timeout" {
					if lease.Contract.ExecutionTimeout != 250*time.Millisecond {
						t.Fatal("Service did not freeze the selected execution timeout")
					}
					script = "#!/bin/sh\ntrap '' TERM INT\ncat >/dev/null\nprintf 'READY %s\\n' \"$$\"\nwhile :; do :; done\n"
					cliReady = make(chan int, 1)
				}
				engine, record = schedulerCLIEngine(t, b, script)
				if cliReady != nil {
					record.stdoutTransform = func(capture, tee io.Writer) io.Writer {
						writer := &schedulerCLIReady{pid: cliReady}
						if tee != nil {
							return io.MultiWriter(capture, tee, writer)
						}
						return io.MultiWriter(capture, writer)
					}
				}
				config.EngineFactory = func(string) (executor.RuntimeEngine, error) { return engine, nil }
			}

			if runningLoss {
				// The real worker preserves its last confirmed monotonic horizon.
				// Negotiate a finite short TTL before bootstrap, then expire the
				// provider grant after readiness; loss must join within that TTL.
				if err := b.b.ownerLeaser().ConfigureLeaseClock(time.Second, time.Now); err != nil {
					t.Fatal(err)
				}
				ready = make(chan struct{})
				proof = &schedulerProcessProof{}
				binary := filepath.Join(t.TempDir(), "owned-loss-engine")
				executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf 'READY\\n'\nwhile :; do :; done\n")
				process := schedulerProcessEngine{binary: binary, output: &schedulerReadyWriter{ready: ready}}
				config.EngineFactory = func(string) (executor.RuntimeEngine, error) { return process, nil }

				b.lossAck = make(chan error, 1)
				b.renewalResult = make(chan error, 2)
			}
			if kind == "audit" {
				auditMarker = filepath.Join(root, "typed-audit-evidence")
				if e := os.WriteFile(auditMarker, []byte("exact retained audit material"), 0600); e != nil {
					t.Fatal(e)
				}
				config.Provisioner = &schedulerRetainedWorkspace{root: root, marker: auditMarker}
				if _, e := f.store.DB().Exec(`CREATE TRIGGER typed_audit_refusal BEFORE INSERT ON task_progress WHEN json_extract(NEW.notes,'$.kind')='gate_evaluation' BEGIN SELECT RAISE(ABORT,'typed audit refusal'); END`); e != nil {
					t.Fatal(e)
				}
			}
			config.Gates = gates
			config.Workflow = worker.NewWorkflowRunner(b, config.EngineFactory, config.Provisioner, gates)
			if kind == "loss" && !runningLoss {
				// Bootstrap's real provider writer finds that this exact acquisition expired.
				if _, e := f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE run_id=?", "2000-01-01T00:00:00.000000000Z", lease.Run.RunID); e != nil {
					t.Fatal(e)
				}
			}
			runner := worker.NewRunOnceExecutor(config)
			var out worker.RunObservation
			var e error
			if runningLoss {
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, proof), schedulerUnavailableCensus{})
				ticks, tickArmed := make(chan struct{}, 1), make(chan struct{})
				watchdog, watchdogArmed := make(chan struct{}), make(chan struct{})
				ctx = restrictFixtureTimers(ctx, func(arm execproc.TimeoutArm) <-chan struct{} {
					switch {
					case arm.Owner == "worker-renewal-tick" && arm.Duration == 100*time.Millisecond:
						close(tickArmed)
						return ticks
					case arm.Owner == "worker-watchdog" && arm.Instance == lease.ExecutionID && arm.Duration > 0 && arm.Duration <= time.Second:
						select {
						case <-watchdogArmed:
							t.Errorf("running-loss watchdog was superseded: %+v", arm)
						default:
							close(watchdogArmed)
						}
						return watchdog
					default:
						t.Errorf("unexpected running-loss arm: %+v", arm)
						return nil
					}
				}, "worker-renewal-tick", "worker-watchdog")
				done := make(chan struct{})
				go func() {
					defer close(done)
					out, e = runner.RunOnce(ctx, worker.RunInput{Lease: lease.ToTaskLease(), Authority: b, RenewalCadence: 100 * time.Millisecond, NextSequence: 1, ResultExpectation: "observational"})
				}()
				defer func() { cancel(); <-done }()
				schedulerWait(t, ready, "loss child readiness")
				bootstrap := concurrencyWait(t, b.renewalResult, "running-loss renewal bootstrap")
				if bootstrap != nil {
					t.Fatalf("running-loss bootstrap failed: %v", bootstrap)
				}
				schedulerWait(t, watchdogArmed, "running-loss confirmed validity arm")
				var expiryText string
				if err := f.store.DB().QueryRow("SELECT lease_expires_at FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&expiryText); err != nil {
					cancel()
					<-done
					t.Fatal(err)
				}
				expiry, err := timefmt.Parse(expiryText)
				if err != nil {
					cancel()
					<-done
					t.Fatal(err)
				}
				if _, err = f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE run_id=?", timefmt.Format(time.Now().Add(-time.Second)), lease.Run.RunID); err != nil {
					cancel()
					<-done
					t.Fatal(err)
				}
				t.Logf("expired running acquisition original expiry=%s", expiry)
				schedulerWait(t, tickArmed, "running-loss renewal tick arm")
				ticks <- struct{}{}
				observed := concurrencyWait(t, b.renewalResult, "running-loss renewal attempt")
				fireRunningLossWatchdog(t, lease, observed, watchdog)
				select {
				case <-done:
				case <-time.After(8 * time.Second):
					cancel()
					<-done
					wire.mu.Lock()
					last := wire.last[daemonproto.MethodWorkerRenew] + fmt.Sprint(wire.renewals)
					wire.mu.Unlock()
					t.Fatalf("expired provider did not stop engine; renewal RPCs=%d last=%s", wire.count(daemonproto.MethodWorkerRenew), last)
				}
				proof.mu.Lock()
				evidence := append([]execproc.ProcessEvidence(nil), proof.evidence...)
				proof.mu.Unlock()
				if len(evidence) != 1 || !evidence[0].Joined {
					t.Fatalf("lost grant left engine unjoined: %+v", evidence)
				}
				if evidence[0].DrainKnown || !strings.Contains(evidence[0].Reason, "controlled loss census unavailable") {
					t.Fatalf("census failure was hidden or treated as absence: %+v", evidence)
				}
				t.Logf("LOSS_SCOPE joined=true drain_known=false census=controlled_unavailable")
				select {
				case err := <-b.lossAck:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("native loss disposition not joined")
				}
			} else if kind == "timeout" {
				out, e = runSchedulerOwnedCLITimeout(t, runner, b, lease, cliReady)
			} else {
				out, e = runner.RunOnce(t.Context(), worker.RunInput{Lease: lease.ToTaskLease(), Authority: b, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
			}
			switch kind {
			case "session":
				t.Logf("typed session receipt kind=%s confirmed=%v", out.Terminal.Kind, out.Terminal.Confirmed)
				var handled *executor.HandledRunError
				if !errors.As(e, &handled) || !out.Terminal.Confirmed || out.Terminal.Kind != executor.TerminalReportEscalate {
					t.Fatalf("session diagnostic became generic failure: terminal=%+v error=%T %v", out.Terminal, e, e)
				}
				if sessionGate.removed == 0 || sessionGate.calls != 1 {
					t.Fatalf("did not remove the actual retained native session: %+v", sessionGate)
				}
				var payload []byte
				if e = f.store.DB().QueryRow("SELECT event_json FROM pending_escalations WHERE task_id=?", lease.TaskID).Scan(&payload); e != nil {
					t.Fatal(e)
				}
				var event executor.EscalationEvent
				if err := json.Unmarshal(payload, &event); err != nil {
					t.Fatal(err)
				}
				if event.Reason != "SESSION_RESUME_UNAVAILABLE" || event.Diagnostic == nil || event.Diagnostic.Reason != "SESSION_RESUME_UNAVAILABLE" || event.Metadata["run_id"] != lease.Run.RunID || event.Metadata["workflow_state"] != "in_progress" {
					t.Fatalf("session diagnostic lost across provider boundary: %s", payload)
				}
			case "timeout":
				if !errors.Is(e, executor.ErrExecutionTimeout) || !out.Terminal.Confirmed || out.Terminal.Kind != executor.TerminalReportFail {
					t.Fatalf("timeout became generic: %+v %T %v", out.Terminal, e, e)
				}
				var reason string
				if e = f.store.DB().QueryRow("SELECT reason FROM task_status_log WHERE task_id=? AND to_status='blocked'", lease.TaskID).Scan(&reason); e != nil {
					t.Fatal(e)
				}
				if !strings.Contains(reason, executor.ExecutionTimeoutReason) {
					t.Fatalf("typed timeout lost across provider: %q", reason)
				}
			case "audit":
				var recovery *executor.GateEvaluationRecoveryError
				if !errors.As(e, &recovery) || out.Terminal.Attempted || len(record.quests) != 1 {
					t.Fatalf("audit classification/stop lost: terminal=%+v attempts=%d error=%T %v", out.Terminal, len(record.quests), e, e)
				}
				material, readErr := os.ReadFile(auditMarker)
				if readErr != nil || string(material) != "exact retained audit material" {
					t.Fatalf("audit refusal erased native evidence: %q %v", material, readErr)
				}
				if wire.count(hostproto.MethodWorkerGateEvaluation) != 1 {
					t.Fatal("did not traverse native audit transport")
				}
			case "loss":
				var lost *executor.LeaseLostError
				if !errors.As(e, &lost) || lost.Loss.Reason != executor.LeaseLossExpired || lost.Loss.TaskID != lease.TaskID || lost.Loss.ExecutionID != lease.ExecutionID || lost.Loss.Lease != lease.Run.Lease || !errors.Is(e, executor.ErrLeaseLost) || out.Terminal.Attempted || len(record.quests) != 0 {
					t.Fatalf("loss became generic or ran engine: %+v attempts=%d %T %v", out.Terminal, len(record.quests), e, e)
				}
				if wire.count(daemonproto.MethodWorkerRenew) < 1 {
					t.Fatal("did not traverse native renewal transport")
				}
			}
			reports := wire.count(daemonproto.MethodWorkerComplete) + wire.count(daemonproto.MethodWorkerFail) + wire.count(daemonproto.MethodWorkerEscalate)
			wantReports := 0
			if kind == "session" || kind == "timeout" {
				wantReports = 1
			}
			if reports != wantReports {
				t.Fatalf("authorized terminal count=%d want=%d", reports, wantReports)
			}
			journal := admissionstore.New(filepath.Join(root, "daemon.db"))
			if count, err := journal.CountSchedulerCapacity(t.Context(), root); err != nil || count != 1 {
				t.Fatalf("typed outcome lost original capacity before reconciliation: %d %v", count, err)
			}
			if wantReports == 1 {
				cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
				cold.deps.AdmissionJournal = journal
				contract, err := cold.backend(t).SchedulerDispatchContract(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err = dispatch.NewService(cold.deps).ReconcileScheduler(t.Context(), cold.backend(t), contract); err != nil {
					t.Fatal(err)
				}
				if count, err := journal.CountSchedulerCapacity(t.Context(), root); err != nil || count != 0 {
					t.Fatalf("accepted terminal did not retire exact capacity: %d %v", count, err)
				}
			}

		})
	}
}

func fireRunningLossWatchdog(t *testing.T, lease daemonproto.WorkerLeaseResult, observed error, watchdog chan struct{}) {
	t.Helper()
	var providerLoss *executor.LeaseLostError
	if !errors.As(observed, &providerLoss) || providerLoss == nil || providerLoss.Loss.Reason != executor.LeaseLossExpired {
		t.Fatalf("expected running renewal to observe provider expiry, got %T: %v", observed, observed)
	}
	if loss := providerLoss.Loss; loss.TaskID != lease.TaskID || loss.ExecutionID != lease.ExecutionID || loss.Lease != lease.Run.Lease {
		t.Fatal("provider expiry did not match the running acquisition")
	}
	// The worker honors its own confirmed cutoff even when the provider
	// reports expiry early. Advance that clock after observing the wire reply.
	close(watchdog)
	t.Log("running renewal observed provider expiry and fired the confirmed watchdog")
}

func TestSchedulerRunningLossWiringFiresConfirmedWatchdogAfterProviderExpiry(t *testing.T) {
	watchdog := make(chan struct{})
	lease := daemonproto.WorkerLeaseResult{TaskID: "task", ExecutionID: "execution"}
	lease.Run.Lease = executor.LeaseRef{Token: "fixture", Generation: "1"}
	expired := &executor.LeaseLostError{Loss: executor.LeaseLoss{
		TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: lease.Run.Lease, Reason: executor.LeaseLossExpired,
	}}
	fireRunningLossWatchdog(t, lease, expired, watchdog)
	select {
	case <-watchdog:
	default:
		t.Fatal("matching provider expiry left the controlled local watchdog unfired")
	}
}

type schedulerCLIReady struct {
	line bytes.Buffer
	pid  chan<- int
	sent bool
}

func (r *schedulerCLIReady) Write(p []byte) (int, error) {
	if !r.sent {
		_, _ = r.line.Write(p)
		if line, _, ok := strings.Cut(r.line.String(), "\n"); ok {
			pid, err := strconv.Atoi(strings.TrimPrefix(line, "READY "))
			if err != nil || !strings.HasPrefix(line, "READY ") || pid <= 1 {
				return 0, fmt.Errorf("bad CLI readiness: %q", line)
			}
			r.sent = true
			r.pid <- pid
		}
	}
	return len(p), nil
}

func runSchedulerOwnedCLITimeout(t *testing.T, runner *worker.RunOnceExecutor, b *schedulerExecutionBridge, lease daemonproto.WorkerLeaseResult, ready <-chan int) (out worker.RunObservation, err error) {
	t.Helper()
	start := time.Now()
	ctx, cancel := context.WithCancel(t.Context())
	attempt, grace, renewal := make(chan struct{}), make(chan struct{}), make(chan struct{})
	launchArmed, graceArmed, renewalArmed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var cleanupGrace sync.Once
	ctx = restrictFixtureTimers(ctx, func(arm execproc.TimeoutArm) <-chan struct{} {
		t.Logf("CLI timer owner=%s duration=%s elapsed=%s", arm.Owner, arm.Duration, time.Since(start))
		switch {
		case arm.Owner == "launch-attempt" && arm.Duration == 250*time.Millisecond:
			close(launchArmed)
			return attempt
		case arm.Owner == "worker-renewal-tick" && arm.Duration == time.Second:
			close(renewalArmed)
			return renewal
		case arm.Owner == "term-grace" && arm.Duration == time.Second:
			close(graceArmed)
			return grace
		default:
			t.Errorf("unexpected CLI timeout arm: %+v", arm)
			return nil
		}
	}, "launch-attempt", "worker-renewal-tick", "term-grace")
	done := make(chan struct{})
	go func() {
		defer close(done)
		out, err = runner.RunOnce(ctx, worker.RunInput{Lease: lease.ToTaskLease(), Authority: b, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
	}()
	defer func() {
		cancel()
		cleanupGrace.Do(func() { close(grace) })
		<-done
	}()
	var pid int
	select {
	case pid = <-ready:
	case <-done:
		t.Fatalf("CLI returned before live readiness: %v", err)
	case <-time.After(12 * time.Second):
		t.Fatal("CLI readiness absent")
	}
	schedulerWait(t, launchArmed, "owned execution attempt")
	schedulerWait(t, renewalArmed, "one-second renewal arm")
	t.Logf("CLI PID=%d ready elapsed=%s", pid, time.Since(start))
	close(attempt)
	schedulerWait(t, graceArmed, "one-second TERM-to-KILL arm")
	if err := syscall.Kill(-pid, 0); err != nil {
		t.Fatalf("TERM grace did not preserve the original live CLI group: %v", err)
	}
	cleanupGrace.Do(func() { close(grace) })
	schedulerWait(t, done, "owned CLI group join")
	t.Logf("CLI joined elapsed=%s", time.Since(start))
	return out, err
}
