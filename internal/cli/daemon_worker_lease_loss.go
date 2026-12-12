package cli

import (
	"log/slog"
	"os"
	"sync"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// newRuntimeRegistryForLoss opens the invocation-captured runtime registry for
// lease-loss publication. Overridable so tests can observe the exact registry
// the observer builds without touching the real ~/.weft.
var newRuntimeRegistryForLoss = func(inputs runtimepath.Inputs) (*runtimeregistry.Registry, error) {
	return runtimeregistry.NewWithInputs(inputs)
}

func installWorkerLossObserver(loop *worker.WorkerLoop, id, root string, inputs runtimepath.Inputs) func() {
	registry, err := newRuntimeRegistryForLoss(inputs)
	if err != nil {
		slog.Warn("worker loss publication unavailable", "worker_id", id, "error", err)
		return func() {}
	}
	process, err := procidentity.Probe(os.Getpid())
	if err != nil {
		slog.Warn("worker process identity unavailable for loss publication", "worker_id", id, "error", err)
		return func() {}
	}
	identity := runtimeregistry.Entry{WorkerID: id, PID: os.Getpid(), StartedAt: process.StartedAt, Exe: process.Exe, ProjectRoot: root}

	type event struct {
		loss  executor.LeaseLoss
		state string
	}
	events := make(chan event, 64)
	stop := make(chan struct{})
	done := make(chan struct{})
	publish := func(evt event) {
		publishWorkerLeaseLoss(registry, identity, evt.loss, evt.state)
	}
	go func() {
		defer close(done)
		for {
			select {
			case e := <-events:
				publish(e)
			case <-stop:
				for {
					select {
					case e := <-events:
						publish(e)
					default:
						return
					}
				}
			}
		}
	}()
	loop.SetLeaseLossObserver(func(loss executor.LeaseLoss, state string) {
		select {
		case <-stop:
			return
		default:
		}
		select {
		case events <- event{loss, state}:
		case <-stop:
		default:
			slog.Warn("worker loss publication queue full", "worker_id", id, "execution_id", loss.ExecutionID)
		}
	})
	return workerLossObserverCleanup(stop, done, id)
}

func workerLossObserverCleanup(stop chan struct{}, done <-chan struct{}, id string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			select {
			case <-done:
			case <-timer.C:
				slog.Error("worker loss publication drain unconfirmed", "worker_id", id)
			}
		})
	}
}

func publishWorkerLeaseLoss(registry *runtimeregistry.Registry, identity runtimeregistry.Entry, loss executor.LeaseLoss, state string) {
	if err := registry.RecordLeaseLoss(identity, loss, state); err != nil {
		slog.Warn("worker loss publication failed", "worker_id", identity.WorkerID, "execution_id", loss.ExecutionID, "error", err)
	}
}
