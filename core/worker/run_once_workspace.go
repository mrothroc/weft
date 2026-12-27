package worker

import (
	"context"
	"errors"
	"wefthq.dev/weft/core/executor"
)

func scopeRunWorkspace(provider executor.Provisioner, h *LeaseHandle) (executor.Provisioner, *leaseWorkspaceProvisioner) {
	managed, ok := provider.(executor.LeaseWorkspaceProvisioner)
	if !ok {
		return provider, nil
	}
	p := &leaseWorkspaceProvisioner{handle: h}
	h.mu.Lock()
	controller := h.renewal
	h.mu.Unlock()
	if controller == nil || controller.observer == nil {
		p.setupErr = errors.New("managed workspace requires acknowledged admission activity")
	} else {
		p.observer = controller.observer
		admission, ok := p.observer.latest(h.binding.Lease)
		if !ok {
			p.setupErr = errors.New("managed workspace admission activity missing")
		} else {
			p.provider, p.setupErr = managed.ScopeManagedLease(h.binding.Lease, controller.cadence, admission.ServerTime)
		}
	}
	recorder := executor.WorkspaceRenewalRecorder(managed)
	if p.provider != nil {
		recorder = p.provider
	}
	projected := struct {
		*leaseWorkspaceProvisioner
		executor.WorkspaceRenewalRecorder
	}{p, recorder}
	if writer, ok := p.provider.(executor.WorkspaceSnapshotWriter); ok {
		return executor.PreserveWorkspaceSnapshotWriter(projected, scopedSnapshotWriter{p, writer}), p
	}
	return projected, p
}
func bindRunReporting(config RunOnceConfig, h *LeaseHandle, provider executor.Provisioner, next uint64, expectation string) (*runExecutionDeps, error) {
	source := guardTaskSource(config.Reporter, h)
	provisioner := guardProvisioner(provider, h)
	var store executor.CheckpointStore
	if config.Checkpoints != nil {
		store = guardCheckpoints(config.Checkpoints, h)
	}
	metrics := guardRunMetrics(config.Metrics, h)
	steps := guardStepTiming(config.Reporter, h)
	var sink executor.EventSink = executor.NewLegacyEventSink(h.binding, executor.LegacyEventPorts{RunStates: config.RunStates, Source: source, Provisioner: provisioner, Checkpoints: store, Metrics: metrics})
	if config.Sink != nil {
		sink = config.Sink
	}
	if config.WrapSink != nil {
		sink = config.WrapSink(sink)
	}
	requireResult := expectation != "observational" &&
		config.PlacementExecutionProfile.Capabilities().CompletionPolicy != executor.CompletionProviderReported
	session, err := executor.NewRunEventSession(h.binding, guardEventSink(sink, h), next, requireResult)
	if err != nil {
		return nil, err
	}
	var runStates executor.RunStateStore
	if config.RunStates != nil {
		runStates = executor.NewSinkRunStateStore(session, config.RunStates)
	}
	return &runExecutionDeps{runStates: runStates, source: executor.NewSinkTaskSource(session, source), provisioner: executor.NewSinkProvisioner(session, provisioner), checkpoints: executor.NewSinkCheckpointStore(session, store), gateRetryMax: config.GateRetryMax, gateRetryBaseDelay: config.GateRetryBaseDelay, metrics: executor.NewSinkMetricsCollector(session, metrics), session: session, steps: steps}, nil
}

type scopedSnapshotWriter struct {
	workspace *leaseWorkspaceProvisioner
	writer    executor.WorkspaceSnapshotWriter
}

func (p scopedSnapshotWriter) SnapshotUncommitted(ctx context.Context, ws *executor.Workspace, permit executor.UncommittedSnapshotPermit) (executor.SnapshotObservation, error) {
	p.workspace.mu.Lock()
	bound := p.workspace.workspace == ws
	p.workspace.mu.Unlock()
	if !bound {
		return executor.SnapshotObservation{}, executor.ErrInvalidRunBinding
	}
	return p.writer.SnapshotUncommitted(ctx, ws, permit)
}
