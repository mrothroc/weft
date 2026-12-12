package cli

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

func capturedProcessDrainPolicy(router *plugin.ComponentRouter) executor.ProcessDrainPolicy {
	binding := router.Binding("daemon")
	policy := executor.ProcessDrainPolicy{Provider: binding.Owner}
	var recovery, noEngineLaunch bool
	for _, capability := range binding.Capabilities {
		switch capability.Name {
		case daemonproto.CapabilityProcessDrainHold:
			policy.HoldsUnknown = true
		case daemonproto.CapabilityProcessDrainRecovery:
			recovery = true
		case daemonproto.CapabilityProcessDrainNoEngineLaunch:
			noEngineLaunch = true
		}
	}
	policy.AcceptsNoEngineLaunch = policy.HoldsUnknown && recovery && noEngineLaunch
	return policy
}
func (b *pluginWorkerBackend) ProcessDrainPolicy() executor.ProcessDrainPolicy { return b.drainPolicy }
func (b *pluginWorkerBackend) wireProcessDrain(d executor.DrainEvidence) *daemonproto.ProcessDrain {
	if !b.drainPolicy.HoldsUnknown {
		return nil
	}
	copy := executor.CloneDrainEvidence(&d)
	return &daemonproto.ProcessDrain{State: copy.State, Evidence: copy.Evidence, Reason: copy.Reason}
}
func (b *pluginWorkerBackend) FailWithDrain(ctx context.Context, token, reason string, d executor.DrainEvidence) error {
	return b.route(ctx, daemonproto.MethodWorkerFail, daemonproto.WorkerFailParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Reason: reason, ProcessDrain: b.wireProcessDrain(d)}, nil)
}
func (b *pluginWorkerBackend) EscalateWithDrain(ctx context.Context, token string, event executor.EscalationEvent, d executor.DrainEvidence) error {
	return b.route(ctx, daemonproto.MethodWorkerEscalate, daemonproto.WorkerEscalateParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Event: event, ProcessDrain: b.wireProcessDrain(d)}, nil)
}

// ObserveProcessSettlement is called by the once-only local permit owner, never
// a report/credential retry. Its log allowlist deliberately excludes evidence,
// arbitrary causes, credentials, paths and bearer references.
func (b *pluginWorkerBackend) ObserveProcessSettlement(ctx context.Context, binding executor.LeaseBinding, d executor.DrainEvidence) {
	if b.drainPolicy.HoldsUnknown || d.State != "unknown" {
		return
	}
	slog.Warn("legacy provider settled without proven process drain", "provider", b.drainPolicy.Provider, "run_id", binding.Run.RunID, "execution_id", binding.ExecutionID, "task_id", binding.TaskID, "lease_id", worker.LeaseID(binding.Lease))
	if b.processSettlement != nil {
		copy := executor.CloneDrainEvidence(&d)
		status := daemonproto.WorkerProcessDrainStatus{Provider: b.drainPolicy.Provider, TaskID: binding.TaskID, RunID: binding.Run.RunID, ExecutionID: binding.ExecutionID, LeaseID: worker.LeaseID(binding.Lease), State: "legacy_unproven_settle", ObservedAt: time.Now().UTC(), Drain: &daemonproto.ProcessDrain{State: copy.State, Evidence: copy.Evidence, Reason: copy.Reason}}
		b.processSettlement(status)
	}
}
func (b *pluginWorkerBackend) setProcessSettlementObserver(f func(daemonproto.WorkerProcessDrainStatus)) {
	b.processSettlement = f
}

// newRuntimeRegistryForProcessDrain opens the invocation-captured runtime
// registry for process-drain markers. Overridable so tests can observe the
// exact registry the observer builds without touching the real ~/.weft.
var newRuntimeRegistryForProcessDrain = func(inputs runtimepath.Inputs) (*runtimeregistry.Registry, error) {
	return runtimeregistry.NewWithInputs(inputs)
}

func installWorkerProcessDrainObserver(source executor.TaskSource, id, root string, inputs runtimepath.Inputs) func() {
	receiver, ok := source.(interface {
		setProcessSettlementObserver(func(daemonproto.WorkerProcessDrainStatus))
	})
	if !ok {
		return func() {}
	}
	reg, err := newRuntimeRegistryForProcessDrain(inputs)
	if err != nil {
		slog.Warn("process-drain marker unavailable")
		return func() {}
	}
	process, err := procidentity.Probe(os.Getpid())
	if err != nil {
		slog.Warn("process-drain marker identity unavailable")
		return func() {}
	}
	identity := runtimeregistry.Entry{WorkerID: id, PID: os.Getpid(), StartedAt: process.StartedAt, Exe: process.Exe, ProjectRoot: root}
	events := make(chan daemonproto.WorkerProcessDrainStatus, 64)
	stop := make(chan struct{})
	done := make(chan struct{})
	publish := func(status daemonproto.WorkerProcessDrainStatus) {
		if err := reg.RecordProcessDrain(identity, status); err != nil {
			slog.Warn("process-drain marker publication unavailable", "worker_id", id, "execution_id", status.ExecutionID)
		}
	}
	go func() {
		defer close(done)
		for {
			select {
			case status := <-events:
				publish(status)
			case <-stop:
				for {
					select {
					case status := <-events:
						publish(status)
					default:
						return
					}
				}
			}
		}
	}()
	receiver.setProcessSettlementObserver(func(status daemonproto.WorkerProcessDrainStatus) {
		select {
		case <-stop:
			return
		default:
		}
		select {
		case events <- status:
		case <-stop:
		default:
			slog.Warn("process-drain marker queue full", "worker_id", id, "execution_id", status.ExecutionID)
		}
	})
	return workerLossObserverCleanup(stop, done, id)
}

func validateProcessDrainRequest(method string, raw json.RawMessage) error {
	switch method {
	case daemonproto.MethodWorkerFail:
		_, err := daemonproto.DecodeWorkerFailParams(raw)
		return err
	case daemonproto.MethodWorkerEscalate:
		_, err := daemonproto.DecodeWorkerEscalateParams(raw)
		return err
	case daemonproto.MethodWorkerLeaseLost:
		_, err := daemonproto.DecodeWorkerLeaseLostParams(raw)
		return err
	}
	return nil
}
