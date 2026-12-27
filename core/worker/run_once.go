package worker

import (
	"context"
	"errors"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
)

// RunOnceConfig supplies execution capabilities, never run identity or authority.
// Reporter ports are private legacy projections behind one EventSink. No worker
// registration, pool polling, credentials or temporary WorkerLoop is required.
type RunOnceConfig struct {
	// PlacementExecutionProfile is the trusted attachment for a named placement.
	// An omitted profile retains the built-in policy for the captured placement.
	PlacementExecutionProfile executor.PlacementExecutionProfile
	// Preflight checks the frozen completion policy against the versions of the
	// effective engines. The context carries cancellation and acquisition identity.
	// Return the zero value to proceed.
	Preflight func(context.Context, map[string][]int) RunPreflightFailure

	ProcessObserver          execproc.ProcessObserver
	CapabilityFactory        RunCapabilityFactory
	StageIdentityResolver    StageIdentityResolver
	RunStates                executor.RunStateStore
	Artifacts                executor.ArtifactHooks
	ExecutionSettingsVersion int
	Reporter                 executor.TaskSource
	Provisioner              executor.Provisioner
	EngineFactory            EngineFactory
	Gates                    executor.GateRunnerIface
	PromptContextExtractor   PromptContextExtractor
	Workflow                 *WorkflowRunner
	Checkpoints              executor.CheckpointStore

	// CompletionEvidenceVersions lists the report versions supported by each engine profile.
	CompletionEvidenceVersions map[string][]int
	// RequireExecutionEvidenceV1 is set by the trusted caller when the frozen
	// completion policy requires an execution-evidence v1 report.
	RequireExecutionEvidenceV1 bool

	// GateRetryMax and GateRetryBaseDelay configure flat runner gate retries.
	// Non-positive values use the executor defaults.
	GateRetryMax           int
	GateRetryBaseDelay     time.Duration
	Metrics                executor.MetricsCollector
	Locker                 TaskLocker
	LockerID               string
	Sink                   executor.EventSink
	WrapSink               func(executor.EventSink) executor.EventSink
	LossObserver           LeaseLossObserver
	renewalPump            func(*LeaseHandle, *renewalEventPump)
	heartbeatDriven        bool
	processGroupsSupported func() bool
}

// RunPreflightFailure is a safe reason code for an admitted preflight refusal.
type RunPreflightFailure string

const (
	PreflightEvidencePolicyIncompatible  RunPreflightFailure = "COMPLETION_EVIDENCE_POLICY_INCOMPATIBLE"
	PreflightEvidenceVersionIncompatible RunPreflightFailure = "COMPLETION_EVIDENCE_VERSION_INCOMPATIBLE"
	PreflightEvidenceMixedEngines        RunPreflightFailure = "COMPLETION_EVIDENCE_MIXED_ENGINES"
)

func (f RunPreflightFailure) Error() string { return string(f) }

// RunInput carries one resolved acquisition. NextSequence belongs to its run
// stream and must be supplied separately, never inferred from acquisition epoch.
type RunInput struct {
	Lease     executor.TaskLease
	Authority TaskLeaser
	// HostAdhoc marks a standalone grant issued by the host for ad hoc dispatch.
	// The zero value requires a pool reader for routed gates.
	HostAdhoc      bool
	RunTimeout     time.Duration // Optional host ad hoc wall-clock budget after admission.
	RenewalCadence time.Duration
	NextSequence   uint64
	// ResultExpectation is workspace_result by default; observational describes
	// an explicitly non-workspace result. It never weakens managed validation.
	ResultExpectation string
	Release           func()
	handle            *LeaseHandle
}

// RunObservation is a returned invocation observation, not another provider report.
// A typed interruption or refusal may have no submitted terminal event at all.
type RunObservation struct {
	RunID     string
	Attempt   uint64
	Mode      string
	GateNames []string
	// GateRosterSource distinguishes configured names from partial observations.
	// An unobserved workflow roster does not establish an empty configured set.
	GateRosterSource    string
	RunStartedAt        time.Time
	Terminal            executor.TerminalReceipt
	UncommittedSnapshot *executor.SnapshotObservation `json:"-"`
	Events              []executor.EventReceipt
	Failures            []error
	// StageProvenance names each executed stage visit's effective engine,
	// model and selection source. Empty for flat runs and legacy workflows.
	StageProvenance []executor.StageEngineProvenance

	LeaseBranchDisposition *executor.LeaseBranchDisposition `json:"-"`

	// Loss is the settled disposition of a named placement's lease loss.
	// It carries a bearer reference and is available only to in-process callers.
	Loss *RunLossDisposition `json:"-"`
}

// RunOnceExecutor runs one acquisition under the same LeaseHandle, active renewal
// controller, process cancellation and sole RunFinalizer used by the pool worker.
type RunOnceExecutor struct {
	config        RunOnceConfig
	renewalTicker workerTickerFactory
}

func NewRunOnceExecutor(config RunOnceConfig) *RunOnceExecutor {
	return &RunOnceExecutor{config: config, renewalTicker: newWorkerTicker}
}

// RunOnce admits once. Standalone captures retire/release once; adopted pool
// captures remain caller-owned. Nil means accepted Complete; callers preserve
// typed outcomes and must not issue fallback reports.
func (r *RunOnceExecutor) RunOnce(ctx context.Context, input RunInput) (observation RunObservation, err error) {
	// A RunOnceExecutor can serve concurrent captures. Never publish an attachment
	// into the shared configuration of another acquisition.
	local := *r
	r = &local
	if r.config.PlacementExecutionProfile == (executor.PlacementExecutionProfile{}) {
		r.config.PlacementExecutionProfile, _ = executor.BuiltinPlacementExecutionProfile(input.Lease.Run.Placement)
	}
	if r.config.CapabilityFactory == nil {
		if _, err := executionAdmission(input.Lease, r.config.ExecutionSettingsVersion, r.config.PlacementExecutionProfile); err != nil {
			declineRunAdmission(ctx, input.Authority, &input.Lease)
			if input.handle == nil && input.Release != nil {
				input.Release()
			}
			return observation, &RunAdmissionError{Cause: err}
		}
	}
	ctx = executor.CaptureProcessDrainContext(ctx, r.config.Reporter)
	named := r.config.PlacementExecutionProfile.IsNamed()
	observation = RunObservation{RunID: input.Lease.Run.RunID, Attempt: input.Lease.Run.Attempt}
	lease, h, err := captureRunExecution(ctx, &input.Lease, input.Release, input.handle, input.HostAdhoc, func(ctx context.Context, loss executor.LeaseLoss) {
		if named {
			if observe := r.config.LossObserver; observe != nil {
				observe(loss, "cleanup_pending")
			}
			return
		}
		_ = publishRunLoss(ctx, r.config.Reporter, r.config.LossObserver, loss, runLossPublication{})
	})
	if err != nil {
		declineRunAdmission(ctx, input.Authority, &input.Lease)
		return observation, err
	}
	var deps *runExecutionDeps
	if named {
		defer func() {
			// Observe any loss during teardown, then close a standalone
			// capture before selecting the final disposition.
			_ = h.LossError()
			if input.handle == nil {
				retireRunExecution(h)
			}
			if deps != nil && deps.finalizer != nil {
				observation.recordNamedLoss(ctx, h, deps.finalizer, r.config.Reporter, err)
			}
		}()
	} else if input.handle == nil {
		defer retireRunExecution(h)
	}
	ctx = h.Context()
	admitted := false
	// Every refusal after capture compensates the captured grant here. Pool
	// callers own retirement, but do not separately decline seam admission.
	defer func() {
		if err != nil && !admitted {
			declineRunAdmission(ctx, input.Authority, lease)
		}
	}()
	if err = r.checkNamedProfileAdmission(h.Binding().Run); err != nil {
		return observation, &RunAdmissionError{Cause: err}
	}
	supported := execproc.ProcessGroupsSupported()
	if r.config.processGroupsSupported != nil {
		supported = r.config.processGroupsSupported()
	}
	if err = checkProcessGroupAdmission(supported); err != nil {
		return observation, err
	}
	if r.config.Reporter == nil || input.NextSequence == 0 {
		return observation, &RunAdmissionError{Cause: errors.New("missing run execution capabilities or stream sequence")}
	}
	if !r.config.heartbeatDriven && input.RenewalCadence <= 0 {
		return observation, &RunAdmissionError{Cause: errors.New("run renewal cadence must be positive")}
	}
	if input.ResultExpectation != "" && input.ResultExpectation != "workspace_result" && input.ResultExpectation != "observational" {
		return observation, &RunAdmissionError{Cause: errors.New("unknown result expectation")}
	}
	pump := newRenewalEventPump(h, input.RenewalCadence)
	defer pump.Close()
	if r.config.renewalPump != nil {
		r.config.renewalPump(h, pump)
		defer r.config.renewalPump(h, nil)
	}
	if err = startRunLeaseRenewal(h, input.Authority, input.Lease.LeaseTimeout, input.RenewalCadence, pump); err != nil {
		return observation, err
	}
	if err = r.attachRunCapabilities(ctx, *lease); err != nil {
		return observation, &RunAdmissionError{Cause: err}
	}
	if r.config.ProcessObserver != nil {
		if execproc.HasProcessObserver(ctx) {
			return observation, &RunAdmissionError{Cause: errors.New("process observer already attached")}
		}
		ctx = execproc.WithProcessObserver(ctx, r.config.ProcessObserver)
	}
	deps, err = r.guardRunEffects(ctx, h, lease, input.NextSequence, input.ResultExpectation)
	if err != nil {
		return observation, err
	}
	defer deps.closeWorkspace()
	var versions map[string][]int
	if r.config.Preflight != nil || r.config.RequireExecutionEvidenceV1 ||
		(named && len(r.config.CompletionEvidenceVersions) > 0) {
		versions, err = r.preflightEvidenceVersions(ctx, lease, deps.workflow)
		if err != nil {
			return observation, &RunAdmissionError{Cause: err}
		}
	}
	admitted = true
	ctx = executor.WithRunEventSession(ctx, deps.session)
	ctx = executor.WithStepTimingRecorder(ctx, deps.steps)
	if versions == nil {
		ctx = executor.WithExecutionEvidenceCollector(ctx, h.Binding(), lease.RequiredEngine, r.config.CompletionEvidenceVersions[lease.RequiredEngine])
	} else {
		ctx = executor.WithStagedExecutionEvidenceCollector(ctx, h.Binding(), versions)
	}
	pump.bind(ctx, deps.session)
	var stopCadence func()
	if !r.config.heartbeatDriven {
		stopCadence = runRenewalCadenceWithTicker(ctx, h, input.RenewalCadence, pump, r.renewalTicker)
		defer stopCadence()
	}
	deps.finalizer = r.newFinalizer(ctx, lease, h, deps)
	work := ctx
	if input.HostAdhoc && input.RunTimeout > 0 {
		var cancel context.CancelFunc
		work, cancel = executor.WithRunTimeout(deps.finalizer.Context(ctx), input.RunTimeout)
		defer cancel()
	}
	err = r.runPreflight(work, h.Binding(), deps.finalizer, versions)
	if err == nil {
		err = r.runWithProfile(work, lease, h, input.Authority, deps, input.ResultExpectation)
	}
	var profile *executor.ExternalEffectProfileError
	if errors.As(err, &profile) {
		admitted = false
	}
	err = executor.ResolveRunOutcome(ctx, err)
	if lease.Run.Placement == "pool" {
		holdRunWorkspaceRecovery(ctx, h, input.Authority, err)
	}
	// Settle attempted diagnostics before freezing the returned observation.
	// Cancellation is disclosed honestly; queued diagnostics cannot start after
	// the body ends. Deferred cleanup remains for earlier admission returns.
	if stopCadence != nil {
		stopCadence()
	}
	pump.Close()
	observation = buildRunObservation(lease, deps, err)
	if deps.workspace != nil {
		if closeErr := deps.workspace.closeObservation(); closeErr != nil {
			observation.Failures = append(observation.Failures, closeErr)
		}
	}
	return observation, err
}
