package pluginserver

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

type preparationPoll struct {
	leased int
	err    error
}
type preparationLoopBridge struct {
	*renewalLoopBridge
	fixture *preparationFixture
	polls   chan preparationPoll
}

func (b *preparationLoopBridge) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	lease, err := preparationLease(ctx, b.b)
	err = cli.MapPluginWorkerError(ctx, err)
	var count int
	readErr := b.fixture.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM task_queue WHERE status='leased' AND leased_by=?`, b.b.ownerID()).Scan(&count)
	if readErr == nil {
		b.polls <- preparationPoll{count, err}
	}
	if err != nil {
		return nil, err
	}
	if readErr != nil {
		return nil, readErr
	}
	copy := lease.ToTaskLease()
	return &copy, nil
}

type preparationExecution struct{ release chan struct{} }
type preparationCapacityEngine struct{ started chan *preparationExecution }

func (e preparationCapacityEngine) Execute(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	run := &preparationExecution{release: make(chan struct{})}
	select {
	case e.started <- run:
	case <-ctx.Done():
		return gate.StageOutput{}, ctx.Err()
	}
	select {
	case <-run.release:
		return gate.StageOutput{Data: "completed"}, nil
	case <-ctx.Done():
		return gate.StageOutput{}, ctx.Err()
	}
}
func TestWorkerLeaseErrorCapacityComposed(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"decode", "task_read", "bind"} {
		for _, capacity := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/capacity_%d", phase, capacity), func(t *testing.T) {
				f := newPreparationFixture(t)
				f.enqueue(t, f.task, true)
				task, err := f.store.GetTask(t.Context(), f.task)
				if err != nil {
					t.Fatal(err)
				}
				for index := 0; index < capacity; index++ {
					extra, err := f.b.snapshotBinding().taskSvc.Create(t.Context(), model.CreateTask{ProjectID: task.ProjectID, Title: fmt.Sprintf("capacity task %d", index), Status: "todo"})
					if err != nil {
						t.Fatal(err)
					}
					f.enqueue(t, extra.ID, false)
				}
				var calls atomic.Int64
				f.b.leasePreparationProbe = func(at string) error {
					if at == phase && calls.Add(1) == int64(capacity) {
						return preparationBusy{}
					}
					return nil
				}
				bridge := &preparationLoopBridge{renewalLoopBridge: &renewalLoopBridge{b: f.b, clock: &renewalClock{now: time.Now().UTC()}}, fixture: f, polls: make(chan preparationPoll, 16)}
				started := make(chan *preparationExecution, 4)
				loop := worker.NewWorkerLoop(bridge, bridge, bridge, func(string) (executor.RuntimeEngine, error) { return preparationCapacityEngine{started}, nil }, renewalWorkspace{f.root}, renewalPassingGates{}, worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: f.b.ownerID(), MaxParallel: capacity, Labels: map[string]string{worker.ProjectRootLabel: f.root}}, capacity, time.Millisecond, time.Millisecond)
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- loop.Run(ctx) }()
				t.Cleanup(func() {
					cancel()
					select {
					case err := <-done:
						if err != nil && !errors.Is(err, context.Canceled) {
							t.Error(err)
						}
					case <-time.After(5 * time.Second):
						t.Error("worker did not stop")
					}
				})
				deadline := time.After(5 * time.Second)
				runs := []*preparationExecution{}
				failures, grants := 0, 0
				for len(runs) < capacity || failures == 0 || grants < capacity {
					select {
					case poll := <-bridge.polls:
						if poll.leased > capacity {
							t.Fatalf("worker holds %d leased rows after %s poll; max_parallel=%d", poll.leased, phase, capacity)
						}
						if poll.err != nil {
							var facts *daemonproto.LeaseAcquisitionError
							if !errors.As(poll.err, &facts) || facts.Phase != phase || facts.Category != "store_busy" {
								t.Fatalf("error did not traverse host mapper: %v", poll.err)
							}
							failures++
						} else {
							grants++
						}
					case run := <-started:
						runs = append(runs, run)
					case <-deadline:
						t.Fatalf("capacity plateau missing: engines=%d grants=%d failures=%d", len(runs), grants, failures)
					}
				}
				if n := f.leased(t); n != capacity {
					t.Fatalf("leased plateau=%d want=%d", n, capacity)
				}
				var pending int
				if err := f.store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM task_queue WHERE status='pending'`).Scan(&pending); err != nil {
					t.Fatal(err)
				}
				if pending != 1 {
					t.Fatalf("pending=%d; failed preparation consumed a row", pending)
				}
				close(runs[0].release)
				for {
					select {
					case poll := <-bridge.polls:
						if poll.leased > capacity {
							t.Fatalf("replacement exceeded capacity: %d", poll.leased)
						}
					case <-started:
						return
					case <-deadline:
						t.Fatal("released permit did not admit replacement")
					}
				}
			})
		}
	}
}
