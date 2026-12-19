package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

// WorkflowRunner drives a task through a multi-stage process definition.
// It iterates through states, executing engine actions and gate evaluations
// at each stage, until it reaches the target state or escalates.
// OmegaQuerier provides engine omega data for escalation decisions.
type OmegaQuerier interface {
	GetEngineOmegaAtGate(ctx context.Context, engine, gateName string) (omega float64, stable bool)
}

// DefaultOmegaEscalationThreshold is the omega above which an engine is
// considered too weak and should be escalated immediately.
const DefaultOmegaEscalationThreshold = 0.5

// WorkflowTerminalFailureReason is the domain-neutral Fail reason for a run
// whose final state is a failure-kind terminal. The state name is appended as
// "<reason>: <state>"; core never interprets the name itself.
const WorkflowTerminalFailureReason = "WORKFLOW_TERMINAL_FAILURE"

type WorkflowRunner struct {
	gateContextValidator       GateContextValidator
	gateContextChecks          []func(context.Context) error
	gateContextObserved        map[int]bool
	rangePlan                  *WorkflowRangePlan
	artifactHooks              executor.ArtifactHooks
	stageIdentityResolver      StageIdentityResolver
	stageBaseline              *executor.TaskLease
	stateStarted               bool
	runStates                  executor.RunStateStore
	executionSettingsVersion   int
	placementProfile           executor.PlacementExecutionProfile
	managedWorkspace           bool // captured before lease wrappers erase the factory capability
	workspaceRecovery          *executor.WorkspaceRecoveryState
	invocations                *executor.GateInvocationLedger // this run's gate invocation identities
	completion                 *workflowCompletion
	completionEvidenceQuestion func(context.Context) (string, error)
	revisionBudget             *executor.RevisionBudget
	pendingRevision            *workStageAttemptState
	lastRejectedGate           executor.GateEvaluationRecord
	lastRejectedRoute          gateDisputeRoute
	dispute                    workflowDispute
	lastWorkOutput             *gate.StageOutput
	finalizer                  *executor.RunFinalizer
	reporter                   executor.TaskSource
	engineFactory              EngineFactory
	provisioner                executor.Provisioner
	gateRunner                 executor.GateRunnerIface
	classifier                 gate.ViolationClassifier // optional, set via SetClassifier
	policy                     RetryPolicyProvider      // optional, set via SetRetryPolicyProvider; nil means use defaultRetryPolicyProvider
	omegaQuerier               OmegaQuerier
	omegaThreshold             float64
	dehydrator                 executor.Dehydrator                        // optional, set via SetDehydrator for cloud workers
	workspaceDehydrator        executor.WorkspaceDehydrator               // optional, set via SetWorkspaceDehydrator for checkpoint workspace upload
	checkpointStore            executor.CheckpointStore                   // optional, set via SetCheckpointStore for durable resume
	gateRetryMax               int                                        // max retries for gate timeout; 0 uses default
	gateRetryBaseDelay         time.Duration                              // base backoff delay for gate retries; 0 uses default
	retryWaitFunc              func(context.Context, time.Duration) error // injectable for testing
	promptObservation          *promptObservation
	promptCtxExtractor         PromptContextExtractor // optional, set via SetPromptContextExtractor; nil uses the neutral default
}

// NewWorkflowRunner creates a WorkflowRunner with the given dependencies.
func NewWorkflowRunner(
	reporter executor.TaskSource,
	engineFactory EngineFactory,
	provisioner executor.Provisioner,
	gateRunner executor.GateRunnerIface,
) *WorkflowRunner {
	_, managed := provisioner.(executor.LeaseWorkspaceProvisioner)
	return &WorkflowRunner{
		managedWorkspace: managed,
		reporter:         reporter,
		engineFactory:    engineFactory,
		provisioner:      provisioner,
		gateRunner:       gateRunner,
	}
}

// SetClassifier sets an optional ViolationClassifier that enriches gate
// evaluation records with canonical violation categories.
func (w *WorkflowRunner) SetClassifier(c gate.ViolationClassifier) {
	w.classifier = c
}

// SetPromptContextExtractor injects the plugin-supplied extractor that knows
// the active provider's task-spec field layout. When unset, the runner uses
// the neutral defaultPromptContextExtractor (nested "task" envelope only) so
// the "core has no domain" baseline holds. The host wires the active plugin's
// extractor (routed over the daemon stdio protocol) during bootstrap.
func (w *WorkflowRunner) SetPromptContextExtractor(e PromptContextExtractor) {
	w.promptCtxExtractor = e
}

// promptExtractor returns the configured extractor or the neutral default when
// the runner is nil or none is set. Always returns a non-nil value.
func (w *WorkflowRunner) promptExtractor() PromptContextExtractor {
	if w != nil && w.promptCtxExtractor != nil {
		return w.promptCtxExtractor
	}
	return defaultPromptContextExtractor{}
}

// SetRetryPolicyProvider sets the plugin-supplied policy provider that
// classifies violations into auto-fix vs escalate groups and supplies
// human-decision prompts. When unset, the runner uses defaultRetryPolicyProvider
// (every violation is auto-fix; never escalate). Plugins register their
// own provider during bootstrap.
func (w *WorkflowRunner) SetRetryPolicyProvider(p RetryPolicyProvider) {
	w.policy = p
}

// retryPolicy returns the configured policy provider or the trivially
// permissive default when none is set. Always returns a non-nil value
// so callers can dereference without checking.
func (w *WorkflowRunner) retryPolicy() RetryPolicyProvider {
	if w.policy != nil {
		return w.policy
	}
	return defaultRetryPolicyProvider{}
}

// SetOmegaQuerier sets the omega data source for escalation decisions.
func (w *WorkflowRunner) SetOmegaQuerier(q OmegaQuerier) {
	w.omegaQuerier = q
}

// SetOmegaThreshold overrides the default omega escalation threshold.
func (w *WorkflowRunner) SetOmegaThreshold(threshold float64) {
	w.omegaThreshold = threshold
}

// SetDehydrator configures an optional Dehydrator that captures workspace
// state before a cloud worker exits on a process-defined escalation state. When set, the
// WorkflowRunner calls Dehydrate() and includes the resulting payload in
// the EscalationEvent. Local workers leave this nil (no dehydration needed).
func (w *WorkflowRunner) SetDehydrator(d executor.Dehydrator) {
	w.dehydrator = d
}

// SetWorkspaceDehydrator injects a WorkspaceDehydrator for uploading workspace
// tarballs to durable storage during checkpoint save. Must be called before RunWorkflow.
func (w *WorkflowRunner) SetWorkspaceDehydrator(d executor.WorkspaceDehydrator) {
	w.workspaceDehydrator = d
}

func (w *WorkflowRunner) getOmegaThreshold() float64 {
	if w.omegaThreshold > 0 {
		return w.omegaThreshold
	}
	return DefaultOmegaEscalationThreshold
}

// RunWorkflow drives the task through the process definition from start to
// target state. It provisions a workspace once, then iterates through states
// executing engines and evaluating gates as needed. Each engine execution is
// bounded by lease.Contract.ExecutionTimeout; an execution the cap stopped is
// reported once as Fail with executor.ExecutionTimeoutReason and returns an
// ExecutionTimeoutError. The final state's declared terminal_kind decides the
// outcome: a failure-kind terminal reports Fail and returns HandledRunError,
// while a success-kind (or non-failure) final state reports Complete. Nil means
// accepted Complete.
// HandledRunError (or ExecutionTimeoutError) means accepted non-success reporting;
// do not report again. TerminalReportError wraps a refused report's cause and
// preserves available checkpoint/workspace material; match it before context
// errors and do not issue secondary Fail or Escalate. Audit recovery also
// preserves the workspace without reporting. Remaining errors are cancellation,
// invalid input, or infrastructure failures for the embedding worker to handle.
// A partial provisioning allocation is reported as Fail before cleanup. An
// accepted report returns HandledRunError; refusal, interruption or loss retains
// the allocation. Standalone callers must not report or clean it a second time.
// Accepted escalation (a human-review pause, budget exhaustion, or unavailable-
// escalate) returns a non-nil HandledRunError. An embedder that maps Run's error
// to a process exit code must treat HandledRunError as handled, not crashed.
func (w *WorkflowRunner) RunWorkflow(ctx context.Context, lease *executor.TaskLease) error {
	return w.runWithFinalizer(ctx, lease, w.newFinalizer(ctx, lease))
}
func (w *WorkflowRunner) newFinalizer(ctx context.Context, lease *executor.TaskLease) *executor.RunFinalizer {
	var admission executor.TerminalAdmission
	if h, ok := ctx.Value(leaseHandleKey{}).(*LeaseHandle); ok {
		admission = h
	}
	return executor.NewRunFinalizer(ctx, executor.RunFinalizerConfig{Lease: *lease, Source: w.reporter, Admission: admission, Provisioner: w.provisioner, Checkpoints: w.checkpointStore})
}
func (w *WorkflowRunner) runWithFinalizer(ctx context.Context, lease *executor.TaskLease, finalizer *executor.RunFinalizer) (runErr error) {
	run := *w
	if run.placementProfile == (executor.PlacementExecutionProfile{}) {
		run.placementProfile, _ = executor.BuiltinPlacementExecutionProfile(lease.Run.Placement)
	}
	run.revisionBudget = executor.NewRevisionBudget(lease.Contract.RevisionBudget)
	run.completion = &workflowCompletion{budget: run.revisionBudget}
	run.promptObservation = nil
	run.gateContextChecks = nil
	run.gateContextObserved = nil
	run.pendingRevision = nil
	run.lastRejectedGate = executor.GateEvaluationRecord{}
	run.lastRejectedRoute = gateDisputeRoute{}
	run.dispute = workflowDispute{}
	run.lastWorkOutput = nil
	run.finalizer = finalizer
	run.workspaceRecovery = finalizer.WorkspaceRecoveryState()
	run.invocations = executor.NewGateInvocationLedger(nil)
	ctx = finalizer.Context(ctx)
	defer func() { runErr = finalizer.FinishRun(ctx, runErr) }()
	if err := finalizer.SetStatePreparation(func(ctx context.Context, request executor.Finalization) error {
		return run.prepareTerminalRunState(ctx, lease, request)
	}); err != nil {
		return &executor.RunStateRecoveryError{Err: err}
	}
	return run.runWorkflow(ctx, lease)
}
func (w *WorkflowRunner) runWorkflow(ctx context.Context, lease *executor.TaskLease) (runErr error) {
	providerReported := executor.UsesProviderReportedCompletion(ctx)
	mode, err := executionAdmission(*lease, w.executionSettingsVersion, w.placementProfile)
	if err != nil {
		return err
	}
	if err := w.finalizer.Check(ctx, nil); err != nil {
		return err
	}
	if lease.Workflow == nil {
		return fmt.Errorf("lease for task %s has no workflow spec", lease.TaskID)
	}
	// Inline bytes are the frozen admission definition. Once the provider has
	// bound the baseline engine, model validation must precede provisioning.
	if mode == executor.ExecutionStaged && lease.Workflow.ProcessYAML != "" {
		def, err := resolveProcessDefinition(ctx, "", lease.Workflow)
		if err != nil {
			return fmt.Errorf("resolve process: %w", err)
		}
		if err := w.checkStageModels(ctx, lease, def); err != nil {
			return err
		}
	}
	if lease.ParkedStart != nil {
		if w.rangePlan != nil || !w.managedWorkspace {
			return executor.ErrContinuityBindingMismatch
		}
		if err := lease.ParkedStart.Validate(*lease); err != nil {
			return err
		}
	}
	if err := w.admitWorkflowRange(ctx, lease); err != nil {
		return err
	}
	workspace, err := w.provisioner.Provision(ctx, executor.ProvisionOptsFromLease(*lease))
	w.finalizer.SetWorkspace(workspace)
	if err != nil {
		err = &executor.WorkspaceProvisionError{Err: fmt.Errorf("provision workspace: %w", err)}
		if loss := w.finalizer.Check(ctx, err); loss != nil {
			return loss
		}
		if workspace != nil {
			reason := workflowFailureReason(err)
			return w.finalizer.Finalize(ctx, executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: reason}, CleanupErrorsFatal: true, AcceptedResult: errors.Join(&executor.HandledRunError{Reason: reason}, err)})
		}
		return err
	}

	releaseRoot, err := executor.ObserveProvisionedRoot(ctx, workspace)
	if err != nil {
		return &executor.WorkspaceProvisionError{Err: err}
	}
	defer releaseRoot()

	if err := executor.ValidateWorkspaceReadiness(ctx, workspace, executor.ProvisionOptsFromLease(*lease).Lease, w.managedWorkspace); err != nil {
		return &executor.WorkspaceProvisionError{Err: err}
	}

	// Parse the process definition after provisioning so loader resolution
	// uses the actual workspace/project root.
	def, err := resolveProcessDefinition(ctx, workspace.RootDir, lease.Workflow)
	if err != nil {
		return fmt.Errorf("resolve process: %w", err)
	}

	current, target, err := w.workflowCursor(lease, def)
	if err != nil {
		return err
	}
	if w.placementProfile == (executor.PlacementExecutionProfile{}) {
		mode, err = executor.ExecutionModeForPlacement(lease.Run.Placement, def, lease.Contract, current, target)
	} else {
		mode, err = executor.ExecutionModeWithProfile(w.placementProfile, def, lease.Contract, executor.ExecutionPlacementBounds{StartState: current, TargetState: target})
	}
	if err != nil {
		return err
	}
	// Name-only compatibility needs the provisioned root to load its definition.
	// Check it before any stage, session or engine effect, without reloading it
	// against a different root or weakening the inline preflight guarantee.
	if mode == executor.ExecutionStaged && lease.Workflow.ProcessYAML == "" {
		if err := w.checkStageModels(ctx, lease, def); err != nil {
			return err
		}
	}
	if lease.ParkedStart != nil {
		if err := w.admitParked(ctx, lease, workspace, def, current, mode); err != nil {
			return &executor.RunStateRecoveryError{Err: err}
		}
	}
	if err := w.observeWorkerGateContext(ctx, def, current, target, mode); err != nil {
		return err
	}
	if err := w.preflightArtifacts(ctx, def, current, target); err != nil {
		return w.artifactStageError(ctx, lease, workspace, current, err)
	}
	if err := w.observePromptCapabilities(ctx, def, workspace, lease); err != nil {
		return err
	}

	// Create state machine.
	sm := process.NewStateMachine(def)
	workStates := def.WorkStates()
	observations := executor.ExecutionEvidenceCollectorFromContext(ctx)
	if observations != nil {
		stages, err := executor.RequiredAdmissionStages(def, current, target)
		if err != nil {
			return err
		}
		for _, stage := range stages {
			if workStates[stage.Name] && stage.Name != target {
				observations.Require(stage.Name)
			}
		}
	}

	slog.Info("workflow starting",
		"task_id", lease.TaskID,
		"process", def.Name,
		"start", current,
		"target", target,
	)

	executor.RecordRunStart(ctx)

	var engine executor.RuntimeEngine
	if mode == executor.ExecutionLegacy {
		engine, err = w.engineFactory(lease.RequiredEngine)
		if err != nil {
			return fmt.Errorf("create engine: %w", err)
		}
		stop := executor.StopRunOutput(ctx, executor.StartOutputFlushLoop(ctx, lease.LeaseToken, engine, w.reporter, executor.OutputFlushInterval))
		w.finalizer.SetOutputStop(stop)
		defer stop()
	} else {
		baseline := *lease
		w.stageBaseline = &baseline
	}

	// Inject decision context into the task spec when resuming after
	// a process-defined escalation state. This prepends the human's answer(s) as structured
	// context so the engine receives the resolved decision(s).
	if len(lease.ResumeDecisions) > 0 {
		lease = injectResumeDecisions(lease)
		slog.Info("injected decision context into task spec",
			"task_id", lease.TaskID,
			"decisions", len(lease.ResumeDecisions),
		)
	}

	stageNum := 0

	// reportProgress emits a structured JSON progress message so the
	// backend status endpoint can extract workflow_state.
	// The percentage is clamped to [0, 99] during the state loop;
	// 100 is reserved for actual completion to avoid backend 400 errors
	// when revision loops push stageNum beyond 10.
	reportProgress := func(state string, pct int) error {
		if pct > 99 {
			pct = 99
		}
		if pct < 0 {
			pct = 0
		}
		progressMsg, _ := json.Marshal(map[string]string{
			"workflow_state": state,
			"target_state":   target,
			"process":        def.Name,
		})
		return executor.ReportProgress(ctx, w.reporter, lease.LeaseToken, pct, string(progressMsg))
	}

	var finalRequest executor.Finalization
	prepareFinal := func(from, state string, pct int) error {
		final := state == target || def.States[state].Terminal
		handler := stateEscalationHandler(def, state)
		if from == "" {
			handler = ""
		}
		if !final && handler == "" {
			return nil
		}
		payload := executor.TerminalPayload{Kind: executor.TerminalReportComplete, Result: executor.RunResult{Success: true, RevisionCount: w.revisionBudget.Used(), Completion: w.completion.summary()}}
		if def.States[state].Terminal && def.States[state].TerminalKind == process.TerminalKindFailure {
			payload = executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: fmt.Sprintf("%s: %s", WorkflowTerminalFailureReason, state)}
		}
		if handler != "" {
			event, err := w.buildHumanReviewEvent(ctx, lease, workspace, state, handler, strings.ToUpper(handler), buildStateEscalationQuestion(def, state, lease, workspace), nil, buildStateEscalationMetadata(state, handler, workspace))
			if err != nil {
				return err
			}
			payload = executor.TerminalPayload{Kind: executor.TerminalReportEscalate, Event: event}
		}
		if payload.Kind == executor.TerminalReportComplete {
			if len(w.dispute.request.Disputes) != 0 {
				return w.escalateDispute(ctx, lease, workspace, def, from, "", state)
			}
			leaseRef := executor.ProvisionOptsFromLease(*lease).Lease
			if !providerReported {
				if err := executor.ReconcileWorkspaceResult(ctx, w.provisioner, workspace, leaseRef); err != nil {
					return err
				}
			}
			if err := executor.CheckExternalEffectsSettled(ctx, workspace, leaseRef); err != nil {
				return err
			}
			missingEvidence := requiresCompletionEvidence(w.rangePlan == nil && len(def.GateBindings) != 0, w.completion.evaluatedPass)
			if missingEvidence && workspace.IsBuiltinTmpdirAllocation() {
				return w.escalateMissingCompletionEvidence(ctx, lease, workspace, def, from)
			}
			if !providerReported {
				err := executor.CaptureCompletionWorkspaceResult(ctx, workspace, leaseRef, &payload.Result)
				ref := payload.Result.WorkspaceResultRef
				if err == nil && w.managedWorkspace && ref == nil {
					err = &executor.WorkspaceResultRecoveryError{RootDir: workspace.RootDir, Err: errors.New("managed workspace result identity is missing")}
				}
				if err != nil {
					slog.Error("workspace result recovery required", "workspace", workspace.RootDir, "error", err)
					return err
				}
				candidate := w.completion.noChangeCandidate
				payload.Result.NoChange = ref != nil && candidate != nil && *ref == *candidate
				payload.Result.GateResults = w.completion.resultGateEvidence(ref)
			}
			if missingEvidence {
				return w.escalateMissingCompletionEvidence(ctx, lease, workspace, def, from)
			}
			if !providerReported {
				if err := executor.PublishFleetResult(ctx, w.provisioner, workspace, &payload.Result); err != nil {
					return err
				}
			}
			evidence, err := observations.Build(w.finalizer.TerminalOutcomeLatch().Binding())
			if err != nil {
				return err
			}
			payload.Result.ExecutionEvidence = evidence
		}
		progressMessage, _ := json.Marshal(map[string]string{"workflow_state": state, "target_state": target, "process": def.Name})
		var prepareErr error
		classification := error(nil)
		if payload.Kind == executor.TerminalReportFail {
			classification = &executor.HandledRunError{Reason: WorkflowTerminalFailureReason}
		}
		if payload.Kind == executor.TerminalReportEscalate {
			classification = &executor.HandledRunError{Reason: "state escalation"}
		}
		finalRequest = executor.Finalization{Payload: payload, AcceptedResult: classification, Entry: &executor.TerminalEntry{From: from, State: state}, Progress: &executor.TerminalProgress{Percentage: min(max(pct, 0), 99), Message: string(progressMessage)}, NotificationFailure: &executor.TerminalNotificationFailure{ReasonPrefix: "PROGRESS_REPORT_"}}
		ctx, prepareErr = w.finalizer.Prepare(ctx, finalRequest)
		return prepareErr
	}
	if err := prepareFinal("", current, 0); err != nil {
		return err
	}
	// Run start is distinct from a traversed edge, including a terminal start.
	enter := func(from, state string) error {
		if err := w.checkRangeEntry(ctx, lease, workspace, def, from, state); err != nil {
			return err
		}
		return executor.ReportWorkflowState(ctx, w.reporter, lease.LeaseToken, from, state)
	}
	if err := enter("", current); err != nil {
		return err
	}

	// State loop.
	for current != target {
		if err := w.observeWorkerGateContext(ctx, def, current, target, mode); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		slog.Info("workflow at state", "task_id", lease.TaskID, "state", current, "target", target)

		// Safety: if we've reached any terminal state, stop even if it's
		// not the exact target. Prevents infinite loops from map ordering.
		if s, ok := def.States[current]; ok && s.Terminal {
			slog.Info("workflow reached terminal state", "task_id", lease.TaskID, "state", current)
			break
		}

		// Report progress at the start of each state.
		stageNum++
		if err := reportProgress(current, stageNum*10); err != nil {
			return err
		}

		entryFrom := current
		if workStates[current] {
			// Every workflow execution gets a scope fence, and the active state's
			// prompt template is folded into the same task description preamble.
			template := w.selectedStatePrompt(def, current)
			activeLease := w.augmentLeaseForWorkflowPrompt(lease, interpolateStatePrompt(template, lease, workspace))
			slog.Info("augmented lease with workflow prompt", "task_id", lease.TaskID, "state", current)

			// Work state: run engine, then evaluate any downstream gate.
			// The gate may be on the direct transition or one level ahead.
			gateNames, gateFrom, gateTo, hasGate := selectWorkflowWorkGate(def, sm, w.rangePlan, current, mode)

			if hasGate {
				// Run engine+gate loop with revision support. Gates run in YAML
				// order — list cheap deterministic gates first to avoid wasted
				// LLM calls on code that doesn't build.
				lastPct := stageNum * 10
				if lastPct > 99 {
					lastPct = 99
				}
				if lastPct < 0 {
					lastPct = 0
				}
				succeeded, newState, _, err := w.runWorkStage(ctx, engine, activeLease, workspace, def, sm, current, gateFrom, gateTo, gateNames, lastPct, enter)
				if err != nil {
					return err
				}
				if !succeeded {
					return &executor.HandledRunError{Reason: "workflow escalated"}
				}
				entryFrom = gateFrom
				if w.pendingRevision != nil && w.pendingRevision.gateTo == newState {
					entryFrom = current
				}
				current = newState
			} else {
				// Work state with no downstream gate — just run engine and advance.
				// Bound this single execution by the contract's execution_timeout,
				// releasing the attempt context the moment the engine returns.
				out, execErr := w.executeArtifactWorkAttempt(ctx, engine, activeLease, workspace, def, current, "", 0)
				if execErr != nil {
					return execErr
				}
				next, ok := selectWorkflowSuccessor(def, sm, w.rangePlan, current, target)
				if route, yes := out.Data.(executor.ArtifactStageOutput); yes && route.Receipt.NextState != "" {
					next, ok = route.Receipt.NextState, true
				}
				if !ok {
					return fmt.Errorf("no valid transition from state %q", current)
				}
				current = next
			}
		} else {
			// Non-work state: check for auto-gate before transitioning.
			next, ok := selectWorkflowSuccessor(def, sm, w.rangePlan, current, target)
			if !ok {
				return fmt.Errorf("no valid transition from state %q toward %q", current, target)
			}

			// Check if there's an auto gate on this transition.
			rejected := false
			indexes, err := automaticBindings(def, current, next, w.rangePlan)
			if err != nil {
				return err
			}
			for _, idx := range indexes {
				gb := def.GateBindings[idx]
				plan, err := w.observeGateEdge(ctx, def, lease, current, []int{idx}, []string{gb.Gate})
				if err != nil {
					return err
				}
				slog.Info("evaluating auto gate",
					"task_id", lease.TaskID,
					"gate", gb.Gate,
					"from", current,
					"to", next,
				)
				input, captureErr := w.captureWorkflowGateInput(ctx, lease, workspace)
				if captureErr != nil {
					return captureErr
				}
				routeCtx := observeGateRoute(ctx, gb.Gate)
				gateCtx := w.dispute.gateContext(routeCtx, current, next, gb.Gate)
				result, gErr := w.dispatchGate(gateCtx, lease, workspace, current, gb.Gate, gate.StageOutput{Data: input.forBinding(plan.bindings[0])}, nil, 0, plan)
				var blocked *executor.GateInvocationBlockedError
				if errors.As(gErr, &blocked) {
					return w.handleBlockedGate(ctx, lease, workspace, current, current, next, 0, blocked)
				}
				if gErr != nil {
					if gate.ClassifyEvaluationError(ctx, gErr) == "" {
						if err := w.recordWorkflowGateError(ctx, lease, current, next, gb.Gate, 0, gErr); err != nil {
							return err
						}
						if w.dispute.requiresEscalation() {
							return w.escalateDispute(ctx, lease, workspace, def, current, "", next)
						}
						return fmt.Errorf("auto gate %q at %q->%q: %w", gb.Gate, current, next, gErr)
					}
					disposition, err := w.handleUnavailable(ctx, lease, workspace, def, "", current, next, gb.Gate, 0, gErr)
					if err != nil {
						return err
					}
					if disposition.terminal {
						return &executor.HandledRunError{Reason: "gate unavailable"}
					}
					if w.rangePlan != nil {
						continue
					}
					break // Preserve full-run first-matching auto-binding semantics.
				}

				if err := w.recordWorkflowGateEvaluation(routeCtx, lease, current, next, gb.Gate, 0, result, input.WorkspaceSnapshot); err != nil {
					return err
				}
				gateOutput := gate.StageOutput{Data: input.forBinding(plan.bindings[0])}
				w.persistDisputeGuardClear(ctx, lease, workspace, nil, gateOutput, 0, plan)
				if w.dispute.requiresEscalation() {
					return w.escalateDispute(ctx, lease, workspace, def, current, "", next)
				}
				if w.dispute.resolved {
					w.dispute.resolve()
				}

				if result.Accepted {
					if candidate := validatedNoChangeCandidate(input, result.Results); candidate != nil {
						w.completion.noChangeCandidate = candidate
					}
				}
				if !result.Accepted {
					w.completion.noChangeCandidate = nil
					slog.Warn("auto gate rejected, returning to previous work state",
						"task_id", lease.TaskID,
						"gate", gb.Gate,
						"violations", len(result.Violations),
					)
					prev := selectWorkflowPredecessor(def, workStates, w.rangePlan, current)
					if err := w.checkRangeEntry(ctx, lease, workspace, def, current, prev); err != nil {
						return err
					}
					if prev == "" {
						return fmt.Errorf("auto gate %q rejected at %q->%q but no previous work state found", gb.Gate, current, next)
					}
					policy := w.retryPolicy()
					autoFix, autoAnnotations, human, humanAnnotations := policy.Partition(gb.Gate, result.Violations, result.Annotations)
					if len(human) > 0 {
						_, err := w.escalateGateViolations(ctx, lease, workspace, def, prev, current, next, gb.Gate, policy, autoFix, autoAnnotations, human, humanAnnotations)
						if err != nil {
							return err
						}
						return &executor.HandledRunError{Reason: "workflow escalated"}
					}
					if !w.revisionBudget.CanRerun() {
						return w.handleBudgetExhaustion(ctx, lease, workspace, def, prev, current, next, gb.Gate, 1)
					}
					w.pendingRevision = &workStageAttemptState{
						lastFindings:    append([]gate.Violation(nil), result.Violations...),
						findingRefs:     findingRefsForRejection(w.lastRejectedGate, result.Violations),
						lastAnnotations: append([]any(nil), result.Annotations...),
						lastGateName:    gb.Gate, lastOutput: w.lastWorkOutput,
						gateFrom: current, gateTo: next, evaluationAttempt: 1,
					}
					current = prev
					rejected = true
				}
				if w.rangePlan == nil || rejected {
					break
				}
			}

			if !rejected {
				current = next
			}
		}

		if err := prepareFinal(entryFrom, current, (stageNum+1)*10); err != nil {
			return err
		}
		if err := enter(entryFrom, current); err != nil {
			return err
		}

		// Report progress after state transition.
		stageNum++
		if err := reportProgress(current, stageNum*10); err != nil {
			return err
		}

		if handler := stateEscalationHandler(def, current); handler != "" {
			return w.finalizer.Finalize(ctx, finalRequest)
		}
	}

	if finalRequest.Payload.Kind == "" {
		return fmt.Errorf("workflow final state %q was not prepared", current)
	}
	result := w.finalizer.Finalize(ctx, finalRequest)
	if result == nil {
		fields := []any{"task_id", lease.TaskID, "final_state", current}
		if completion := finalRequest.Payload.Result.Completion; completion != nil {
			fields = append(fields, "unavailable_gates", completion.UnavailableGates)
		}
		slog.Info("workflow completed", fields...)
	}
	return result
}

// refuseUnknownWorkflowState fails closed when a non-empty cursor is not a
// state in the resolved process. Empty is not an error: callers substitute the
// process initial state before this check. role is "start" or "target".
func refuseUnknownWorkflowState(taskID string, def *process.ProcessDefinition, state, role string) error {
	if state == "" || def == nil {
		return nil
	}
	if _, ok := def.States[state]; ok {
		return nil
	}
	return fmt.Errorf("workflow: task %s state %q is not a state in process %q; refusing to run (role=%s)", taskID, state, def.Name, role)
}
