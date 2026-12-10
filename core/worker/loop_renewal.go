package worker

import (
	"context"
	"fmt"
	"log/slog"
	"time"
	"wefthq.dev/weft/core/executor"
)

func (w *WorkerLoop) startLeaseRenewal(handle *LeaseHandle, ttl time.Duration, resume bool) error {
	w.runs.mu.Lock()
	cadence := w.runs.cadence
	w.runs.mu.Unlock()
	return bootstrapRunLeaseRenewal(handle, w.leaser, ttl, cadence, resume, nil)
}

func (w *WorkerLoop) renewLiveLeases() {
	for _, handle := range w.snapshotHandles() {
		if !handle.Active() {
			continue
		}
		handle.mu.Lock()
		controller := handle.renewal
		admitted := controller != nil
		handle.mu.Unlock()
		if admitted && controller.queued.CompareAndSwap(false, true) {
			w.runs.mu.Lock()
			pump := w.runs.pumps[handle]
			w.runs.mu.Unlock()
			go func() { defer controller.queued.Store(false); _ = signalRunLeaseRenewal(handle, pump) }()
		}
	}
}

func (w *WorkerLoop) declineBinding(parent context.Context, binding executor.LeaseBinding) {
	if _, ok := w.leaser.(LeaseDecliner); !ok {
		slog.Warn("lease decline unavailable", "method", "worker_decline", "provider", fmt.Sprintf("%T", w.leaser))
		return
	}
	w.runs.cleanup.Add(1)
	go func() {
		defer w.runs.cleanup.Done()
		declineRunAdmission(parent, w.leaser, &executor.TaskLease{Run: binding.Run, ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, LeaseToken: binding.Lease.Token, LeaseGeneration: binding.Lease.Generation})
	}()
}
