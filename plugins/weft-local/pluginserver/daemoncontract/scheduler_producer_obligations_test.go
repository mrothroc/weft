package daemoncontract_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/scheduler"

	"reflect"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/cli/workergates"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/reviewadapter"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

type producerHealthView interface{ Health() daemon.HealthStatus }

func nativeProducerHealth(t *testing.T, p *daemon.Producer) producerHealthView {
	t.Helper()
	h, ok := any(p).(producerHealthView)
	if !ok {
		t.Fatal("Service producer has no lifecycle health projection")
	}
	return h
}
func nativeProducerState(t *testing.T, h producerHealthView, state daemon.State) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for h.Health().State != state {
		select {
		case <-ctx.Done():
			t.Fatalf("producer state=%s want=%s", h.Health().State, state)
		case <-tick.C:
		}
	}
}

type nativeParkedHydration struct {
	entered, release chan struct{}
	once             sync.Once
}

func (h *nativeParkedHydration) Hydrate(ctx context.Context, _ map[string]any) (*iexecutor.Quest, error) {
	h.once.Do(func() { close(h.entered) })
	<-ctx.Done()
	<-h.release
	return nil, ctx.Err()
}

type nativeRejectingGate struct{ calls atomic.Int32 }

func (g *nativeRejectingGate) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	if len(names) != 1 || names[0] != "inspect" {
		return nil, errors.New("wrong workflow gate")
	}
	g.calls.Add(1)
	return &gate.RunResult{Accepted: false, Results: []gate.GateResult{{GateName: "inspect", Passed: false, Violations: []gate.Violation{{Type: "correctness", Severity: "error", Description: "native budget finding"}}}}}, nil
}

func TestSchedulerProducer_DaemonLifecycle(t *testing.T) {
	t.Run("health_and_refused_startup", func(t *testing.T) {
		p, b, _ := producerFixture(t)
		h := nativeProducerHealth(t, p)
		if h.Health().State != daemon.StateStarting {
			t.Fatalf("initial state=%s", h.Health().State)
		}
		b.contractErr = errors.New("provider startup refused")
		if err := p.Run(t.Context()); err == nil {
			t.Fatal("startup refusal was ignored")
		}
		if h.Health().State != daemon.StateStopped {
			t.Fatalf("refused startup state=%s", h.Health().State)
		}
	})
	t.Run("bounded_stop_joins_preparation", func(t *testing.T) {
		f := newNativeProducerFixture(t)
		f.task("owned preparation")
		parked := &nativeParkedHydration{entered: make(chan struct{}), release: make(chan struct{})}
		releaseHydration := sync.OnceFunc(func() { close(parked.release) })
		defer releaseHydration()
		f.deps.Hydration.Hydrator = parked
		cleanupEntered, cleanupExited := make(chan struct{}), make(chan struct{})
		var cleanupOnce sync.Once
		f.wire = func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
			if method == daemonproto.MethodSchedulerNack {
				cleanupOnce.Do(func() { close(cleanupEntered) })
				<-ctx.Done()
				close(cleanupExited)
				return nil, ctx.Err()
			}
			return next(ctx, method, raw)
		}
		p := f.producer(1)
		h := nativeProducerHealth(t, p)
		cancel, done := nativeRunProducer(t, p)
		nativeAwait(t, parked.entered)
		if h.Health().State != daemon.StateRunning {
			t.Fatalf("preparation state=%s", h.Health().State)
		}
		cancel()
		nativeProducerState(t, h, daemon.StateStopping)
		select {
		case err := <-done:
			t.Fatalf("Run skipped preparation join: %v", err)
		default:
		}
		releaseHydration()
		nativeAwait(t, cleanupEntered)
		nativeAwait(t, cleanupExited)
		if err := nativeAwait(t, done); err != nil {
			t.Fatal(err)
		}
		if h.Health().State != daemon.StateStopped {
			t.Fatalf("joined stop state=%s", h.Health().State)
		}
		if n := f.capacity(); n != 1 {
			t.Fatalf("unconfirmed cleanup erased reserved identity: %d", n)
		}
		slots, err := f.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), f.root)
		if err != nil || len(slots) != 1 || slots[0].Request.ReservationID == "" || slots[0].LeaseReceipt == nil {
			t.Fatalf("pending recovery identity lost: %+v %v", slots, err)
		}
	})
	t.Run("prepared_budget_report_survives_producer_stop", func(t *testing.T) {
		f := newNativeProducerFixture(t)
		id := f.task("budget escalation during shutdown")
		f.workflow()
		p := f.producer(1)
		h := nativeProducerHealth(t, p)
		reportEntered, reportRelease := make(chan struct{}), make(chan struct{})
		releaseReport := sync.OnceFunc(func() { close(reportRelease) })
		defer releaseReport()
		accepted := make(chan struct{})
		var acceptedOnce sync.Once
		var reportOnce sync.Once
		var audits, failures, completions atomic.Int32
		f.wire = func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
			if method == daemonproto.MethodWorkerEscalate {
				reportOnce.Do(func() { close(reportEntered) })
				select {
				case <-reportRelease:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			data, err := next(ctx, method, raw)
			if err == nil {
				switch method {
				case hostproto.MethodEnqueue:
					acceptedOnce.Do(func() { close(accepted) })
				case hostproto.MethodWorkerGateEvaluation:
					audits.Add(1)
				case daemonproto.MethodWorkerFail:
					failures.Add(1)
				case daemonproto.MethodWorkerComplete:
					completions.Add(1)
				}
			}
			return data, err
		}
		cancel, done := nativeRunProducer(t, p)
		nativeAwait(t, accepted)

		var attempts atomic.Int32
		var budget atomic.Int64
		gates := &nativeRejectingGate{}
		engine := nativeProducerEngine(func(_ context.Context, l executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
			attempts.Add(1)
			budget.Store(int64(l.Contract.RevisionBudget))
			return gate.StageOutput{Data: "native rejected output"}, nil
		})
		stopWorker, workerDone := f.runWorkers(t, 1, engine, gates)
		nativeAwait(t, reportEntered)
		if budget.Load() != 10 || int64(attempts.Load()) != budget.Load()+1 || audits.Load() != attempts.Load() || gates.calls.Load() != attempts.Load() {
			t.Fatalf("budget/audit sequence attempts=%d budget=%d audits=%d gates=%d", attempts.Load(), budget.Load(), audits.Load(), gates.calls.Load())
		}
		if f.count("SELECT count(*) FROM pending_escalations") != 0 {
			t.Fatal("report committed before release")
		}
		cancel()
		if err := nativeAwait(t, done); err != nil {
			t.Fatal(err)
		}
		if h.Health().State != daemon.StateStopped {
			t.Fatalf("producer did not stop independently: %s", h.Health().State)
		}
		if f.capacity() != 1 {
			t.Fatal("producer stop retired in-flight report capacity")
		}
		releaseReport()
		nativeAwait(t, f.terminals)
		stopWorker()
		if err := nativeAwait(t, workerDone); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		f.pass(1)
		if f.capacity() != 0 || failures.Load() != 0 || completions.Load() != 0 {
			t.Fatalf("wrong terminal/capacity: cap=%d fail=%d complete=%d", f.capacity(), failures.Load(), completions.Load())
		}
		if f.count("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_feedback'") != 1 || f.count("SELECT count(*) FROM tasks WHERE id=? AND status='escalated' AND COALESCE(claimed_by,'')=''", id) != 1 || f.count("SELECT count(*) FROM work_sessions WHERE status='active'") != 0 {
			t.Fatal("exact budget disposition/task/session lost")
		}
		db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "sdlc.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		}()
		var raw []byte
		if err = db.QueryRow("SELECT event_json FROM pending_escalations WHERE task_id=?", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var event executor.EscalationEvent
		if err = json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.TaskID != id || event.Reason != executor.EscalationReasonBudgetExhausted || event.RevisionCount != 10 || event.RevisionBudget != 10 || !strings.Contains(event.Question, "inspect") {
			t.Fatalf("native budget event=%+v", event)
		}
	})
}

func TestSchedulerProducer_FrontierAndRouting(t *testing.T) {
	f := newNativeProducerFixture(t)
	f.engines = []string{"haiku", "sonnet"}
	first := f.create("tasks", map[string]any{"project_id": f.project, "release_id": f.release, "name": "simple dependency", "priority": "low", "release_addition_approved_by": "fixture operator", "release_addition_reason": "seed task for active scheduler frontier"})
	dependent := f.task("dependent after completion")
	other := f.task("independent ready task")
	raw, err := json.Marshal(map[string]any{"action": "add_dep", "task_id": dependent, "depends_on_task_id": first})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.plugin.HandleRequest(t.Context(), "tasks", raw); err != nil {
		t.Fatal(err)
	}
	quest, err := f.deps.Hydration.Hydrator.Hydrate(t.Context(), map[string]any{"task_id": first})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := scheduler.NewWorkRouter(scheduler.DefaultRoutingRules()).Route(quest, []iexecutor.ExecutorInfo{{Name: "haiku", CostTier: "low", MaxConcurrent: 2}, {Name: "sonnet", CostTier: "medium", MaxConcurrent: 2}})
	if err != nil || selected != "haiku" {
		t.Fatalf("simple-task cost routing=%q %v", selected, err)
	}
	f.deps.BootConfig.DefaultExecutor = selected
	f.pass(2)
	if n := f.count("SELECT count(*) FROM task_queue WHERE task_id=?", dependent); n != 0 {
		t.Fatal("dependent was submitted before prerequisite completion")
	}
	if n := f.count("SELECT count(*) FROM task_queue WHERE json_extract(task_spec,'$.required_engine')='haiku'"); n != 2 {
		t.Fatalf("selected settings not frozen in ready runs=%d", n)
	}
	observed := make(chan string, 3)
	engine := nativeProducerEngine(func(_ context.Context, l executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
		if l.RequiredEngine != selected {
			return gate.StageOutput{}, errors.New("worker did not receive selected cost-tier engine")
		}
		var input iexecutor.Quest
		if err := json.Unmarshal(l.TaskSpec, &input); err != nil {
			return gate.StageOutput{}, err
		}
		if input.Task.ID != l.TaskID {
			return gate.StageOutput{}, errors.New("hydrated/leased task identity drift")
		}
		observed <- l.TaskID
		return gate.StageOutput{Data: "routed result"}, nil
	})
	cancel, done := f.runWorkers(t, 2, engine)
	for i := 0; i < 2; i++ {
		nativeAwait(t, f.terminals)
	}
	f.pass(2)
	if n := f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND json_extract(task_spec,'$.required_engine')='haiku'", dependent); n != 1 {
		t.Fatalf("dependency completion did not release admitted worker run=%d", n)
	}
	nativeAwait(t, f.terminals)
	cancel()
	if err := nativeAwait(t, done); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		id := nativeAwait(t, observed)
		if seen[id] {
			t.Fatalf("duplicate routing outcome %s", id)
		}
		seen[id] = true
	}
	for _, id := range []string{first, dependent, other} {
		if !seen[id] {
			t.Fatalf("ready task lost %s", id)
		}
	}
	f.pass(2)
	if f.capacity() != 0 || f.count("SELECT count(*) FROM task_queue WHERE status='completed' AND run_attempt=1") != 3 || f.count("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_feedback'") != 3 {
		t.Fatal("routed outcomes/capacity did not settle once per task")
	}
}

type nativeRegistryExecutor struct{ calls *atomic.Int32 }

func (e nativeRegistryExecutor) Execute(context.Context, string, *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	e.calls.Add(1)
	return nil, errors.New("scheduler invoked the local registry executor")
}

func TestSchedulerProducer_RegistryIndependence(t *testing.T) {
	t.Run("saturated_local_registry", func(t *testing.T) {
		f := newNativeProducerFixture(t)
		f.task("worker-owned execution with full local registry")
		var localCalls, workerCalls atomic.Int32
		registry := iexecutor.NewExecutorRegistry()
		registry.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
			return nativeRegistryExecutor{calls: &localCalls}, nil
		})
		if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "engine", Adapter: "fixture", MaxConcurrent: 1}}); err != nil {
			t.Fatal(err)
		}
		if err := registry.AcquireSlot("engine"); err != nil {
			t.Fatal(err)
		}
		defer registry.ReleaseSlot("engine")
		f.deps.Registry = registry
		if !registry.AtCapacity() {
			t.Fatal("local registry is not actually saturated")
		}
		f.pass(1)
		f.pass(1)
		if f.count("SELECT count(*) FROM task_queue WHERE status='pending'") != 1 || f.capacity() != 1 {
			t.Fatal("local registry pressure prevented Service acceptance")
		}
		engine := nativeProducerEngine(func(_ context.Context, l executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
			if l.RequiredEngine != "engine" {
				return gate.StageOutput{}, errors.New("selected executor did not reach worker")
			}
			workerCalls.Add(1)
			return gate.StageOutput{Data: "worker-owned result"}, nil
		})
		cancel, done := f.runWorkers(t, 1, engine)
		nativeAwait(t, f.terminals)
		cancel()
		if err := nativeAwait(t, done); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		f.pass(1)
		info := registry.List()
		if len(info) != 1 || info[0].ActiveSessions != 1 || !registry.AtCapacity() || localCalls.Load() != 0 || workerCalls.Load() != 1 {
			t.Fatalf("registry/worker accounting crossed: info=%+v local=%d worker=%d", info, localCalls.Load(), workerCalls.Load())
		}
		if f.capacity() != 0 || f.count("SELECT count(*) FROM task_queue WHERE status='completed' AND run_attempt=1") != 1 {
			t.Fatal("worker-owned completion did not settle")
		}
	})
	for _, kind := range []string{"missing_engine", "missing_adapter", "unknown_adapter", "malformed_settings", "nonpositive_timeout"} {
		t.Run(kind, func(t *testing.T) {
			f := newNativeProducerFixture(t)
			f.task("refuse invalid selected settings")
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			valid := fmt.Sprintf("max_concurrent: 1\ndefault_executor: engine\nexecution_timeout: 30s\nexecutors:\n - name: engine\n   adapter: codex\n   max_concurrent: 1\n   binary_path: %q\n", binary)
			path := filepath.Join(f.root, ".weft", "daemon.yaml")
			if err = os.WriteFile(path, []byte(valid), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = daemon.LoadConfig(f.root); err != nil {
				t.Fatalf("valid settings control: %v", err)
			}
			bad := valid
			switch kind {
			case "missing_engine":
				bad = strings.Replace(bad, "name: engine", "name: ''", 1)
			case "missing_adapter":
				bad = strings.Replace(bad, "adapter: codex", "adapter: ''", 1)
			case "unknown_adapter":
				bad = strings.Replace(bad, "adapter: codex", "adapter: not-a-registered-engine", 1)
			case "malformed_settings":
				bad += "   options: []\n"
			case "nonpositive_timeout":
				bad = strings.Replace(bad, "execution_timeout: 30s", "execution_timeout: 0s", 1)
			}
			if err = os.WriteFile(path, []byte(bad), 0600); err != nil {
				t.Fatal(err)
			}
			f.deps.ConfigSource = func() (dispatch.ConfigSnapshot, error) {
				cfg, e := daemon.LoadConfig(f.root)
				if e == nil {
					e = cfg.Validate()
				}
				if e != nil {
					return dispatch.ConfigSnapshot{}, e
				}
				return dispatch.ConfigSnapshot{DefaultExecutor: cfg.DefaultExecutor, ExecutionTimeout: cfg.ExecutionTimeout}, nil
			}
			if err = f.producer(1).Pass(t.Context()); err == nil {
				t.Fatalf("%s was accepted", kind)
			}
			if f.count("SELECT count(*) FROM task_queue") != 0 || f.count("SELECT count(*) FROM work_sessions") != 0 || f.capacity() != 0 {
				t.Fatalf("%s published or retained known-unsent work", kind)
			}
		})
	}
}

type nativeRetryGate struct{ calls atomic.Int32 }

func (g *nativeRetryGate) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	if len(names) != 1 || names[0] != "inspect" {
		return nil, errors.New("wrong gate in retry authority fixture")
	}
	n := g.calls.Add(1)
	r := &gate.RunResult{Accepted: true}
	result := gate.GateResult{GateName: "inspect", Passed: n > 1}
	if n == 1 {
		result.Violations = []gate.Violation{{Type: "correctness", Severity: "error", Description: "retry under same acquisition"}}
	}
	r.Merge(result)
	return r, nil
}

func TestSchedulerProducer_SelectionAuthority(t *testing.T) {
	for _, loss := range []bool{false, true} {
		mode := "renewed_retries_then_unknown_delivery"
		if loss {
			mode = "renewal_loss_stops_engine"
		}
		t.Run(mode, func(t *testing.T) {
			f := newNativeProducerFixture(t)
			id := f.task("captured acquisition authority")
			if loss {
				f.deps.BootConfig.ExecutionTimeout = 2 * time.Minute
			}
			if !loss {
				f.workflow()
			}
			var unknown atomic.Bool
			var sourceAfterTransfer, sourceRenewals, failures, completions atomic.Int32
			f.wire = func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
				if method == daemonproto.MethodSchedulerExtend && sourceAfterTransfer.Load() != 0 {
					sourceRenewals.Add(1)
				}
				data, err := next(ctx, method, raw)
				if err == nil {
					switch method {
					case daemonproto.MethodWorkerComplete:
						completions.Add(1)
						if !loss {
							unknown.Store(true)
							return nil, context.DeadlineExceeded
						}
					case daemonproto.MethodWorkerFail:
						failures.Add(1)
					}
				}
				return data, err
			}
			f.pass(1)
			sourceAfterTransfer.Store(1)
			slots, err := f.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), f.root)
			if err != nil || len(slots) != 1 || slots[0].LeaseReceipt == nil {
				t.Fatalf("missing captured source %+v %v", slots, err)
			}
			original := slots[0]
			b, lease, authority := f.clockedLease(t, &unknown)
			ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
			source := original.LeaseReceipt.Grant.Acquisition
			if ref.Token == source.Lease.Token || lease.Run.RunID != original.RunID {
				t.Fatal("selection authority substituted for worker grant")
			}
			entered, proceed, engineExited := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var once sync.Once
			var attempts atomic.Int32
			var mu sync.Mutex
			var captures []executor.TaskLease
			engine := nativeProducerEngine(func(ctx context.Context, l executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
				n := attempts.Add(1)
				mu.Lock()
				captures = append(captures, l)
				mu.Unlock()
				if n == 1 {
					once.Do(func() { close(entered) })
					select {
					case <-proceed:
					case <-ctx.Done():
						close(engineExited)
						return gate.StageOutput{}, ctx.Err()
					}
				}
				return gate.StageOutput{Data: "same-run retry output"}, nil
			})
			var gates executor.GateRunnerIface
			if !loss {
				gates = &nativeRetryGate{}
			}
			cancel, done := f.runOnce(t, b, lease, authority, engine, gates)
			defer cancel()
			release := sync.OnceFunc(func() { close(proceed) })
			defer release()
			nativeAwait(t, entered)
			initial := nativeAwait(t, authority.acks)
			for step := 0; step < 2; step++ {
				next := authority.now.Add(int64(4 * time.Minute))
				for ack := nativeAwait(t, authority.acks); ack.ServerTime.UnixNano() < next; ack = nativeAwait(t, authority.acks) {
				}
			}
			if time.Unix(0, authority.now.Load()).Before(initial.ExpiresAt) {
				t.Fatal("clock did not cross the original worker window")
			}

			f.pass(1)

			live, err := f.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), f.root)
			if err != nil || len(live) != 1 || live[0].RunID != original.RunID || live[0].ProviderAdmissionKey != original.ProviderAdmissionKey || live[0].LeaseReceipt.Grant.Acquisition != source || f.count("SELECT count(*) FROM task_queue") != 1 {
				t.Fatalf("live renewed run reaped/redispatched: %+v %v", live, err)
			}
			if loss {
				handled, e := dispatch.NewService(f.deps).CancelSchedulerTask(t.Context(), id)
				if e != nil || !handled {
					t.Fatalf("exact current occurrence cancellation: handled=%v error=%v", handled, e)
				}
				refused := nativeAwait(t, authority.refused)
				var refusal *executor.LeaseLostError
				if !errors.As(refused, &refusal) || refusal.Loss.Lease != ref || refusal.Loss.Reason == executor.LeaseLossExpired {
					t.Fatalf("refusal did not carry authoritative revocation: %v", refused)
				}

				nativeAwait(t, engineExited)

				out := nativeAwait(t, done)
				var lost *executor.LeaseLostError
				if !errors.As(out.err, &lost) || lost.Loss.Lease != ref {
					t.Fatalf("renewal loss not retained: %+v %v", out.observation, out.err)
				}
				if failures.Load() != 0 || completions.Load() != 0 || attempts.Load() != 1 {
					t.Fatalf("loss submitted fallback: fail=%d complete=%d attempts=%d", failures.Load(), completions.Load(), attempts.Load())
				}
				if err = f.producer(1).Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				if f.count("SELECT count(*) FROM task_queue WHERE run_id=? AND admission_key=?", original.RunID, original.ProviderAdmissionKey) != 1 || f.capacity() != 0 {
					t.Fatal("accepted revocation replaced admitted identity or did not retire exact quota")
				}
			} else {
				release()
				out := nativeAwait(t, done)
				var refused *executor.TerminalReportError
				if !errors.As(out.err, &refused) || refused.Report != executor.TerminalReportComplete || out.observation.Terminal.Confirmed || !out.observation.Terminal.Attempted {
					t.Fatalf("unknown delivery lost typed disposition: %+v %v", out.observation, out.err)
				}
				mu.Lock()
				if len(captures) != 2 {
					t.Errorf("retries=%d want2", len(captures))
				}
				for _, l := range captures {
					if !l.Run.Equal(lease.Run) || l.ExecutionID != lease.ExecutionID || l.LeaseToken != ref.Token || l.LeaseGeneration != ref.Generation {
						t.Errorf("retry changed acquisition: %+v", l)
					}
				}
				mu.Unlock()
				if authority.inflight.Load() != 0 || authority.late.Load() != 0 || authority.declines.Load() != 0 || sourceRenewals.Load() != 0 || failures.Load() != 0 || completions.Load() != 1 {
					t.Fatalf("unknown terminal/source authority revived: in-flight=%d late=%d decline=%d source=%d fail=%d complete=%d", authority.inflight.Load(), authority.late.Load(), authority.declines.Load(), sourceRenewals.Load(), failures.Load(), completions.Load())
				}
				f.pass(1)
				if f.capacity() != 0 || f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND admission_key=? AND status='completed'", id, original.RunID, original.ProviderAdmissionKey) != 1 {
					t.Fatal("committed unknown report lost same-key terminal reconciliation")
				}
			}
		})
	}
}

func TestSchedulerProducer_WorkerEngineContract(t *testing.T) {
	for _, kind := range []string{"startup_failure", "failed_event", "eof_without_terminal"} {
		t.Run(kind, func(t *testing.T) {
			f := newNativeProducerFixture(t)
			id := f.task("engine failure subject")
			f.workflow()
			f.pass(1)
			initial, err := f.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), f.root)
			if err != nil || len(initial) != 1 {
				t.Fatalf("subject admission missing: %v", err)
			}
			owned, err := f.deps.AdmissionJournal.SchedulerAdmission(t.Context(), initial[0])
			if err != nil || owned.SessionRef == "" {
				t.Fatalf("subject session missing: %v", err)
			}
			b, lease, authority := f.clockedLease(t, nil)
			if lease.TaskID != id {
				t.Fatalf("wrong task leased %s", lease.TaskID)
			}
			control := f.task("independent session control")
			f.pass(2)
			var opened, failed, completed, escalated atomic.Int32
			var mu sync.Mutex
			var reason string
			f.wire = func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
				data, e := next(ctx, method, raw)
				if e == nil {
					switch method {
					case daemonproto.MethodWorkerFail:
						var p daemonproto.WorkerFailParams
						if e = json.Unmarshal(raw, &p); e != nil {
							return nil, e
						}
						failed.Add(1)
						mu.Lock()
						reason = p.Reason
						mu.Unlock()
					case daemonproto.MethodWorkerComplete:
						completed.Add(1)
					case daemonproto.MethodWorkerEscalate:
						escalated.Add(1)
					}
				}
				return data, e
			}
			input := nativeEventExecutor(func(_ context.Context, root string, q *iexecutor.Quest) (<-chan iexecutor.Event, error) {
				opened.Add(1)
				if root != f.root || q.Task.ID != id {
					return nil, errors.New("wrong native engine task/workspace")
				}
				if kind == "startup_failure" {
					return nil, errors.New("owned engine startup refused")
				}
				ch := make(chan iexecutor.Event, 1)
				if kind == "failed_event" {
					ch <- iexecutor.FailedEvent{Action: iexecutor.ActionFailed, TaskID: id, Reason: "owned engine failed"}
				}
				close(ch)
				return ch, nil
			})
			gates := &nativeRetryGate{}
			_, done := f.runOnce(t, b, lease, authority, nativeEventRuntime(t, input), gates)
			out := nativeAwait(t, done)
			var handled *executor.HandledRunError
			if !errors.As(out.err, &handled) || out.observation.Terminal.Kind != executor.TerminalReportFail || !out.observation.Terminal.Confirmed {
				t.Fatalf("engine failure not accepted once: %+v %v", out.observation, out.err)
			}
			mu.Lock()
			reported := reason
			mu.Unlock()
			want := "owned engine failed"
			if kind == "startup_failure" {
				want = "owned engine startup refused"
			}
			if kind == "eof_without_terminal" {
				want = "no completion event received"
			}
			if !strings.Contains(reported, want) || opened.Load() != 1 || failed.Load() != 1 || completed.Load() != 0 || escalated.Load() != 0 || gates.calls.Load() != 0 {
				t.Fatalf("wrong engine outcome kind=%s reason=%q opened=%d fail=%d complete=%d escalate=%d gates=%d", kind, reported, opened.Load(), failed.Load(), completed.Load(), escalated.Load(), gates.calls.Load())
			}
			if f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND status='failed' AND run_attempt=1", id) != 1 || f.count("SELECT count(*) FROM work_sessions WHERE id=? AND status='active'", owned.SessionRef) != 0 || f.count("SELECT count(*) FROM work_sessions WHERE task_id=? AND status='active'", control) != 1 || f.count("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_feedback'", lease.Run.RunID) != 1 {
				t.Fatal("failure lost exact task/feedback or closed another session")
			}
			f.reconcile()
			if f.capacity() != 1 {
				t.Fatalf("failure did not retire only its own capacity: %d", f.capacity())
			}
		})
	}
}

type nativeLocalGateRunner struct {
	run func(context.Context, string, gate.StageOutput) (*gate.GateResult, error)
}

func nativeLocalGate(fn func(context.Context, string, gate.StageOutput) (*gate.GateResult, error)) *nativeLocalGateRunner {
	return &nativeLocalGateRunner{run: fn}
}
func (g *nativeLocalGateRunner) RunLocal(ctx context.Context, name string, out gate.StageOutput) (*gate.GateResult, error) {
	return g.run(ctx, name, out)
}

func TestSchedulerProducer_WorkerGateContract(t *testing.T) {
	t.Run("ordered_passing_and_empty_rosters", func(t *testing.T) {
		adapter := workergates.NewPluginGateRunnerAdapter(nil)
		var order []string
		for _, name := range []string{"first", "second"} {
			adapter.RegisterLocalGate(name, nativeLocalGate(func(_ context.Context, actual string, _ gate.StageOutput) (*gate.GateResult, error) {
				order = append(order, actual)
				return &gate.GateResult{GateName: actual, Passed: true}, nil
			}))
		}
		out, err := adapter.RunGates(t.Context(), []string{"second", "first"}, gate.StageOutput{Data: map[string]any{}})
		if err != nil || !out.Accepted || len(out.Results) != 2 || out.Results[0].GateName != "second" || out.Results[1].GateName != "first" || len(out.Violations) != 0 || !reflect.DeepEqual(order, []string{"second", "first"}) {
			t.Fatalf("ordered gate result=%+v order=%v %v", out, order, err)
		}
		order = nil
		out, err = adapter.RunGates(t.Context(), nil, gate.StageOutput{Data: map[string]any{}})
		if err != nil || !out.Accepted || len(out.Results) != 0 || len(order) != 0 {
			t.Fatalf("empty roster invented verdict/call: %+v %v %v", out, order, err)
		}
	})
	t.Run("cancellation_between_successful_gates", func(t *testing.T) {
		adapter := workergates.NewPluginGateRunnerAdapter(nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		calls := 0
		adapter.RegisterLocalGate("first", nativeLocalGate(func(context.Context, string, gate.StageOutput) (*gate.GateResult, error) {
			cancel()
			return &gate.GateResult{GateName: "first", Passed: true}, nil
		}))
		adapter.RegisterLocalGate("second", nativeLocalGate(func(context.Context, string, gate.StageOutput) (*gate.GateResult, error) {
			calls++
			return &gate.GateResult{GateName: "second", Passed: true}, nil
		}))
		_, err := adapter.RunGates(ctx, []string{"first", "second"}, gate.StageOutput{Data: map[string]any{}})
		if !errors.Is(err, context.Canceled) || calls != 0 {
			t.Fatalf("cancellation did not stop next gate: calls=%d err=%v", calls, err)
		}
	})
	t.Run("finding_policy_sidecar", func(t *testing.T) {
		raw := json.RawMessage(`{"disposition":"NEEDS_REVISION","findings":[{"severity":"HIGH","category":"security","message":"sql injection","recommendation":"bind","action_class":"AUTO_FIX"},{"severity":"CRITICAL","category":"architecture","message":"choose cache","recommendation":"decide","action_class":"HUMAN_DECISION"},{"severity":"MEDIUM","category":"style","message":"long line","recommendation":"split","action_class":"ESCALATE"},{"severity":"LOW","category":"docs","message":"comment","recommendation":"document"}]}`)
		gr, _, err := reviewadapter.GateResultFromCoreResult("rich", &coreresult.Result{GateName: "rich", Details: raw})
		if err != nil {
			t.Fatal(err)
		}
		wantClass := []string{"AUTO_FIX", "HUMAN_DECISION", "ESCALATE", ""}
		wantType := []string{"security", "architecture", "style", "docs"}
		if len(gr.Violations) != 4 || len(gr.Annotations) != 4 {
			t.Errorf("plugin decoder lost parallel policy sidecar: violations=%d annotations=%d", len(gr.Violations), len(gr.Annotations))
		}
		for i, class := range wantClass {
			if i >= len(gr.Violations) {
				continue
			}
			if gr.Violations[i].Type != wantType[i] || workflow.PolicyAt(gr.Annotations, i).ActionClass != class {
				t.Errorf("finding %d type=%q policy=%q", i, gr.Violations[i].Type, workflow.PolicyAt(gr.Annotations, i).ActionClass)
			}
		}
		adapter := workergates.NewPluginGateRunnerAdapter(nil)
		adapter.RegisterLocalGate("rich", nativeLocalGate(func(context.Context, string, gate.StageOutput) (*gate.GateResult, error) { return &gr, nil }))
		out, err := adapter.RunGates(t.Context(), []string{"rich"}, gate.StageOutput{Data: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Annotations) != 4 || len(out.Violations) != 4 {
			t.Fatalf("worker adapter lost parallel policy sidecar: violations=%d annotations=%d", len(out.Violations), len(out.Annotations))
		}
		for i, class := range wantClass {
			if workflow.PolicyAt(out.Annotations, i).ActionClass != class || out.Violations[i].Type != wantType[i] {
				t.Errorf("aggregate finding %d changed type/policy", i)
			}
		}
	})
	for _, kind := range []string{"passing", "ordinary_error", "unavailable", "human_policy", "empty"} {
		t.Run("native_"+kind, func(t *testing.T) {
			f := newNativeProducerFixture(t)
			id := f.task("native gate disposition")
			if kind != "empty" {
				f.workflow()
			}
			f.pass(1)
			var attempts, audits, failures, completed, escalated atomic.Int32
			var mu sync.Mutex
			var records []executor.GateEvaluationRecord
			var order []string
			f.wire = func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
				data, err := next(ctx, method, raw)
				if err == nil {
					mu.Lock()
					defer mu.Unlock()
					switch method {
					case hostproto.MethodWorkerGateEvaluation:
						var p hostproto.WorkerGateEvaluationParams
						if err = json.Unmarshal(raw, &p); err != nil {
							return nil, err
						}
						records = append(records, p.Record)
						order = append(order, "audit:"+p.Record.Outcome)
						audits.Add(1)
					case daemonproto.MethodWorkerFail:
						failures.Add(1)
						order = append(order, "fail")
					case daemonproto.MethodWorkerComplete:
						completed.Add(1)
						order = append(order, "complete")
					case daemonproto.MethodWorkerEscalate:
						escalated.Add(1)
						order = append(order, "escalate")
					}
				}
				return data, err
			}
			adapter := workergates.NewPluginGateRunnerAdapter(nil)
			var gateCalls atomic.Int32
			adapter.RegisterLocalGate("inspect", nativeLocalGate(func(context.Context, string, gate.StageOutput) (*gate.GateResult, error) {
				gateCalls.Add(1)
				switch kind {
				case "ordinary_error":
					return nil, errors.New("owned ordinary gate failure")
				case "unavailable":
					return nil, &gate.EvaluationError{Reason: "transport_failure", Class: gate.UnavailabilityUnavailable, Err: errors.New("owned provider offline")}
				case "human_policy":
					returnGate, _, err := reviewadapter.GateResultFromCoreResult("inspect", &coreresult.Result{Details: json.RawMessage(`{"disposition":"NEEDS_REVISION","findings":[{"severity":"HIGH","category":"security","message":"choose the security policy","recommendation":"decide","action_class":"HUMAN_DECISION"}]}`)})
					return &returnGate, err
				}
				return &gate.GateResult{GateName: "inspect", Passed: true}, nil
			}))
			engine := nativeProducerEngine(func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
				attempts.Add(1)
				if kind == "passing" {
					if err := requireRunEntryEvidence(t.Context(), f.plugin, id, f.release); err != nil {
						return gate.StageOutput{}, err
					}
				}
				return gate.StageOutput{Data: "gate input"}, nil
			})
			b, lease, authority := f.clockedLease(t, nil)
			_, done := f.runOnce(t, b, lease, authority, engine, adapter, &workflow.Provider{})
			out := nativeAwait(t, done)
			if !out.observation.Terminal.Confirmed {
				t.Log(dumpDispatchEvidence(t.Context(), f.plugin, id))
				t.Fatalf("gate disposition not accepted: %+v %v", out.observation, out.err)
			}
			mu.Lock()
			gotRecords := append([]executor.GateEvaluationRecord(nil), records...)
			gotOrder := append([]string(nil), order...)
			mu.Unlock()
			switch kind {
			case "passing", "empty":
				if out.err != nil || completed.Load() != 1 || failures.Load() != 0 || escalated.Load() != 0 || attempts.Load() != 1 {
					t.Fatalf("positive gate disposition=%+v err=%v order=%v", out.observation, out.err, gotOrder)
				}
				if kind == "empty" {
					if audits.Load() != 0 || gateCalls.Load() != 0 {
						t.Fatal("empty roster invented gate/audit")
					}
				} else if audits.Load() != 1 || gotRecords[0].Outcome != "passed" || !reflect.DeepEqual(gotOrder, []string{"audit:passed", "complete"}) {
					t.Fatalf("passing audit order=%v records=%+v", gotOrder, gotRecords)
				}
			case "ordinary_error":
				if failures.Load() != 1 || completed.Load() != 0 || escalated.Load() != 0 || audits.Load() != 1 || gotRecords[0].Outcome != "error" || gotRecords[0].PolicyAction != "none" || !strings.Contains(gotRecords[0].Diagnostic, "owned ordinary gate failure") || !reflect.DeepEqual(gotOrder, []string{"audit:error", "fail"}) {
					t.Fatalf("ordinary gate error lost audit/cause: %+v %v", gotRecords, gotOrder)
				}
			case "unavailable":
				if escalated.Load() != 1 || failures.Load() != 0 || completed.Load() != 0 || audits.Load() != 1 || gotRecords[0].Outcome != "unavailable" || gotRecords[0].UnavailabilityClass != gate.UnavailabilityUnavailable || gotRecords[0].UnavailableReason != "transport_failure" || gotRecords[0].PolicyAction != "escalate" || !reflect.DeepEqual(gotOrder, []string{"audit:unavailable", "escalate"}) {
					t.Fatalf("unavailable policy/audit lost: %+v %v", gotRecords, gotOrder)
				}
			case "human_policy":
				if attempts.Load() != 1 || gateCalls.Load() != 1 || escalated.Load() != 1 || completed.Load() != 0 || failures.Load() != 0 || !reflect.DeepEqual(gotOrder, []string{"audit:rejected", "escalate"}) {
					t.Fatalf("human policy became auto-fix/budget: attempts=%d gates=%d order=%v", attempts.Load(), gateCalls.Load(), gotOrder)
				}
			}
			for _, r := range gotRecords {
				if r.TaskID != id || r.GateName != "inspect" || r.Attempt < 1 {
					t.Fatalf("gate audit identity lost: %+v", r)
				}
			}
			f.reconcile()
			if f.capacity() != 0 {
				t.Fatal("accepted gate outcome did not retire capacity")
			}
		})
	}
}

func TestSchedulerProducer_WorkerOutcomeContract(t *testing.T) {
	nativeOutcomePrecedence(t)
	for _, kind := range []string{"complete", "revision_complete", "budget", "ack", "provision", "engine", "timeout", "gate_error", "unavailable", "audit_refused", "audit_missing", "refused_complete", "refused_fail", "refused_escalate", "refused_timeout", "engine_escalate", "eof", "cancel"} {
		t.Run(kind, func(t *testing.T) { nativeOutcomeCase(t, kind) })
	}
}

func TestSchedulerProducer_WorkerProgressAndSessions(t *testing.T) {
	f := newNativeProducerFixture(t)
	ids := []string{f.task("interleaved first"), f.task("interleaved second"), f.task("interleaved third")}
	f.workflow()
	f.pass(3)
	slots, e := f.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), f.root)
	if e != nil || len(slots) != 3 {
		t.Fatalf("three admissions: %+v %v", slots, e)
	}
	sessions := map[string]string{}
	runs := map[string]string{}
	for _, slot := range slots {
		row, e := f.deps.AdmissionJournal.SchedulerAdmission(t.Context(), slot)
		if e != nil || row.SessionRef == "" {
			t.Fatalf("session not durable: %+v %v", row, e)
		}
		sessions[slot.LeaseReceipt.Grant.Item.Key] = row.SessionRef
		runs[slot.LeaseReceipt.Grant.Item.Key] = row.Run.RunID
	}
	byRun := map[string]string{}
	for id, run := range runs {
		byRun[run] = id
	}
	var mu sync.Mutex
	progress := map[string][]hostproto.WorkerProgressParams{}
	completed := map[string]daemonproto.WorkerCompleteParams{}
	f.wire = func(ctx context.Context, m string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		data, e := next(ctx, m, raw)
		if e != nil {
			return nil, e
		}
		mu.Lock()
		defer mu.Unlock()
		switch m {
		case hostproto.MethodWorkerProgress:
			var p hostproto.WorkerProgressParams
			if e = json.Unmarshal(raw, &p); e != nil {
				return nil, e
			}
			if p.Run == nil {
				return nil, errors.New("progress lost run identity")
			}
			progress[byRun[p.Run.RunID]] = append(progress[byRun[p.Run.RunID]], p)
		case daemonproto.MethodWorkerComplete:
			var p daemonproto.WorkerCompleteParams
			if e = json.Unmarshal(raw, &p); e != nil {
				return nil, e
			}
			if p.Run == nil {
				return nil, errors.New("completion lost run identity")
			}
			if _, ok := completed[byRun[p.Run.RunID]]; ok {
				return nil, errors.New("duplicate authorized completion")
			}
			completed[byRun[p.Run.RunID]] = p
		}
		return data, nil
	}
	entered := make(chan executor.TaskLease, 3)
	release := map[string]chan struct{}{}
	for _, id := range ids {
		release[id] = make(chan struct{})
	}
	var releaseAll sync.Once
	defer func() {
		releaseAll.Do(func() {
			for _, ch := range release {
				select {
				case <-ch:
				default:
					close(ch)
				}
			}
		})
	}()
	engine := nativeProducerEngine(func(ctx context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
		entered <- l
		select {
		case <-release[l.TaskID]:
			return gate.StageOutput{Data: "owned output " + l.TaskID}, nil
		case <-ctx.Done():
			return gate.StageOutput{}, ctx.Err()
		}
	})
	g := nativeOutcomeGate(func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		return &gate.RunResult{Accepted: true, Results: []gate.GateResult{{GateName: "inspect", Passed: true}}}, nil
	})
	cancel, done := f.runWorkers(t, 3, engine, g)
	leases := map[string]executor.TaskLease{}
	for range ids {
		l := nativeAwait(t, entered)
		if _, ok := leases[l.TaskID]; ok {
			t.Fatalf("task repeated at engine barrier %s", l.TaskID)
		}
		leases[l.TaskID] = l
	}
	for _, id := range ids {
		l, ok := leases[id]
		if !ok || l.Run.RunID != runs[id] || l.RequiredEngine != "engine" {
			t.Fatalf("selected executor/run lost: %+v expected-run=%s", l, runs[id])
		}
		var spec struct {
			Context struct {
				Extra map[string]any `json:"extra"`
			} `json:"context"`
		}
		if e = json.Unmarshal(l.TaskSpec, &spec); e != nil || spec.Context.Extra["work_session_id"] != sessions[id] {
			t.Fatalf("hydrated session not correlated: %+v %v", spec, e)
		}
		if f.count("SELECT count(*) FROM work_sessions WHERE id=? AND task_id=? AND repo_root=? AND status='active' AND agent_id=?", sessions[id], id, f.root, dispatch.WorkSessionAgentEnqueue) != 1 || f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND json_extract(task_spec,'$.required_engine')='engine' AND status='leased'", id, runs[id]) != 1 {
			t.Fatalf("running session/task/executor projection lost for %s", id)
		}
		mu.Lock()
		p := append([]hostproto.WorkerProgressParams(nil), progress[id]...)
		mu.Unlock()
		if len(p) == 0 {
			t.Fatalf("no acknowledged workflow state-progress before engine entry for %s", id)
		}
		for _, v := range p {
			if v.Run == nil || !v.Run.Equal(l.Run) || v.Lease == nil || v.Lease.Token != l.LeaseToken || v.Lease.Generation != l.LeaseGeneration || v.ExecutionID != l.ExecutionID {
				t.Fatalf("progress crossed acquisitions: %+v lease=%+v", v, l)
			}
		}
	}
	// Interleave terminal actions in a different order from task creation; every
	// success is acknowledged before permitting the next engine to finish.
	for _, id := range []string{ids[2], ids[0], ids[1]} {
		close(release[id])
		nativeAwait(t, f.terminals)
		mu.Lock()
		v, ok := completed[id]
		mu.Unlock()
		if !ok || v.Run == nil || !v.Run.Equal(leases[id].Run) || v.ExecutionID != leases[id].ExecutionID || !v.Result.Success {
			t.Fatalf("fan-in lost completion for %s: %+v", id, v)
		}
		if f.count("SELECT count(*) FROM work_sessions WHERE id=? AND task_id=? AND status!='active'", sessions[id], id) != 1 {
			t.Fatalf("terminal did not close its own session %s", id)
		}
	}
	cancel()
	if e = nativeAwait(t, done); e != nil && !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	f.reconcile()
	if f.capacity() != 0 || f.count("SELECT count(*) FROM task_queue WHERE status='completed' AND run_attempt=1") != 3 || f.count("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_feedback'") != 3 {
		t.Fatal("progress/terminal fan-in did not settle three distinct runs exactly once")
	}
}
