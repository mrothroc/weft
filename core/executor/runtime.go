package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

// RunnerState represents a state in the RunnerRuntime state machine.
type RunnerState string

const (
	StateInit      RunnerState = "init"
	StateProvision RunnerState = "provision"
	StateExecute   RunnerState = "execute"
	StateGate      RunnerState = "gate"
	StateAccept    RunnerState = "accept"
	StateReject    RunnerState = "reject"
	StateReport    RunnerState = "report"
	StateCleanup   RunnerState = "cleanup"
	StateFailed    RunnerState = "failed"
)

// WorkflowSpec tells a worker to run a multi-stage workflow instead of
// a single execution. When present in a TaskLease, the worker delegates
// to the WorkflowRunner instead of RunnerRuntime.
type WorkflowSpec struct {
	// StageOverrides supplies a frozen execution-only patch for inline YAML.
	// Required and allowed only with execution_settings_version 2.
	StageOverrides process.StageOverrides `json:"stage_overrides,omitempty"`
	// ProcessName is the name of the process definition to use
	// (e.g., "software-engineering"). The worker resolves this against
	// its loaded process definitions.
	ProcessName string `json:"process_name"`

	// ProcessYAML is the inline process definition. If provided, it
	// takes precedence over ProcessName. This allows enqueuing custom
	// workflows without requiring the worker to have the definition.
	ProcessYAML string `json:"process_yaml,omitempty"`

	// StartState is the initial state to begin from (e.g., "needs_design").
	// If empty, defaults to the process definition's initial state.
	StartState string `json:"start_state,omitempty"`

	// TargetState is the desired end state (e.g., "completed").
	// If empty, defaults to the first terminal state in the definition.
	TargetState string `json:"target_state,omitempty"`
}

// ResumeDecision carries a resolved escalation answer from a human decision.
// It is attached to a TaskLease when resuming a workflow after waiting_for_human
// so the engine receives the human's answer as context.
type ResumeDecision struct {
	// ID uniquely identifies this decision (e.g., "escalation-<id>").
	ID string `json:"id"`

	// Question is the original question posed to the human.
	Question string `json:"question"`

	// Answer is the human's response.
	Answer string `json:"answer"`

	// DecisionType categorizes the decision (e.g., "escalation_answer").
	DecisionType string `json:"decision_type"`
}

// TaskLease represents an exclusive lease on a task assigned to a worker.
type TaskLease struct {
	// Recovery and parking controls come from trusted placement composition only.
	CaptureStageRecovery bool         `json:"-"`
	CapturePark          bool         `json:"-"`
	ParkedStart          *ParkedStart `json:"-"`
	// Run is supplied by admission and acquisition, never resolved by a runner.
	// Its Lease must equal this lease's LeaseToken and LeaseGeneration.
	// Zero is an unresolved legacy value and cannot enter the run-once seam.
	Run RunBinding `json:"run_binding"`

	LeaseGeneration string           `json:"lease_generation"`
	LeaseToken      string           `json:"lease_token"`
	ExecutionID     string           `json:"execution_id,omitempty"`
	TaskID          string           `json:"task_id"`
	TaskSpec        json.RawMessage  `json:"task_spec"`
	Contract        TaskContract     `json:"contract"`
	LeaseTimeout    time.Duration    `json:"lease_timeout"`
	RequiredEngine  string           `json:"required_engine,omitempty"`
	Workflow        *WorkflowSpec    `json:"workflow,omitempty"`
	ResumeDecisions []ResumeDecision `json:"decision_context,omitempty"`

	// TaskToken is an optional task-scoped credential supplied by the
	// scheduler at lease time. The worker forwards it to the executor as the
	// WEFT_TASK_TOKEN env var so downstream provider calls (storage
	// reads/writes, status reporting, workspace upload) are authorized
	// without sharing the worker's long-lived credential. Empty when no
	// task-scoped credential is issued.
	//
	// json:"-" keeps it wire-invisible: it must never be persisted in
	// checkpoints or serialized in logs/UI surfaces, and must not leak past
	// the worker→executor boundary.
	TaskToken      string          `json:"-"`
	StageExecution *StageExecution `json:"-"`
	// FleetGit names the Git source and result endpoints of a fleet lease.
	// Admission supplies it; the worker never derives it from local state.
	FleetGit *FleetGitDescriptor `json:"-"`
}

// TaskContract defines execution constraints negotiated between the
// scheduler and the worker.
type TaskContract struct {
	ExecutionSettingsVersion int                       `json:"execution_settings_version,omitempty"`
	ExecutorOptions          map[string]string         `json:"executor_options,omitempty"`
	ExecutorDefaults         ExecutionSettingsSnapshot `json:"executor_defaults,omitempty"`
	ExecutionTimeout         time.Duration             `json:"execution_timeout"`
	// RunExecutionTimeout retains the legacy per-attempt override for existing
	// contracts. Ad hoc dispatch now supplies a separate wall-clock budget
	// through the worker and leaves this field nil.
	RunExecutionTimeout *time.Duration `json:"run_execution_timeout,omitempty"`
	RevisionBudget      int            `json:"revision_budget"`
	GateNames           []string       `json:"gate_names"`
	WorkspaceMode       string         `json:"workspace_mode"`
	RepoURL             string         `json:"repo_url,omitempty"`
	Branch              string         `json:"branch,omitempty"`
	WorkspaceURI        string         `json:"workspace_uri,omitempty"`
	WorkspaceSHA256     string         `json:"workspace_sha256,omitempty"`
	Model               string         `json:"model,omitempty"`
	ResumeFrom          string         `json:"resume_from,omitempty"`
	WorktreePath        string         `json:"worktree_path,omitempty"`
	PatchURI            string         `json:"patch_uri,omitempty"`
	PatchSHA256         string         `json:"patch_sha256,omitempty"`
	// PatchEvidenceMode is the patch-evidence contract, mirrored from the
	// lease/contract wire schema (the patch_evidence_mode field). Empty means
	// "let the scheduler classify by workflow". It is a generic string
	// discriminator; the patch-upload payload itself lives behind the plugin.
	PatchEvidenceMode string `json:"patch_evidence_mode,omitempty"`
	// CompletionContract declares how the worker reports completion
	// evidence ("patch_evidence" or "vcs_mutation"). It is the string
	// discriminator the completion-reporting layer uses to select which
	// reporter applies when dispatching completions.
	CompletionContract string `json:"completion_contract,omitempty"`
}

// RunResult captures the outcome of a complete task execution cycle.
type RunResult struct {
	ExecutionEvidence  *ExecutionEvidence  `json:"completion_evidence,omitempty"`
	NoChange           bool                `json:"no_change,omitempty"`
	WorkspaceResultRef *WorkspaceResultRef `json:"workspace_result_ref,omitempty"`
	FleetResult        *FleetGitResultRef  `json:"fleet_result,omitempty"`
	Completion         *CompletionSummary  `json:"completion,omitempty"`
	Success            bool                `json:"success"`
	GateResults        []gate.GateResult   `json:"gate_results"`
	Artifacts          []string            `json:"artifacts,omitempty"`
	Duration           time.Duration       `json:"duration"`
	RevisionCount      int                 `json:"revision_count"`
	Metrics            ExecutionMetrics    `json:"metrics"`
	ProviderMetrics    ProviderMetrics     `json:"provider_metrics,omitempty"` // purity-allow:generic-executor-provider-telemetry
	Output             string              `json:"output,omitempty"`           // executor stdout/stderr tail (bounded)
}

// RuntimeEngine wraps execution engines for use by RunnerRuntime.
// It produces a StageOutput for gate evaluation. This is the runtime-level
// interface; see EngineDriver for the lower-level headless execution interface.
type RuntimeEngine interface {
	Execute(ctx context.Context, lease TaskLease, workspace *Workspace) (gate.StageOutput, error)
}

// GateRunnerIface abstracts gate evaluation so the runtime does not depend
// on concrete gate infrastructure.
type GateRunnerIface interface {
	RunGates(ctx context.Context, gateNames []string, output gate.StageOutput) (*gate.RunResult, error)
}

// TaskSource abstracts communication with a task coordinator.
// Worker registration, heartbeats, and leasing live in core/worker.
// WorkflowRunner additionally requires WorkflowStateReporter; flat execution
// retains this method set and emits no workflow-state entry.
type TaskSource interface {
	AckTask(ctx context.Context, leaseToken string) error
	// Progress returns nil only for an accepted acknowledgment. Adapters may
	// implement ProgressReportOutcome() string on errors; unknown failures
	// are unavailable. Both classes end execution through one ordinary Fail.
	Progress(ctx context.Context, leaseToken string, percentage int, message string) error
	Complete(ctx context.Context, leaseToken string, result RunResult) error
	Fail(ctx context.Context, leaseToken string, reason string) error

	// Escalate reports a structured escalation event when the executor
	// cannot complete the task. The coordinator uses the event to decide
	// whether to reassign the task or surface the escalation.
	Escalate(ctx context.Context, leaseToken string, event EscalationEvent) error
}

// TransitionFunc is called whenever the state machine transitions between
// states. It receives the previous and new state.
type TransitionFunc func(from, to RunnerState)

// RunnerRuntime is the core state machine that drives task execution
// through a gated pipeline: Init -> Provision -> Execute -> Gate ->
// Accept/Reject -> Report -> Cleanup.
//
// It is generic and engine-agnostic; all capabilities are injected via
// interfaces. Task outcomes and escalations are reported through the TaskSource.
type RunnerRuntime struct {
	mu                   sync.RWMutex
	state                RunnerState
	lease                TaskLease
	workspace            *Workspace
	provisioner          Provisioner
	engine               RuntimeEngine
	gateRunner           GateRunnerIface
	taskSource           TaskSource
	metrics              MetricsCollector
	escalationChecker    EscalationChecker
	escalationClassifier EscalationClassifier // optional; nil falls back to noopEscalationClassifier
	securityPolicy       *SecurityPolicy
	revisionBudget       *RevisionBudget
	lastReportedPct      int
	gateHistory          []gate.RunResult
	lastFindings         []gate.Violation
	lastOutput           *gate.StageOutput
	lastGateName         string
	onTransition         TransitionFunc
	retryWaitFunc        func(context.Context, time.Duration) error // injectable for testing
	transientRetryMax    int                                        // max retries for transient errors; 0 uses DefaultTransientRetryMax
	transientBaseDelay   time.Duration                              // base backoff delay; 0 uses DefaultTransientRetryBaseDelay
	gateRetryMax         int                                        // max retries for gate timeout errors; 0 uses DefaultGateRetryMax
	gateRetryBaseDelay   time.Duration                              // base backoff delay for gate retries; 0 uses DefaultGateRetryBaseDelay
	checkpointStore      CheckpointStore                            // optional; when set, gate pipeline state is persisted after each gate pass
	invocations          *GateInvocationLedger                      // this lease's gate invocation identities

	terminalAdmission  TerminalAdmission
	stopTerminalOutput func()
	workspaceRecovery  *WorkspaceRecoveryState
	finalizer          *RunFinalizer
}

// NewRunnerRuntime creates a new state machine in the Init state.
func NewRunnerRuntime(
	lease TaskLease,
	provisioner Provisioner,
	engine RuntimeEngine,
	gateRunner GateRunnerIface,
	taskSource TaskSource,
) *RunnerRuntime {
	return &RunnerRuntime{
		state:          StateInit,
		revisionBudget: NewRevisionBudget(lease.Contract.RevisionBudget),
		lease:          lease,
		provisioner:    provisioner,
		engine:         engine,
		gateRunner:     gateRunner,
		taskSource:     taskSource,
		metrics:        NoOpCollector{},
		gateHistory:    make([]gate.RunResult, 0),
		invocations:    NewGateInvocationLedger(nil),
		retryWaitFunc:  WaitForRetryBackoff,
	}
}

func (r *RunnerRuntime) setLastReportedPct(p int) {
	r.mu.Lock()
	r.lastReportedPct = p
	r.mu.Unlock()
}

func (r *RunnerRuntime) lastProgressPct() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.lastReportedPct
}

// WithMetrics attaches a MetricsCollector to the runtime. Gate evaluation
// results are recorded after each gate pass. Must be called before Run.
func (r *RunnerRuntime) WithMetrics(m MetricsCollector) *RunnerRuntime {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.metrics = m
	return r
}

// SetEscalationChecker attaches an optional EscalationChecker to the runtime.
// When set, buildEscalationEvent consults it to resolve a TargetEngine for
// policy-driven re-dispatch. Must be called before Run.
func (r *RunnerRuntime) SetEscalationChecker(checker EscalationChecker) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.escalationChecker = checker
}

// SetEscalationClassifier attaches the plugin-supplied policy classifier
// that decides whether gate violations should escalate to a human and
// supplies the human-facing prompt. When unset, the runtime treats
// every violation as auto-fix and never escalates.
func (r *RunnerRuntime) SetEscalationClassifier(classifier EscalationClassifier) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.escalationClassifier = classifier
}

// SetSecurityPolicy attaches a SecurityPolicy to the runtime. When set,
// credential verification runs before task completion — if a leak is detected,
// the task is failed instead of completed. Must be called before Run.
func (r *RunnerRuntime) SetSecurityPolicy(policy *SecurityPolicy) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.securityPolicy = policy
}

// RunWithFinalizer drives execution with the finalizer already owned by the run.
func (r *RunnerRuntime) RunWithFinalizer(ctx context.Context, finalizer *RunFinalizer) error {
	r.finalizer = finalizer
	r.workspaceRecovery = finalizer.WorkspaceRecoveryState()
	finalizer.config.CleanupPhase = func() { r.transition(StateCleanup) }
	finalizer.config.ReportPhase = func() { r.transition(StateReport) }
	finalizer.SetWorkspace(r.workspace)
	return r.Run(ctx)
}

// Run drives execution and gate disposition. Nil means accepted Complete.
// ExecutionTimeoutError and HandledRunError mean accepted non-success reports;
// callers must not report them again. TerminalReportError means a terminal
// report was refused: it wraps the reporter's cause and preserves available
// checkpoint/workspace recovery material. Match it before context errors and
// never respond with a secondary Fail or Escalate. GateEvaluationRecoveryError
// preserves audit recovery without reporting. Other errors describe cancellation,
// invalid policy, or infrastructure failure. State() describes phase, not outcome.
// Accepted escalation (a human-review pause, budget exhaustion, or unavailable-
// escalate) returns a non-nil HandledRunError. An embedder that maps Run's error
// to a process exit code must treat HandledRunError as handled, not crashed.
func (r *RunnerRuntime) Run(ctx context.Context) (runErr error) {
	r.ensureFinalizer(ctx)
	ctx = r.finalizer.Context(ctx)
	defer func() { runErr = r.finalizer.FinishRun(ctx, runErr) }()
	providerReported := UsesProviderReportedCompletion(ctx)
	start := time.Now()

	// Init -> ack the lease
	if loss := r.finalizer.Check(ctx, nil); loss != nil {
		return loss
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := r.taskSource.AckTask(ctx, r.lease.LeaseToken); err != nil {
		if loss := r.finalizer.Check(ctx, err); loss != nil {
			return loss
		}
		r.transition(StateFailed)
		return r.finalizer.fail(ctx, fmt.Sprintf("%s: %s", EscalationReasonAckFailed, err.Error()), EscalationReasonAckFailed)
	}

	if loss := r.finalizer.Check(ctx, nil); loss != nil {
		return loss
	}
	// Provision workspace
	r.transition(StateProvision)
	if err := ctx.Err(); err != nil {
		return err
	}

	workspace, err := r.provisioner.Provision(ctx, ProvisionOptsFromLease(r.lease))
	r.mu.Lock()
	r.workspace = workspace
	r.mu.Unlock()
	r.finalizer.SetWorkspace(workspace)
	if err != nil {
		if loss := r.finalizer.Check(ctx, err); loss != nil {
			return loss
		}
		r.transition(StateFailed)
		workspaceErr := &WorkspaceProvisionError{Err: err}
		return r.finalizer.Finalize(ctx, Finalization{Payload: TerminalPayload{Kind: TerminalReportFail, Reason: workspaceErr.Error()}, AcceptedResult: errors.Join(&HandledRunError{Reason: workspaceErr.Reason()}, workspaceErr)})
	}
	if loss := r.finalizer.Check(ctx, nil); loss != nil {
		return loss
	}

	releaseRoot, err := ObserveProvisionedRoot(ctx, workspace)
	if err != nil {
		return &WorkspaceProvisionError{Err: err}
	}
	defer releaseRoot()

	_, managed := r.provisioner.(LeaseWorkspaceProvisioner)
	managed = managed || providerReported || (workspace != nil && workspace.ManagedIdentity != nil)
	if session := RunEventSessionFromContext(ctx); session != nil && session.requireResult {
		managed = true
	}
	if err := ValidateWorkspaceReadiness(ctx, workspace, ProvisionOptsFromLease(r.lease).Lease, managed); err != nil {
		return &WorkspaceProvisionError{Err: err}
	}
	RecordRunStart(ctx)
	stopOutputFlush := StopRunOutput(ctx, StartOutputFlushLoop(ctx, r.lease.LeaseToken, r.engine, r.taskSource, OutputFlushInterval))
	r.stopTerminalOutput = stopOutputFlush
	r.finalizer.SetOutputStop(stopOutputFlush)
	defer stopOutputFlush()

	// Execute -> Gate loop with revision budget

	for attempt := 0; ; attempt++ {
		// Execute — on retries, revision context is injected into the spec
		// (see below) so the engine sees prior gate findings.
		r.transition(StateExecute)
		if err := ctx.Err(); err != nil {
			return err
		}

		// Enforce ExecutionTimeout from the task contract per attempt.
		// releaseExec drops the per-attempt timeout context as soon as the
		// engine returns. It is called explicitly (not deferred) to avoid
		// accumulating cancel funcs across loop iterations.
		if attempt > 0 {
			if err := ValidateWorkspaceReadiness(ctx, workspace, ProvisionOptsFromLease(r.lease).Lease, managed); err != nil {
				return &WorkspaceProvisionError{Err: err}
			}
		}
		execCtx, releaseExec := ExecutionLaunchAttemptContext(ctx, EffectiveExecutionTimeout(r.lease))

		var output gate.StageOutput

		// On retry, inject revision context into the quest spec so the
		// executor knows what the gates rejected. All engines get findings
		// through the spec, not a separate interface method.
		//
		// We hold r.mu for the full snapshot+inject+assign so other
		// readers of r.lease.TaskSpec (e.g. buildEscalationEvent) cannot
		// observe a torn write. injectRevisionInfo itself is a pure
		// function — see runtime_revision.go.
		if attempt > 0 {
			if loss := r.finalizer.Check(ctx, nil); loss != nil {
				releaseExec()
				return loss
			}
			if !r.revisionBudget.TryAdmitRerun() {
				releaseExec()
				return r.escalateForHumanReview(ctx, EscalationReasonBudgetExhausted, "", nil, map[string]string{"worktree_path": workspace.RootDir})
			}
			r.mu.Lock()
			findings := r.lastFindings
			priorOut := r.lastOutput
			r.lease.TaskSpec = injectRevisionInfo(r.revisionBudget.Used(), findings, priorOut, r.lease.TaskSpec, r.lastGateName)
			r.mu.Unlock()
		}

		output, err = ExecuteObserved(ctx, execCtx, r.engine, r.lease, workspace, ExternalEffectInvocation{Required: managed})
		if handled, effectErr := FinalizeExternalEffect(ctx, r.finalizer, r.lease, workspace, err); handled {
			releaseExec()
			return effectErr
		}
		if err == nil {
			err = execCtx.Err()
		}
		// The attempt context is done once the engine returns; transient retries
		// below bound their own attempts. A context that hit its deadline keeps
		// DeadlineExceeded after release, so IsExecutionTimeout is unaffected.
		releaseExec()
		if loss := r.finalizer.Check(ctx, err); loss != nil {
			return loss
		}
		if err != nil {
			if IsExecutionTimeout(ctx, execCtx, err) {
				return r.handleExecutionTimeout(ctx)
			}
			if handled, result := r.finalizeProcessObservation(ctx, err); handled {
				return result
			}
			if failure := StartFailureDiagnostic(ctx, err); failure != nil {
				diagnostic := failure.Diagnostic()
				r.transition(StateFailed)
				return r.finalizer.Finalize(ctx, Finalization{Diagnostic: &diagnostic, Payload: TerminalPayload{Kind: TerminalReportFail, Reason: diagnostic.Reason + ": " + diagnostic.Message}, AcceptedResult: errors.Join(&HandledRunError{Reason: failure.Reason}, failure)})
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}

			var problem *EnvironmentProblemError
			if errors.As(err, &problem) && problem != nil {
				r.transition(StateFailed)
				return r.finalizer.FinalizeEnvironmentProblem(ctx, problem.Problem, false)
			}
			var escalation *EscalationError
			if errors.As(err, &escalation) && escalation != nil {
				return r.escalateForHumanReview(ctx, EscalationReasonHumanReviewRequest, escalation.Question, escalation.Options, nil)
			}
			var engineExit *EngineExitError
			if errors.As(err, &engineExit) && !engineExit.LegacyRetry {
				r.transition(StateFailed)
				return r.finalizer.FinalizeEngineExit(ctx, engineExit, false)
			}

			execFn := func(retryCtx context.Context) (gate.StageOutput, error) {
				if err := ValidateWorkspaceReadiness(retryCtx, workspace, ProvisionOptsFromLease(r.lease).Lease, managed); err != nil {
					return gate.StageOutput{}, &WorkspaceResultRecoveryError{RootDir: workspace.RootDir, Err: err}
				}
				return ExecuteObserved(ctx, retryCtx, r.engine, r.lease, workspace, ExternalEffectInvocation{Required: managed})
			}

			// Retry transient API errors (429/529) with exponential backoff.
			output, err = r.retryTransient(ctx, err, output, execFn)
			if handled, effectErr := FinalizeExternalEffect(ctx, r.finalizer, r.lease, workspace, err); handled {
				return effectErr
			}
			var workspaceRecovery *WorkspaceResultRecoveryError
			if errors.As(err, &workspaceRecovery) {
				return err
			}
			var progress *ProgressReportError
			if errors.As(err, &progress) {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, errRetryAttemptExecutionTimeout) {
				return r.handleExecutionTimeout(ctx)
			}
			if handled, result := r.finalizeProcessObservation(ctx, err); handled {
				return result
			}
			if errors.Is(err, context.Canceled) {
				return err
			}
			if err != nil {
				if loss := r.finalizer.Check(ctx, nil); loss != nil {
					return loss
				}
				if errors.As(err, &problem) && problem != nil {
					r.transition(StateFailed)
					return r.finalizer.FinalizeEnvironmentProblem(ctx, problem.Problem, false)
				}
				if errors.As(err, &escalation) && escalation != nil {
					return r.escalateForHumanReview(ctx, EscalationReasonHumanReviewRequest, escalation.Question, escalation.Options, nil)
				}
				r.transition(StateFailed)
				if errors.As(err, &engineExit) {
					return r.finalizer.FinalizeEngineExit(ctx, engineExit, false)
				}
				return r.finalizer.fail(ctx, fmt.Sprintf("%s: %s", EscalationReasonEngineCrash, err.Error()), EscalationReasonEngineCrash)
			}
		}

		// Gate evaluation
		r.transition(StateGate)
		if err := ctx.Err(); err != nil {
			return err
		}

		gateStart := time.Now().UTC()
		gateResult, err := r.retryGate(ctx, output)
		gateFinished := time.Now().UTC()
		gateDuration := gateFinished.Sub(gateStart)
		if len(r.lease.Contract.GateNames) > 0 {
			RecordGateStepTiming(ctx, strings.Join(r.lease.Contract.GateNames, ","), string(StateGate), string(StateAccept), attempt+1, gateStart, gateFinished)
		}
		// Capture recovery precedes loss and provider policy: no evaluator answered or audit is due.
		var workspaceRecovery *WorkspaceResultRecoveryError
		if errors.As(err, &workspaceRecovery) {
			return err
		}
		if loss := r.finalizer.Check(ctx, err); loss != nil {
			return loss
		}
		var progress *ProgressReportError
		if errors.As(err, &progress) {
			return err
		}
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return err
			}
			// A held refusal precedes unavailability policy: it is never waived.
			var blocked *GateInvocationBlockedError
			if errors.As(err, &blocked) {
				return r.handleBlockedGate(ctx, blocked, attempt)
			}
			proceed, dispositionErr := r.handleUnavailableGate(ctx, err, attempt)
			if dispositionErr != nil {
				return dispositionErr
			}
			if !proceed {
				return &HandledRunError{Reason: EscalationReasonGateUnavailable}
			}
			gateResult = &gate.RunResult{Accepted: true}
		} else if err := r.recordGateVerdict(ctx, gateResult, attempt); err != nil {
			return err
		}

		r.mu.Lock()
		r.gateHistory = append(r.gateHistory, *gateResult)
		r.mu.Unlock()

		// Record metrics for each gate result in this evaluation
		r.recordGateMetrics(ctx, gateResult, attempt+1, gateDuration)

		if gateResult.Accepted {
			// Checkpoint the passed gate state before accepting.
			r.saveCheckpoint(ctx, output)

			// Accept
			r.transition(StateAccept)

			// Verify no credential leaks before reporting success.
			// If credentials leaked into workspace files, fail the task
			// instead of completing it — this ensures leaked secrets are
			// never silently shipped as a "successful" result.
			if err := r.verifyCredentials(); err != nil {
				if loss := r.finalizer.Check(ctx, nil); loss != nil {
					return loss
				}
				slog.Error("CRITICAL: credential leak detected, failing task instead of completing",
					"task_id", r.lease.TaskID, "error", err)
				r.transition(StateFailed)
				return r.finalizer.fail(ctx, fmt.Sprintf("CREDENTIAL_LEAK: %s", err.Error()), "CREDENTIAL_LEAK")
			}

			r.mu.RLock()
			revCount := r.revisionBudget.Used()
			r.mu.RUnlock()
			metrics := r.buildMetrics()
			if loss := r.finalizer.Check(ctx, nil); loss != nil {
				return loss
			}
			leaseRef := ProvisionOptsFromLease(r.lease).Lease
			if !providerReported {
				if err := ReconcileWorkspaceResult(ctx, r.provisioner, workspace, leaseRef); err != nil {
					return err
				}
			}
			if err := CheckExternalEffectsSettled(ctx, workspace, leaseRef); err != nil {
				return err
			}
			result := RunResult{
				Completion:    &CompletionSummary{GateEvaluations: &metrics.GateEvaluations, Revisions: &revCount, Disposition: metrics.Disposition},
				Success:       true,
				GateResults:   gateResult.Results,
				Artifacts:     output.Artifacts,
				RevisionCount: revCount,
				Metrics:       metrics,
			}
			if !providerReported {
				if err := CaptureCompletionWorkspaceResult(ctx, workspace, leaseRef, &result); err != nil {
					return err
				}
				if managed && result.WorkspaceResultRef == nil {
					rootDir := ""
					if workspace != nil {
						rootDir = workspace.RootDir
					}
					return &WorkspaceResultRecoveryError{RootDir: rootDir, Err: errors.New("managed result reference unavailable")}
				}
				if err := PublishFleetResult(ctx, r.provisioner, workspace, &result); err != nil {
					var publication *FleetGitPublicationError
					if !errors.As(err, &publication) {
						return err
					}
					if loss := r.finalizer.Check(ctx, err); loss != nil {
						return loss
					}
					r.transition(StateFailed)
					return r.finalizer.Finalize(ctx, Finalization{Payload: TerminalPayload{Kind: TerminalReportFail, Reason: publication.Reason()}, AcceptedResult: errors.Join(&HandledRunError{Reason: publication.Err.Code}, publication)})
				}
			}
			result.ExecutionEvidence, err = ExecutionEvidenceCollectorFromContext(ctx).Build(r.finalizer.TerminalOutcomeLatch().Binding())
			if err != nil {
				return err
			}
			result.Duration = time.Since(start)
			result.Output = stageOutputString(output.Data)
			r.transition(StateReport)
			return r.finalizer.Finalize(ctx, Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete, Result: result}})
		}

		r.mu.RLock()
		classifier := r.escalationClassifier
		r.mu.RUnlock()
		name, findings, annotations := rejectionEvidence(gateResult, r.lease.Contract.GateNames)
		if escalationRequested(classifier, findings, annotations) {
			r.transition(StateReject)
			r.mu.Lock()
			r.lastFindings = findings
			r.lastGateName = name
			outputCopy := output
			r.lastOutput = &outputCopy
			r.mu.Unlock()
			prompt := GateReviewPrompt(ctx, EscalationPromptInput{Gate: name, Findings: findings}, annotations, classifier)
			metadata := map[string]string{
				"gate_name":      name,
				"worktree_path":  workspace.RootDir,
				"workflow_state": string(StateReject),
			}
			return r.escalateForHumanReview(ctx, EscalationReasonHumanReviewRequest, prompt.Question, prompt.Options, prompt.Metadata(metadata, EscalationReasonHumanReviewRequest))
		}

		// Keep acknowledged rejection findings for the next admitted rerun.
		r.mu.Lock()
		r.lastFindings = findings
		r.lastGateName = name
		outputCopy := output
		r.lastOutput = &outputCopy
		r.mu.Unlock()

		if !r.revisionBudget.CanRerun() {
			r.transition(StateReject)
			metadata := map[string]string{
				"gate_name":     name,
				"worktree_path": workspace.RootDir,
			}
			return r.escalateForHumanReview(ctx, EscalationReasonBudgetExhausted, "", nil, metadata)
		}

		// Loop back to execute with remaining budget
		r.mu.RLock()
		// Progress names the planned next revision; usage changes only at admission.
		rev := r.revisionBudget.Used() + 1
		r.mu.RUnlock()
		pct := NormalizeProgressPercent(revisionProgressPercent(rev, r.revisionBudget.Limit()))
		r.setLastReportedPct(pct)
		if err := ReportProgress(ctx, r.taskSource, r.lease.LeaseToken, pct,
			fmt.Sprintf("revision %d/%d after gate rejection", rev, r.lease.Contract.RevisionBudget)); err != nil {
			return err
		}
	}
}

// revisionProgressPercent maps the current revision count against the revision
// budget to a 0-100 progress percentage for reporting. The denominator
// (budget+1) is floored at 1 so a zero or negative RevisionBudget — which a
// misconfigured contract can supply — can never cause a divide-by-zero panic
// or a nonsensical negative percentage. With budget<=0 every revision reports
// as 100% (the single permitted attempt is the whole budget).
func revisionProgressPercent(rev, budget int) int {
	denom := budget + 1
	if denom < 1 {
		denom = 1
	}
	return rev * 100 / denom
}

func (r *RunnerRuntime) escalateForHumanReview(ctx context.Context, reason, question string, options []string, metadata map[string]string) error {
	return r.escalate(ctx, reason, question, options, metadata, false)
}

// escalate reports one escalation; retainCheckpoint keeps the checkpoint
// after the report is accepted.
func (r *RunnerRuntime) escalate(ctx context.Context, reason, question string, options []string, metadata map[string]string, retainCheckpoint bool) error {
	r.ensureFinalizer(ctx)
	event := r.buildEscalationEvent(ctx, reason)
	if reason == EscalationReasonBudgetExhausted && question == "" {
		r.mu.RLock()
		in := EscalationPromptInput{Source: GatePrompt, Reason: reason, Gate: r.lastGateName, Findings: r.lastFindings, Used: r.revisionBudget.Used(), Limit: r.revisionBudget.Limit(), Engine: r.lease.RequiredEngine, Model: r.lease.Contract.Model}
		r.mu.RUnlock()
		p := BuildEscalationPrompt(ctx, in)
		question, options, metadata = p.Question, p.Options, p.Metadata(metadata, reason)
		metadata["gate_name"] = in.Gate
	}
	event.Question = question
	event.Options = append([]string{}, options...)
	// Caller metadata adds path-specific keys, but the lease is the single
	// source for engine/model: the worker funnel lets the lease win the same
	// way, so a caller key can never misattribute the escalated run.
	if event.Metadata == nil {
		event.Metadata = map[string]string{}
	}
	for k, v := range metadata {
		if k == "engine" || k == "model" {
			continue
		}
		event.Metadata[k] = v
	}
	r.transition(StateReport)
	return r.finalizer.Finalize(ctx, Finalization{Payload: TerminalPayload{Kind: TerminalReportEscalate, Event: event}, AcceptedResult: &HandledRunError{Reason: reason}, RetainCheckpoint: retainCheckpoint})
}

// handleExecutionTimeout selects the existing handled timeout classification.
func (r *RunnerRuntime) handleExecutionTimeout(ctx context.Context) error {
	r.ensureFinalizer(ctx)
	r.transition(StateFailed)
	return r.finalizer.timeout(ctx, EffectiveExecutionTimeout(r.lease))
}

// SetTerminalAdmission installs the execution owner's terminal admission contract.
// Configure it before Run.
func (r *RunnerRuntime) SetTerminalAdmission(admission TerminalAdmission) {
	r.terminalAdmission = admission
}

func (r *RunnerRuntime) ensureFinalizer(ctx context.Context) {
	if r.finalizer != nil {
		return
	}
	r.workspaceRecovery = NewWorkspaceRecoveryState(r.checkpointStore != nil)
	r.finalizer = NewRunFinalizer(ctx, RunFinalizerConfig{Lease: r.lease, Source: r.taskSource, Admission: r.terminalAdmission, Provisioner: r.provisioner, Checkpoints: r.checkpointStore, Recovery: r.workspaceRecovery, CleanupPhase: func() { r.transition(StateCleanup) }, ReportPhase: func() { r.transition(StateReport) }})
	r.finalizer.SetWorkspace(r.workspace)
}
