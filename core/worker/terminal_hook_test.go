package worker

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type terminalLeaser func(context.Context) (*executor.TaskLease, error)

func (f terminalLeaser) LeaseTask(ctx context.Context) (*executor.TaskLease, error) { return f(ctx) }

type orderedReportStore struct{ *resumeMockCheckpointStore }

func (s *orderedReportStore) ListCheckpoints(ctx context.Context) ([]executor.GateCheckpoint, error) {
	rows, err := s.resumeMockCheckpointStore.ListCheckpoints(ctx)
	sort.Slice(rows, func(i, j int) bool { return rows[i].TaskID < rows[j].TaskID })
	return rows, err
}
func workerRefusals(t *testing.T) int64 {
	t.Helper()
	raw, err := json.Marshal(GlobalWorkerMetrics.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]int64
	if err = json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result["terminal_report_refused_total"]
}

func TestTerminalWorkerHookPolicy(t *testing.T) {
	for _, startup := range []string{"runtime", "workflow", "factory", "resume", "prune"} {
		t.Run(startup, func(t *testing.T) {
			for _, policy := range []string{"none", "continue", "stop"} {
				t.Run(policy, func(t *testing.T) {
					for _, withStore := range []bool{true, false} {
						if !withStore && (startup == "resume" || startup == "prune") {
							continue
						}
						storeName := "store"
						if !withStore {
							storeName = "no_store"
						}
						t.Run(storeName, func(t *testing.T) {
							ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
							defer cancel()
							logs := terminalLogs(t)
							refusal := errors.New("report not confirmed")
							stop := errors.New("embedder stop")
							store := &orderedReportStore{newResumeMockCheckpointStore()}
							root := t.TempDir()
							leaseA := terminalLease()
							leaseB := terminalLease()
							leaseB.TaskID = "task-b"
							leaseB.LeaseToken = "token-b"
							leaseB.Run = fixtureRun("token-b", leaseB.LeaseGeneration)
							if startup != "workflow" {
								leaseA.Workflow = nil
								leaseB.Workflow = nil
							}
							var completedB atomic.Bool
							var callbackCalls atomic.Int64
							var polls atomic.Int64
							backend := &reportBackend{report: func(kind, token string) error {
								if token == "token-a" {
									return refusal
								}
								if token == "token-b" {
									completedB.Store(true)
									if startup != "resume" && startup != "prune" {
										cancel()
									}
								}
								if token == "token-c" {
									cancel()
								}
								return nil
							}}
							leaser := terminalLeaser(func(pollCtx context.Context) (*executor.TaskLease, error) {
								n := polls.Add(1)
								if startup == "resume" || startup == "prune" {
									if n == 1 {
										c := *leaseB
										c.TaskID = "task-c"
										c.LeaseToken = "token-c"
										c.Run = fixtureRun("token-c", c.LeaseGeneration)
										return &c, nil
									}
								} else {
									if n == 1 {
										return leaseA, nil
									}
									if n == 2 {
										return leaseB, nil
									}
								}
								<-pollCtx.Done()
								return nil, pollCtx.Err()
							})
							factory := func(string) (executor.RuntimeEngine, error) {
								if startup == "factory" {
									return nil, errors.New("factory failed")
								}
								return &workerStubEngine{}, nil
							}
							w := newTestWorkerLoop(leaser, backend, nil, factory, &wfMockProvisioner{rootDir: root}, workerAcceptingGateRunner{}, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
							if withStore {
								w.SetCheckpointStore(store)
								w.leaser.(*fixtureRenewalLeaser).resolver = store
							}
							if startup == "resume" || startup == "prune" {
								a := terminalCheckpoint("task-a", "token-a", root)
								a.PassedGates = []gate.GateResult{{GateName: "inspect", Passed: true}}
								if startup == "prune" {
									a.ExpiresAt = time.Now().Add(-time.Second)
								}
								store.add(a)
								b := terminalCheckpoint("task-b", "token-b", root)
								b.PassedGates = a.PassedGates
								store.add(b)
							}
							if policy != "none" {
								w.SetTerminalReportRefusedHook(func(id string, r executor.TerminalReportError) error {
									callbackCalls.Add(1)
									kind := executor.TerminalReportComplete
									if startup == "factory" {
										kind = executor.TerminalReportFail
									}
									if startup == "prune" {
										kind = executor.TerminalReportEscalate
									}
									if id != "task-a" || r.Report != kind || !errors.Is(r.Err, refusal) {
										t.Errorf("hook arguments: id=%s refusal=%+v", id, r)
									}
									r.Report = executor.TerminalReportFail
									if policy == "stop" {
										return stop
									}
									return nil
								})
							}
							before := workerRefusals(t)
							prunes := checkpointCounts(t)
							err := w.Run(ctx)
							if policy == "stop" {
								if err != stop {
									t.Errorf("Run=%v want exact hook error", err)
								}
								if completedB.Load() {
									t.Error("stop hook permitted next task")
								}
							} else {
								if err != nil {
									t.Error(err)
								}
								if !completedB.Load() {
									t.Error("default/nil hook failed to process next task")
								}
								if (startup == "resume" || startup == "prune") && polls.Load() == 0 {
									t.Error("startup did not proceed to polling")
								}
							}
							if delta := workerRefusals(t) - before; delta != 1 {
								t.Errorf("refusal counter delta=%d want 1", delta)
							}
							wantCallbacks := int64(1)
							if policy == "none" {
								wantCallbacks = 0
							}
							if callbackCalls.Load() != wantCallbacks {
								t.Errorf("callback calls=%d want %d", callbackCalls.Load(), wantCallbacks)
							}
							if !strings.Contains(logs.text(), "level=ERROR msg=\"terminal report refused\"") {
								t.Errorf("missing structured refusal ERROR: %s", logs.text())
							}
							for _, line := range strings.Split(logs.text(), "\n") {
								if strings.Contains(line, "task_id=task-a") && (strings.Contains(line, "task completed") || strings.Contains(line, "workflow completed") || strings.Contains(line, "resume succeeded")) {
									t.Errorf("false success: %s", line)
								}
							}
							// A refused prune escalation retains the row and counts no prune.
							if withStore && startup != "factory" && startup != "prune" {
								assertKept(t, store, "task-a")
							}
							if withStore && startup == "prune" {
								if _, err := store.LoadCheckpoint(context.Background(), "task-a"); err != nil {
									t.Errorf("refused prune lost the expired row: %v", err)
								}
							}
							if startup == "prune" && checkpointCounts(t)["checkpoint_prune_expired_total"]-prunes["checkpoint_prune_expired_total"] != 0 {
								t.Error("refused prune counted a removal")
							}
							wantFail := 0
							if startup == "factory" {
								wantFail = 1
								if policy != "stop" {
									wantFail = 2
								}
							}
							if len(backend.failCalls) != wantFail {
								t.Errorf("Fail count=%d want %d", len(backend.failCalls), wantFail)
							}
						})
					}
				})
			}
		})
	}
}

type terminalHookStop struct{ cause error }

func (e *terminalHookStop) Error() string { return e.cause.Error() }
func (e *terminalHookStop) Unwrap() error { return e.cause }

func TestTerminalHookCancellationRace(t *testing.T) {
	for _, arm := range []string{"two_errors/before_cancel", "two_errors/after_cancel", "first_nil"} {
		t.Run(arm, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cause := errors.New("hook stop cause")
			stop := &terminalHookStop{cause: cause}
			other := errors.New("sibling hook error")
			entered := make(chan struct{}, 2)
			allowA, allowB := make(chan struct{}), make(chan struct{})
			aPublished, parentCancelled, bRetired := make(chan struct{}), make(chan struct{}), make(chan struct{})
			runDone := make(chan error, 1)
			var callbacks, polls atomic.Int64
			backend := &reportBackend{report: func(_ string, token string) error {
				entered <- struct{}{}
				if token == "token-b" {
					<-allowB
				} else {
					<-allowA
				}
				return context.Canceled
			}}
			leaser := terminalLeaser(func(ctx context.Context) (*executor.TaskLease, error) {
				n := polls.Add(1)
				if n <= 2 {
					lease := terminalLease()
					lease.Workflow = nil
					if n == 2 {
						lease.TaskID = "task-b"
						lease.LeaseToken = "token-b"
						lease.Run = fixtureRun("token-b", lease.LeaseGeneration)
					}
					return lease, nil
				}
				<-ctx.Done()
				return nil, ctx.Err()
			})
			w := newTestWorkerLoop(leaser, backend, nil, func(string) (executor.RuntimeEngine, error) { return &workerStubEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, workerAcceptingGateRunner{}, WorkerIdentity{}, 2, time.Millisecond, time.Millisecond)
			w.SetTerminalReportRefusedHook(func(task string, r executor.TerminalReportError) error {
				callbacks.Add(1)
				if !errors.Is(r.Err, context.Canceled) {
					t.Errorf("lost cancellation cause: %v", r.Err)
				}
				if task == "task-a" {
					// Publication precedes the callback. Retirement of the sibling
					// follows Run's capture of its hook result.
					close(aPublished)
					if arm == "first_nil" {
						return nil
					}
					<-bRetired
					return other
				}
				cancel()
				close(parentCancelled)
				return stop
			})
			before := workerRefusals(t)
			go func() { runDone <- w.Run(ctx) }()
			for range 2 {
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					t.Fatal("two tasks were not in flight")
				}
			}
			for _, h := range w.snapshotHandles() {
				if h.binding.TaskID == "task-b" {
					release := h.release
					h.release = func() { release(); close(bRetired) }
				}
			}
			if arm == "two_errors/after_cancel" {
				close(allowB)
				<-parentCancelled
				close(allowA)
			} else {
				close(allowA)
				<-aPublished
				close(allowB)
			}
			select {
			case err := <-runDone:
				if arm == "two_errors/after_cancel" {
					var typed *terminalHookStop
					if !errors.Is(err, cause) || !errors.As(err, &typed) || typed != stop {
						t.Errorf("combined error lost hook cause: %v", err)
					}
					if err == nil || !strings.Contains(err.Error(), "task-a") {
						t.Errorf("after-cancel sibling omitted undelivered task-a: %v", err)
					}
				} else if err != stop {
					t.Errorf("published refusals changed exact hook error pointer: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("hook stop did not drain")
			}
			if callbacks.Load() != 2 || workerRefusals(t)-before != 2 {
				t.Errorf("concurrent refusals callbacks=%d delta=%d", callbacks.Load(), workerRefusals(t)-before)
			}
		})
	}
}

type terminalHeartbeat struct {
	stopping <-chan struct{}
	beat     chan struct{}
	closed   atomic.Bool
}

func (l *terminalHeartbeat) Register(context.Context, WorkerIdentity) (RegisterResponse, error) {
	return RegisterResponse{Accepted: true, HeartbeatInterval: fixtureHeartbeatInterval}, nil
}
func (l *terminalHeartbeat) Heartbeat(context.Context) (HeartbeatResponse, error) {
	select {
	case <-l.stopping:
		select {
		case l.beat <- struct{}{}:
		default:
		}
	default:
	}
	return HeartbeatResponse{OK: true}, nil
}
func (l *terminalHeartbeat) Close() error { l.closed.Store(true); return nil }

func TestTerminalHookFirstErrorDrainsWithHeartbeat(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	entered := make(chan struct{}, 2)
	allowReports := make(chan struct{})
	pollContext := make(chan context.Context, 1)
	stopping := make(chan struct{})
	siblingPublished := make(chan struct{})
	lifecycle := &terminalHeartbeat{stopping: stopping, beat: make(chan struct{}, 1)}
	first := errors.New("first hook error")
	second := errors.New("later hook error")
	cause := errors.New("refused")
	var polls atomic.Int64
	var callbacks atomic.Int64
	backend := &reportBackend{report: func(string, string) error { entered <- struct{}{}; <-allowReports; return cause }}
	leaser := terminalLeaser(func(ctx context.Context) (*executor.TaskLease, error) {
		n := polls.Add(1)
		if n == 1 {
			pollContext <- ctx
		}
		if n <= 2 {
			lease := terminalLease()
			lease.Workflow = nil
			if n == 2 {
				lease.TaskID = "task-b"
				lease.LeaseToken = "token-b"
				lease.Run = fixtureRun("token-b", lease.LeaseGeneration)
			}
			return lease, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	w := newTestWorkerLoop(leaser, backend, lifecycle, func(string) (executor.RuntimeEngine, error) { return &workerStubEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, workerAcceptingGateRunner{}, WorkerIdentity{}, 2, time.Millisecond, time.Millisecond)
	w.SetTerminalReportRefusedHook(func(id string, _ executor.TerminalReportError) error {
		callbacks.Add(1)
		if id == "task-a" {
			// Both refusals must be published before the stop result cancels polling.
			<-siblingPublished
			return first
		}
		close(siblingPublished)
		pollCtx := <-pollContext
		select {
		case <-pollCtx.Done():
		case <-time.After(time.Second):
			t.Error("hook error did not cancel poll context")
		}
		close(stopping)
		select {
		case <-lifecycle.beat:
		case <-time.After(time.Second):
			t.Error("heartbeat stopped before sibling drain")
		}
		if lifecycle.closed.Load() {
			t.Error("lifecycle closed before sibling drained")
		}
		return second
	})
	done := make(chan error, 1)
	before := workerRefusals(t)
	go func() { done <- w.Run(ctx) }()
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("two tasks did not reach reporting")
		}
	}
	close(allowReports)
	select {
	case err := <-done:
		if err != first {
			t.Errorf("first hook error overwritten: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("worker did not finish drain")
	}
	if !lifecycle.closed.Load() || callbacks.Load() != 2 || workerRefusals(t)-before != 2 {
		t.Errorf("drain closed=%v callbacks=%d counter=%d", lifecycle.closed.Load(), callbacks.Load(), workerRefusals(t)-before)
	}
}

func TestTerminalWorkerAcceptedOutcomesDoNotNotify(t *testing.T) {
	for _, mode := range []string{"complete", "handled", "audit", "no_token"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			var callbacks atomic.Int64
			var polls atomic.Int64
			store := &orderedReportStore{newResumeMockCheckpointStore()}
			root := t.TempDir()
			if mode == "no_token" {
				cp := terminalCheckpoint("invalid", "", root)
				store.add(cp)
			}
			backend := &reportBackend{report: func(string, string) error { cancel(); return nil }}
			lease := terminalLease()
			if mode != "audit" {
				lease.Workflow = nil
			}
			leaser := terminalLeaser(func(ctx context.Context) (*executor.TaskLease, error) {
				if polls.Add(1) == 1 {
					return lease, nil
				}
				cancel()
				return nil, ctx.Err()
			})
			factory := func(string) (executor.RuntimeEngine, error) {
				if mode == "handled" {
					return nil, errors.New("factory unavailable")
				}
				return &workerStubEngine{}, nil
			}
			var reporter executor.TaskSource = backend
			var gr executor.GateRunnerIface = workerAcceptingGateRunner{}
			if mode == "audit" {
				reporter = &backend.wfMockBackend
				gr = &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
					return nil, &gate.EvaluationError{Reason: "transport_failure"}
				}}
			}
			w := newTestWorkerLoop(leaser, reporter, nil, factory, &wfMockProvisioner{rootDir: root}, gr, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
			w.SetCheckpointStore(store)
			w.leaser.(*fixtureRenewalLeaser).resolver = store
			w.SetTerminalReportRefusedHook(func(string, executor.TerminalReportError) error {
				callbacks.Add(1)
				return errors.New("unexpected hook")
			})
			before := workerRefusals(t)
			err := w.Run(ctx)
			// A tokenless retained checkpoint cannot be bound: startup stops on
			// the admission refusal, which is not a report refusal.
			var admission *RunAdmissionError
			if mode == "no_token" && !errors.As(err, &admission) {
				t.Errorf("tokenless checkpoint startup = %v, want run admission refusal", err)
			}
			if mode != "no_token" && err != nil {
				t.Error(err)
			}
			if callbacks.Load() != 0 || workerRefusals(t) != before {
				t.Error("non-refusal notified or counted as refusal")
			}
		})
	}
}
