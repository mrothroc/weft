//go:build unix

package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type processReady struct {
	backend            *lossLoopBackend
	pids               chan [2]int
	once               sync.Once
	buf                string
	mu                 sync.Mutex
	captures, censuses atomic.Int32
	evidence           chan executor.DrainEvidence
}

func (p *processReady) Write(raw []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.buf += string(raw)
	if strings.Contains(p.buf, "\n") {
		fields := strings.Fields(p.buf)
		if len(fields) >= 2 {
			a, _ := strconv.Atoi(fields[0])
			b, _ := strconv.Atoi(fields[1])
			p.once.Do(func() { p.pids <- [2]int{a, b}; close(p.backend.entered) })
		}
	}
	return len(raw), nil
}

// composedIdentityProbe models the fixture's one owned live launch. The
// kernel supplies its group; the birth label belongs to this test model only.
// It cannot observe a complete process table, so Census ALWAYS refuses proof:
// no empty roster or fabricated absence can make the local collector drained.
// Actual death is checked independently with the existing kernel ESRCH loop.
type composedIdentityProbe struct{ ready *processReady }

func (p composedIdentityProbe) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	p.ready.captures.Add(1)
	if err := ctx.Err(); err != nil {
		return execproc.ProcessIdentity{}, err
	}
	group, err := syscall.Getpgid(pid)
	if err != nil {
		return execproc.ProcessIdentity{}, err
	}
	if pid <= 1 || group != pid {
		return execproc.ProcessIdentity{}, errors.New("fixture is not an owned process-group leader")
	}
	return execproc.ProcessIdentity{PID: pid, ParentPID: os.Getpid(), Group: group, Birth: "fixture-live-" + strconv.Itoa(pid)}, nil
}
func (p composedIdentityProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	p.ready.censuses.Add(1)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("fixture complete census unavailable")
}
func TestComposedIdentityProbeNeverFabricatesAbsence(t *testing.T) {
	p := composedIdentityProbe{ready: &processReady{}}
	if rows, err := p.Census(t.Context()); err == nil || rows != nil {
		t.Fatal("fixture probe fabricated a complete absence census")
	}
}

type composedEngine struct {
	ready    *processReady
	calls    *atomic.Int32
	loop     *WorkerLoop
	after    *atomic.Int32
	renewals *atomic.Int32
}

func (e composedEngine) Execute(ctx context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.calls.Add(1)
	if lease.TaskID != "task-a" {
		// The healthy control uses the wired controller and a finite matching
		// provider acknowledgment, rather than an optimistic callback.
		handle := ctx.Value(leaseHandleKey{}).(*LeaseHandle)
		handle.mu.Lock()
		controller := handle.renewal
		handle.mu.Unlock()
		if controller == nil {
			return gate.StageOutput{}, errors.New("healthy holder lacks wired renewal controller")
		}
		if err := controller.renew(false, false); err != nil {
			return gate.StageOutput{}, err
		}
		e.renewals.Add(1)
		if err := handle.Check(); err != nil {
			return gate.StageOutput{}, err
		}
		return gate.StageOutput{Data: "healthy"}, nil
	}
	ctx = execproc.WithProcessIdentityProbe(ctx, composedIdentityProbe{ready: e.ready})
	result := execproc.Run(ctx, execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", "sleep 30 & echo $$ $!; wait"}, StdoutTee: e.ready, WaitDelay: time.Second})
	if result.Class != execproc.Cancelled {
		return gate.StageOutput{}, fmt.Errorf("revoked process did not cancel: %v", result.Class)
	}
	// A stale callback carries the same context through the dependencies wired
	// into this acquisition's RunnerRuntime/WorkflowRunner. Detachment must not
	// resurrect that run's permission to write progress or evaluate another gate.
	h := ctx.Value(leaseHandleKey{}).(*LeaseHandle)
	scoped := e.loop.executionLoop(h)
	detached := context.WithoutCancel(ctx)
	_ = executor.ReportProgress(detached, scoped.reporter, lease.LeaseToken, 50, "late callback")
	_, _ = scoped.gateRunner.RunGates(detached, []string{"inspect"}, gate.StageOutput{})
	_ = scoped.reporter.(executor.GateEvaluationRecorder).RecordGateEvaluation(detached, executor.GateEvaluationRecord{TaskID: lease.TaskID})
	e.ready.evidence <- executor.ProcessDrainEvidenceFromContext(ctx)
	e.after.Add(1)
	return gate.StageOutput{}, ctx.Err()
}
func TestLeaseLossComposedRunnerPaths(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		t.Run(fmt.Sprintf("workflow=%v", workflow), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			a := &executor.TaskLease{Run: fixtureRun("token-a", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task-a", ExecutionID: "run-a", LeaseToken: "token-a", RequiredEngine: "engine", Contract: executor.TaskContract{GateNames: []string{"inspect"}}}
			b := &executor.TaskLease{Run: fixtureRun("token-b", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task-b", ExecutionID: "run-b", LeaseToken: "token-b", RequiredEngine: "engine", Contract: executor.TaskContract{GateNames: []string{"inspect"}}}
			if workflow {
				template := newTestLease("software-engineering", "needs_design", "design_ready")
				a.Workflow = template.Workflow
				a.TaskSpec = template.TaskSpec
			}
			backend := &lossLoopBackend{leases: []*executor.TaskLease{a, b}, finished: make(chan struct{}), entered: make(chan struct{}), events: make(chan executor.LeaseLoss, 4)}
			ready := &processReady{backend: backend, pids: make(chan [2]int, 1), evidence: make(chan executor.DrainEvidence, 1)}
			var engines, gates, after, renewals atomic.Int32
			gateRunner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				gates.Add(1)
				return approveResult(names[0]), nil
			}}
			var loop *WorkerLoop
			loop = newTestWorkerLoop(backend, backend, backend, func(string) (executor.RuntimeEngine, error) {
				return composedEngine{ready: ready, calls: &engines, loop: loop, after: &after, renewals: &renewals}, nil
			}, &wfMockProvisioner{rootDir: t.TempDir()}, gateRunner, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
			startupLosses := make(chan executor.LeaseLoss, 4)
			loop.SetLeaseLossObserver(func(loss executor.LeaseLoss, _ string) {
				select {
				case startupLosses <- loss:
				default:
				}
				backend.lost.Store(true)
				select {
				case backend.events <- loss:
				default:
				}
			})
			done := make(chan error, 1)
			go func() { done <- loop.Run(ctx) }()
			pids, err := waitComposedProcess(ready.pids, startupLosses, time.After(3*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			for _, pid := range pids {
				if pid <= 0 {
					t.Fatalf("invalid process pid: %v", pids)
				}
			}
			defer func() {
				for _, pid := range pids {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}()
			select {
			case <-backend.finished:
			case <-time.After(3 * time.Second):
				t.Fatal("composed loss did not free slot and resume polling")
			}
			deadline := time.Now().Add(3 * time.Second)
			for after.Load() == 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if after.Load() != 1 {
				t.Fatal("composed engine process group exceeded teardown bound")
			}
			for _, pid := range pids {
				for {
					err := syscall.Kill(pid, 0)
					if errors.Is(err, syscall.ESRCH) {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("composed engine process group still alive: pid=%d", pid)
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			if ready.captures.Load() != 1 || ready.censuses.Load() == 0 {
				t.Fatal("local collector did not run through the fixture probe")
			}
			drain := <-ready.evidence
			joined := false
			for _, e := range drain.Evidence {
				if e.Leader.PID == pids[0] && e.Joined {
					joined = true
				}
				if e.DrainKnown {
					t.Fatal("unavailable fixture census claimed drain")
				}
			}
			if drain.State != "unknown" || !joined {
				t.Fatal("local collector lost joined unknown process evidence")
			}
			if renewals.Load() != 1 {
				t.Fatal("healthy holder did not execute successful renewal callback")
			}
			if engines.Load() != 2 || gates.Load() != 1 || backend.progressAfterLoss.Load() != 0 || backend.gateWritesAfterLoss.Load() != 0 {
				t.Fatalf("wired runner admitted post-loss effects: engines=%d gates=%d progress=%d audit=%d", engines.Load(), gates.Load(), backend.progressAfterLoss.Load(), backend.gateWritesAfterLoss.Load())
			}
			select {
			case loss := <-backend.events:
				if loss.TaskID != "task-a" || loss.ExecutionID != "run-a" || loss.Reason != executor.LeaseLossOwnerMismatch || LeaseID(loss.Lease) == "" {
					t.Fatal("composed loss public identity missing")
				}
			case <-time.After(time.Second):
				t.Fatal("composed revocation not visible")
			}
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(6 * time.Second):
				t.Fatal("composed shutdown did not drain")
			}
		})
	}
}

func TestComposedProcessAdmissionFailureCause(t *testing.T) {
	pids := make(chan [2]int, 1)
	losses := make(chan executor.LeaseLoss, 1)
	losses <- executor.LeaseLoss{TaskID: "task-a", ExecutionID: "run-a", Reason: executor.LeaseLossRenewalUnavailable}
	_, err := waitComposedProcess(pids, losses, nil)
	if err == nil || !strings.Contains(err.Error(), "reason=renewal_unavailable") || !strings.Contains(err.Error(), "execution=run-a") {
		t.Fatalf("missing admission refusal cause: %v", err)
	}
}

func TestComposedProcessReadyPrecedesHeartbeatLoss(t *testing.T) {
	pids := make(chan [2]int, 1)
	pids <- [2]int{2, 3}
	losses := make(chan executor.LeaseLoss, 1)
	losses <- executor.LeaseLoss{Reason: executor.LeaseLossOwnerMismatch}
	got, err := waitComposedProcess(pids, losses, nil)
	if err != nil || got != [2]int{2, 3} {
		t.Fatalf("ready process mistaken for admission failure: pids=%v err=%v", got, err)
	}
}

func waitComposedProcess(pids <-chan [2]int, losses <-chan executor.LeaseLoss, timeout <-chan time.Time) ([2]int, error) {
	select {
	case got := <-pids:
		return got, nil
	case loss := <-losses:
		select {
		case got := <-pids:
			return got, nil
		default:
		}
		return [2]int{}, fmt.Errorf("process tree not entered: lease loss before spawn: task=%s execution=%s reason=%s", loss.TaskID, loss.ExecutionID, loss.Reason)
	case <-timeout:
		return [2]int{}, errors.New("process tree not entered")
	}
}
