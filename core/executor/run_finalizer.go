package executor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"time"
)

type providerReportedCompletionKey struct{}

// WithPlacementCompletionPolicy binds the trusted placement profile's policy
// to the execution context before either runner starts.
func WithPlacementCompletionPolicy(ctx context.Context, profile PlacementExecutionProfile) context.Context {
	return context.WithValue(ctx, providerReportedCompletionKey{}, profile.Capabilities().CompletionPolicy == CompletionProviderReported)
}

// UsesProviderReportedCompletion reports whether the attached placement
// profile selects provider-reported completion.
func UsesProviderReportedCompletion(ctx context.Context) bool {
	providerReported, _ := ctx.Value(providerReportedCompletionKey{}).(bool)
	return providerReported
}

// Finalization selects one immutable terminal operation and its accepted result.
// Notification data is reserved for callers that already have that protocol.
type Finalization struct {
	Payload TerminalPayload
	// Diagnostic is selected and frozen with the request, independently of the
	// physical Fail reason or the escalation event's copied transport projection.
	Diagnostic         *FailureDiagnostic `json:",omitempty"`
	AcceptedResult     error
	CleanupErrorsFatal bool
	// InspectionRequired retains evidence independently of the terminal kind.
	InspectionRequired bool
	// RetainCheckpoint keeps the checkpoint after an accepted report. A held
	// gate refusal is escalated this way: its record is what the human
	// resolves against and holds the identity that prevents redispatch.
	RetainCheckpoint    bool
	Entry               *TerminalEntry
	Progress            *TerminalProgress
	NotificationFailure *TerminalNotificationFailure

	managedTimeoutInspection bool
}

// RunFinalizerConfig captures the acquisition and existing delivery/recovery seams.
type RunFinalizerConfig struct {
	PrepareState func(context.Context, Finalization) error
	Lease        TaskLease
	Source       TaskSource
	Admission    TerminalAdmission
	Provisioner  Provisioner
	Checkpoints  CheckpointStore
	Recovery     *WorkspaceRecoveryState
	CleanupPhase func()
	ReportPhase  func()
}

// RunFinalizer owns terminal delivery, result precedence and retention for a run.
// Concurrent requests share one receipt; no external operation holds its lock.
//
// Contract: one terminal report per lease. One acquisition selects one terminal
// outcome and the running finalizer submits it at most once; refusal or
// uncertainty permits no fallback or same-run retry (startup replay of the
// same saved report is a separate path). A confirmed outcome takes precedence
// over a later ownership loss: the loss is diagnostic and grants no execution
// or new reporting, while cleanup still requires authority and checkpoint
// clearance.
type RunFinalizer struct {
	processDrain            *AttemptDrain
	origin                  context.Context
	config                  RunFinalizerConfig
	owner                   *TerminalOutcomeLatch
	initErr                 error
	mu                      sync.Mutex
	done                    chan struct{}
	result                  error
	workspace               *Workspace
	stopOutput              func()
	preparation             chan struct{}
	prepared                Finalization
	requested               Finalization
	preparedDrain           terminalDrainSnapshot
	snapshot                *SnapshotObservation
	artifactRecovery        *ArtifactRecovery
	notificationPreparation chan struct{}
	prepareErr              error
	reportCtx               context.Context
	delivery                TerminalDelivery
	cancel                  context.CancelFunc
	attempted               bool

	workProductDeliveryAttempted bool
	leaseBranchObservation       *LeaseBranchDisposition
}

func NewRunFinalizer(ctx context.Context, config RunFinalizerConfig) *RunFinalizer {
	binding, ok := LeaseBindingFromContext(ctx)
	if !ok {
		binding = LeaseBinding{Run: config.Lease.Run, ExecutionID: config.Lease.ExecutionID, TaskID: config.Lease.TaskID, Lease: LeaseRef{Token: config.Lease.LeaseToken, Generation: config.Lease.LeaseGeneration}}
	}
	ctx = WithAttemptDrain(ctx)
	f := &RunFinalizer{processDrain: AttemptDrainFromContext(ctx), origin: ctx, config: config, owner: TerminalOutcomeLatchFromContext(ctx)}
	if provider, ok := config.Admission.(TerminalOutcomeProvider); ok {
		supplied := provider.TerminalOutcomeLatch()
		if f.owner != nil && f.owner != supplied {
			f.initErr = errors.New("terminal outcome owner mismatch")
		}
		f.owner = supplied
	}
	if f.owner == nil {
		f.owner = NewTerminalOutcomeLatch(binding)
	}
	if !f.owner.Binding().Equal(binding) {
		f.initErr = errors.New("terminal outcome binding mismatch")
	}
	if f.config.Recovery == nil {
		f.config.Recovery = NewWorkspaceRecoveryState(config.Checkpoints != nil)
	}
	return f
}
func (f *RunFinalizer) SetWorkspace(workspace *Workspace) {
	f.mu.Lock()
	f.workspace = workspace
	f.mu.Unlock()
}
func (f *RunFinalizer) SetOutputStop(stop func()) { f.mu.Lock(); f.stopOutput = stop; f.mu.Unlock() }

// SetStatePreparation attaches the acquisition's required state writer before
// execution. The callback receives an isolated frozen request, including its
// typed Diagnostic. It cannot replace an owner or attach after preparation.
func (f *RunFinalizer) SetStatePreparation(prepare func(context.Context, Finalization) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.preparation != nil || f.done != nil || f.config.PrepareState != nil {
		return errors.New("terminal state preparation already bound")
	}
	f.config.PrepareState = prepare
	return nil
}

// WorkspaceRecoveryState shares checkpoint accounting with the run's save adapter.
// The execution goroutine updates it before terminal delivery begins.
func (f *RunFinalizer) WorkspaceRecoveryState() *WorkspaceRecoveryState { return f.config.Recovery }
func (f *RunFinalizer) Check(ctx context.Context, cause error) error {
	if f.initErr != nil {
		return f.initErr
	}
	if f.owner.Confirmed() {
		return nil
	}
	if loss := f.owner.LossError(); loss != nil {
		return loss
	}
	if loss := leaseLossCause(ctx, cause); loss != nil {
		return loss
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}
func (f *RunFinalizer) Finalize(ctx context.Context, request Finalization) error {
	return f.finalize(ctx, request, false)
}

func (f *RunFinalizer) finalize(ctx context.Context, request Finalization, progressRefused bool) error {
	f.lockAfterNotificationPreparation()
	if f.done != nil {
		done := f.done
		f.mu.Unlock()
		<-done
		f.mu.Lock()
		result := f.result
		f.mu.Unlock()
		return result
	}
	f.done = make(chan struct{})
	f.mu.Unlock()
	result := f.deliver(ctx, request, progressRefused)
	if !f.owner.Confirmed() {
		f.stopPhase(result)
		result = f.hold(ctx, result)
	}
	f.mu.Lock()
	f.result = result
	close(f.done)
	f.mu.Unlock()
	return result
}

// Prepare freezes readiness once, before any final notification or submission.
func (f *RunFinalizer) Prepare(ctx context.Context, request Finalization) (context.Context, error) {
	return f.prepareOnce(ctx, request, false, true)
}

func (f *RunFinalizer) prepareOnce(ctx context.Context, request Finalization, progressRefused, notification bool) (context.Context, error) {
	f.mu.Lock()
	if f.preparation != nil {
		ready := f.preparation
		f.mu.Unlock()
		<-ready
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.prepareErr != nil {
			return nil, f.prepareErr
		}
		if !reflect.DeepEqual(f.requested, request) {
			return nil, errors.New("terminal selection already prepared")
		}
		return f.reportCtx, nil
	}
	// Select once, before terminal entry notifications or a direct report.
	// A late Complete must never enter the successful workflow state.
	if b := budgetFrom(ctx); b != nil {
		if RunDeadlineExceeded(ctx) {
			if notification {
				f.mu.Unlock()
				return nil, errRunDeadline
			}
			request = f.deadlineFailure()
			progressRefused = false
		}
		ctx = b.authority
	}
	f.preparation = make(chan struct{})
	stop := f.stopOutput
	f.mu.Unlock()
	ctx = f.preparationWindow(ctx, request)
	reportCtx, delivery, cancel, frozen, err := f.prepare(ctx, request, stop, progressRefused)
	if err != nil {
		phaseFrom(ctx).finish(err)
	}
	f.mu.Lock()
	f.reportCtx, f.delivery, f.cancel, f.prepared, f.prepareErr = reportCtx, delivery, cancel, frozen, err
	close(f.preparation)
	f.mu.Unlock()
	return reportCtx, err
}

func (f *RunFinalizer) selectDrain(request Finalization, snapshot terminalDrainSnapshot, progressRefused, fallback bool) Finalization {
	policy, captured := f.origin.Value(processPolicyKey{}).(ProcessDrainPolicy)
	_, direct := f.config.Source.(ProcessDrainPolicyProvider)
	drain := snapshot.evidence
	unknown := snapshot.unknown || (captured || direct) && drain.State == "unknown"
	if request.Payload.Kind == TerminalReportFail && progressRefused &&
		policy.HoldsUnknown && policy.AcceptsNoEngineLaunch && snapshot.noInvocation {
		drain.State = "proven_drained"
		drain.Reason = DrainReasonNoEngineLaunch
		unknown = false
	}
	if (request.Payload.Kind == TerminalReportFail || request.Payload.Kind == TerminalReportEscalate) && (fallback || snapshot.active || policy.HoldsUnknown) {
		request.Payload.ProcessDrain = &drain
	}
	request.InspectionRequired = request.InspectionRequired || unknown
	request.RetainCheckpoint = request.RetainCheckpoint || unknown
	return request
}

func (f *RunFinalizer) prepare(ctx context.Context, request Finalization, stop func(), progressRefused bool) (context.Context, TerminalDelivery, context.CancelFunc, Finalization, error) {
	if err := f.Check(ctx, nil); err != nil {
		return nil, nil, nil, request, err
	}
	if request.Payload.Kind != TerminalReportComplete && request.Payload.Kind != TerminalReportFail && request.Payload.Kind != TerminalReportEscalate {
		return nil, nil, nil, request, errors.New("invalid terminal report selection")
	}
	providerReported := request.Payload.Kind == TerminalReportComplete && UsesProviderReportedCompletion(ctx)
	deadline, scheduled := TerminalPreparationDeadline(ctx)
	if !scheduled {
		deadline = time.Now().Add(TerminalDrainBudget)
		if bound, ok := ctx.Deadline(); ok && bound.Before(deadline) {
			deadline = bound
		}
	}
	if evidence := request.Payload.Result.ExecutionEvidence; evidence != nil {
		if err := evidence.validateBinding(f.owner.Binding()); err != nil {
			return nil, nil, nil, request, &RunStateRecoveryError{Err: err}
		}
	}
	if request.Payload.Reason == RunTimeoutReason {
		// Join the activity recorder before terminal admission closes ordinary
		// writes. A pending renewal must not race inspection retention.
		f.mu.Lock()
		ws := f.workspace
		f.mu.Unlock()
		if ws != nil && ws.ManagedIdentity != nil {
			bounded, stopJoin := context.WithDeadline(ctx, deadline)
			err := ReconcileWorkspaceResult(bounded, f.config.Provisioner, ws, ProvisionOptsFromLease(f.config.Lease).Lease)
			stopJoin()
			if err != nil {
				return nil, nil, nil, request, err
			}
		}
	}
	writer := f.timeoutSnapshotWriter(request)
	if writer == nil {
		if session := RunEventSessionFromContext(ctx); session != nil {
			session.BeginTerminalDrain(deadline)
		}
	}
	if stop != nil {
		stop()
	}
	spec := append(json.RawMessage(nil), request.Payload.Event.TaskSpec...)
	request.Payload.Event.TaskSpec = nil
	// Error classification is immutable by identity; all report data is copied.
	classification := request.AcceptedResult
	request.AcceptedResult = nil
	data, err := json.Marshal(request)
	if err != nil {
		return nil, nil, nil, request, err
	}
	var frozen Finalization
	if err := json.Unmarshal(data, &frozen); err != nil {
		return nil, nil, nil, request, err
	}
	frozen.Payload.Event.TaskSpec, frozen.AcceptedResult = spec, classification
	frozen.managedTimeoutInspection = request.managedTimeoutInspection
	frozen.Payload.ProcessDrain = CloneDrainEvidence(request.Payload.ProcessDrain)
	if frozen.Payload.ProcessDrain != nil && frozen.Payload.ProcessDrain.Reason == DrainReasonNoEngineLaunch {
		return nil, nil, nil, frozen, errors.New("pre-launch process evidence must be selected by the finalizer")
	}
	drain := f.processDrain.terminalSnapshot()
	f.mu.Lock()
	f.requested = frozen
	f.preparedDrain = drain
	f.mu.Unlock()
	frozen = f.selectDrain(frozen, drain, progressRefused, false)
	if writer != nil {
		frozen.managedTimeoutInspection = true
		snapshot := f.snapshotBeforeDisposition(ctx, drain, writer)
		f.mu.Lock()
		f.snapshot = snapshot
		f.mu.Unlock()
		deadline = time.Now().Add(TerminalDrainBudget)
		if bound, ok := ctx.Deadline(); ok && bound.Before(deadline) {
			deadline = bound
		}
		if session := RunEventSessionFromContext(ctx); session != nil {
			session.BeginTerminalDrain(deadline)
		}
	}
	if frozen.Payload.Kind == TerminalReportEscalate {
		CompleteEscalationPrompt(ctx, &frozen.Payload.Event)
	}
	if frozen.Diagnostic != nil {
		diagnostic := *frozen.Diagnostic
		var truncated bool
		diagnostic.Message, truncated = NormalizeFailureMessage(diagnostic.Message)
		diagnostic.MessageTruncated = diagnostic.MessageTruncated || truncated
		frozen.Diagnostic = &diagnostic
	}
	if existing := frozen.Payload.Event.Diagnostic; existing != nil && (frozen.Diagnostic == nil || !reflect.DeepEqual(existing, frozen.Diagnostic)) {
		return nil, nil, nil, frozen, errors.New("escalation diagnostic differs from finalization")
	}
	if existing := frozen.Payload.Diagnostic; existing != nil && (frozen.Diagnostic == nil || !reflect.DeepEqual(existing, frozen.Diagnostic)) {
		return nil, nil, nil, frozen, errors.New("terminal diagnostic differs from finalization")
	}
	frozen.Payload.Diagnostic = cloneLegacyProjection(frozen.Diagnostic, false)
	if err := f.Check(ctx, nil); err != nil {
		return nil, nil, nil, frozen, err
	}
	if f.config.PrepareState != nil {
		preparationCtx, cancel := context.WithDeadline(ctx, deadline)
		stateRequest := frozen
		stateRequest.Diagnostic = cloneLegacyProjection(frozen.Diagnostic, false)
		stateRequest.Payload = cloneLegacyProjection(frozen.Payload, false)
		err := f.config.PrepareState(preparationCtx, stateRequest)
		cancel()
		if err != nil {
			return nil, nil, nil, frozen, err
		}
		if err := f.Check(ctx, nil); err != nil {
			return nil, nil, nil, frozen, err
		}
	}
	if frozen.Payload.Kind == TerminalReportEscalate && frozen.Diagnostic != nil {
		diagnostic := *frozen.Diagnostic
		frozen.Payload.Event.Diagnostic = &diagnostic
	}
	artifactCtx, artifactCancel := context.WithDeadline(ctx, deadline)
	frozen.Payload, err = f.retainArtifacts(artifactCtx, frozen.Payload)
	artifactCancel()
	if err != nil {
		return nil, nil, nil, frozen, err
	}
	var evidence workspaceResultEvidence
	snapshot := f.SnapshotObservation()
	observeWorkspace := func(ctx context.Context) {
		f.mu.Lock()
		workspace := f.workspace
		f.mu.Unlock()
		purpose := resultForNonSuccess
		if snapshot != nil && snapshot.Status != SnapshotDrainUnproven {
			purpose = resultForSnapshotFallback
		}
		if frozen.Payload.Kind == TerminalReportComplete {
			purpose = resultPreviouslyCaptured
		}
		evidence, _ = captureWorkspaceResultEvidence(ctx, workspace, ProvisionOptsFromLease(f.config.Lease).Lease, purpose)
	}
	if frozen.Payload.Kind == TerminalReportEscalate {
		observationCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
		if snapshot != nil && snapshot.Ref != nil {
			evidence.candidate = snapshot.Ref
		} else {
			observeWorkspace(observationCtx)
		}
		cancel()
		metadata := frozen.Payload.Event.Metadata
		if metadata != nil {
			delete(metadata, "lease_branch")
			delete(metadata, "lease_head")
			delete(metadata, ParkEvidenceKey)
		}
		if ref := evidence.candidate; ref != nil {
			if metadata == nil {
				metadata = make(map[string]string)
			}
			metadata["lease_branch"] = ref.Branch
			if ref.HeadCommit != "" {
				metadata["lease_head"] = ref.HeadCommit
			}
			frozen.Payload.Event.Metadata = metadata
			if snapshot == nil && drain.evidence.State == "proven_drained" && !drain.unknown && drain.allInvocationsObserved {
				f.capturePark(ctx, frozen, evidence)
			}
		}
	}
	f.owner.bindFinalization(classification)
	outcome := PreparedOutcome{Binding: f.owner.Binding(), Reports: []TerminalPayload{frozen.Payload}, Entry: frozen.Entry, Progress: frozen.Progress, NotificationFailure: frozen.NotificationFailure}

	first := deadline
	phase := phaseFrom(ctx)
	if phase != nil {
		deadline = phase.deadline
	}
	var delivery TerminalDelivery
	if f.config.Admission != nil {
		delivery, err = f.config.Admission.Prepare(ctx, outcome, deadline)
		if err != nil {
			return nil, nil, nil, frozen, err
		}
		ctx = delivery.Context()
	} else {
		ctx = context.WithoutCancel(ctx)
	}
	reportCtx, cancel := context.WithDeadline(ctx, deadline)
	if frozen.Payload.Kind != TerminalReportEscalate && !providerReported && (snapshot == nil || snapshot.Ref == nil) {
		observation, stopObserve := context.WithDeadline(reportCtx, first)
		observeWorkspace(observation)
		stopObserve()
	}
	if phase != nil {
		reportCtx = context.WithValue(reportCtx, terminalPhaseKey{}, phase)
	}
	reportCtx = context.WithValue(reportCtx, providerReportedCompletionKey{}, providerReported)
	evidence.snapshot = snapshot
	reportCtx = withPreparedRunEvent(reportCtx, frozen.Payload, evidence)
	return reportCtx, delivery, cancel, frozen, nil
}

func (f *RunFinalizer) deliver(ctx context.Context, request Finalization, progressRefused bool) error {
	f.mu.Lock()
	ready := f.preparation
	f.mu.Unlock()
	if ready == nil {
		if _, err := f.prepareOnce(ctx, request, progressRefused, false); err != nil {
			return err
		}
	} else {
		<-ready
	}
	f.mu.Lock()
	request, reportCtx, delivery, cancel, err := f.prepared, f.reportCtx, f.delivery, f.cancel, f.prepareErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	defer cancel()
	payload := request.Payload
	if err := f.Check(reportCtx, nil); err != nil {
		if payload.Kind == TerminalReportComplete && (payload.Result.ExecutionEvidence != nil || phaseFrom(reportCtx) != nil) &&
			errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, ErrLeaseLost) {
			return TerminalDeliveryBudgetExhausted(f.owner.Binding().TaskID)
		}
		return err
	}
	callCtx, finish := terminalCall(reportCtx, string(payload.Kind))
	if err := terminalContextError(callCtx); err != nil {
		finish(err)
		if !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return TerminalDeliveryBudgetExhausted(f.owner.Binding().TaskID)
	}
	f.mu.Lock()
	f.attempted = true
	f.mu.Unlock()
	switch payload.Kind {
	case TerminalReportComplete:
		err = f.config.Source.Complete(callCtx, f.config.Lease.LeaseToken, payload.Result)
	case TerminalReportFail:
		err = f.config.Source.Fail(callCtx, f.config.Lease.LeaseToken, payload.Reason)
	case TerminalReportEscalate:
		err = f.config.Source.Escalate(callCtx, f.config.Lease.LeaseToken, payload.Event)
	}
	finish(err)
	if delivery != nil {
		delivery.Publish(err)
	}
	if err != nil {
		phaseFrom(reportCtx).finish(err)
		if TerminalReportWasUnsubmitted(err) {
			return err
		}
		return TerminalReportFailure(payload.Kind, errors.Join(request.AcceptedResult, err))
	}
	_, _ = f.owner.Acknowledge(TerminalReportFacts{Settling: true, ReceiptComplete: true})
	phaseFrom(reportCtx).finish(nil)
	inspection := request.InspectionRequired || payload.Kind == TerminalReportEscalate ||
		(request.managedTimeoutInspection && !f.canCheckCleanTimeoutBranch())
	if inspection {
		f.config.Recovery.InspectionConfirmed()
	} else {
		f.config.Recovery.TerminalConfirmed()
	}
	return errors.Join(f.owner.resolveResult(request.AcceptedResult), f.retain(reportCtx, payload, inspection, request.CleanupErrorsFatal, request.RetainCheckpoint))
}

// SelectNotificationFailure selects only the prepared alternative before reporting.
func (f *RunFinalizer) SelectNotificationFailure(ctx context.Context, cause error) error {
	var progress *ProgressReportError
	if !errors.As(cause, &progress) {
		return errors.New("not a notification failure")
	}
	f.mu.Lock()
	if !f.notificationFailureReady() || f.notificationPreparation != nil {
		f.mu.Unlock()
		return errors.New("notification fallback was not prepared")
	}
	if phaseFrom(f.reportCtx) != nil {
		oldCancel := f.cancel
		var cancel context.CancelFunc
		f.reportCtx, cancel = context.WithTimeout(f.reportCtx, TerminalDrainBudget)
		f.cancel = func() { cancel(); oldCancel() }
		ctx = f.reportCtx
	}
	reason := f.prepared.NotificationFailure.ReasonPrefix + strings.ToUpper(progress.Outcome) + ": " + cause.Error()
	f.notificationPreparation = make(chan struct{})
	ready := f.notificationPreparation
	request := f.prepared
	request.InspectionRequired = f.requested.InspectionRequired
	request.RetainCheckpoint = f.requested.RetainCheckpoint
	request.Payload = TerminalPayload{Kind: TerminalReportFail, Reason: reason, Diagnostic: cloneLegacyProjection(f.prepared.Diagnostic, false)}
	request.managedTimeoutInspection = false
	drain := f.preparedDrain
	if prepared := f.prepared.Payload.ProcessDrain; prepared != nil && !SameDrainEvidence(prepared, &drain.evidence) {
		drain.evidence = *CloneDrainEvidence(prepared)
		drain.unknown = drain.unknown || prepared.State == "unknown"
		drain.noInvocation = false
	}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.notificationPreparation = nil
		close(ready)
		f.mu.Unlock()
	}()
	// A scope which appeared after an empty preparation vetoes the proof.
	// Once preparation captured a possible launch, keep its frozen history.
	if drain.noInvocation {
		drain = f.processDrain.terminalSnapshot()
	}
	request = f.selectDrain(request, drain, progress.Outcome == ProgressReportRefused, true)
	// The prepared alternative must preserve the same attempt's files too.
	// Do not hold the finalizer mutex across physical disposition writes.
	payload, err := f.retainArtifacts(ctx, request.Payload)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.notificationFailureReady() {
		return errors.New("notification fallback no longer selectable")
	}
	if f.config.Admission != nil {
		admission, ok := f.config.Admission.(TerminalNotificationAdmission)
		if !ok {
			return errors.New("notification fallback admission unavailable")
		}
		if err := admission.SelectTerminalNotificationFailure(ctx, payload); err != nil {
			return err
		}
	}
	classification := errors.Join(&HandledRunError{Reason: reason}, cause)
	if err := f.owner.replaceSelection(classification); err != nil {
		return err
	}
	f.prepared.Payload, f.prepared.AcceptedResult = payload, classification
	f.prepared.InspectionRequired, f.prepared.RetainCheckpoint = request.InspectionRequired, request.RetainCheckpoint
	f.prepared.managedTimeoutInspection = request.managedTimeoutInspection
	if capability := preparedRunEventFromContext(f.reportCtx); capability != nil {
		capability.payload = payload
	}
	return nil
}

// notificationFailureReady is inspected only while holding f.mu.
func (f *RunFinalizer) notificationFailureReady() bool {
	return f.preparation != nil && f.prepareErr == nil && f.prepared.NotificationFailure != nil && !f.attempted && f.done == nil
}

// lockAfterNotificationPreparation serializes reporting/holding with the one
// prepared fallback while leaving physical retention outside the mutex.
func (f *RunFinalizer) lockAfterNotificationPreparation() {
	f.mu.Lock()
	for f.notificationPreparation != nil {
		ready := f.notificationPreparation
		f.mu.Unlock()
		<-ready
		f.mu.Lock()
	}
}

// HoldUnreported retains material for the same caller's subsequent selection.
func (f *RunFinalizer) HoldUnreported(ctx context.Context, cause error) error {
	if err := f.Check(ctx, cause); err != nil {
		return f.Stop(ctx, err)
	}
	f.mu.Lock()
	ws := f.workspace
	f.mu.Unlock()
	holdCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := NotifyWorkspaceDisposition(holdCtx, f.config.Provisioner, ws, WorktreeRecoveryUnsettled); err != nil {
		return f.Stop(ctx, errors.Join(cause, err))
	}
	return cause
}

// ProviderResultClassification classifies an optional result fact asserted by a provider.
type ProviderResultClassification string

const (
	ProviderResultExplicitEmpty        ProviderResultClassification = "explicit_empty"
	ProviderResultOverSize             ProviderResultClassification = "over_size"
	ProviderCompletionSource                                        = ProviderReportedResult
	ProviderCompletionDeliveryEvidence                              = "none"
)

// ProviderReportedCompletion attributes a settled Complete to the authenticated
// provider observed by the dispatch host.
type ProviderReportedCompletion struct {
	ProviderID       string                       `json:"provider_id"`
	Source           string                       `json:"source"`
	DeliveryEvidence string                       `json:"delivery_evidence"`
	ReportedResult   ProviderResultClassification `json:"reported_result,omitempty"`
}

// TerminalReceipt is an observation, never permission to submit a report.
type TerminalReceipt struct {
	Kind                 TerminalReportKind
	Attempted, Confirmed bool
	Err                  error
	ProviderCompletion   *ProviderReportedCompletion `json:"provider_completion,omitempty"`
}

func (f *RunFinalizer) Receipt() TerminalReceipt {
	f.mu.Lock()
	defer f.mu.Unlock()
	return TerminalReceipt{Kind: f.prepared.Payload.Kind, Attempted: f.attempted, Confirmed: f.owner.Confirmed(), Err: f.result}
}
func (f *RunFinalizer) retain(ctx context.Context, payload TerminalPayload, inspection, cleanupErrorsFatal, keepCheckpoint bool) error {
	dispositionCtx, cancelDisposition := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancelDisposition()
	f.mu.Lock()
	ws := f.workspace
	f.mu.Unlock()
	recovery := f.config.Recovery
	fleet := isFleetWorkspace(ws)
	var branch *failedLeaseBranch
	if !fleet && payload.Kind == TerminalReportFail {
		branch = f.failedLeaseBranch(ws, payload.Result.WorkspaceResultRef != nil)
	}
	if branch != nil {
		defer branch.publish()
	}
	// The untouched collector proves no engine was entered. Preserve ordinary
	// pre-entry tree cleanup, with no authority to delete the branch.
	if branch != nil && branch.noEngineLaunch && !inspection && !keepCheckpoint && !recovery.held {
		branch.outcome.State, branch.outcome.Reason = "retained", leaseBranchNoEngineLaunch
		branch = nil
	}
	if branch != nil {
		dispositionCtx = context.WithValue(dispositionCtx, failedLeaseBranchKey{}, branch)
		blocker := branch.blocker()
		inspection = inspection || blocker != ""
		if blocker == leaseBranchDrainUnproven && !f.processDrain.terminalSnapshot().noInvocation {
			keepCheckpoint = true
		}
	}
	if !f.owner.CanCleanup() || LeaseLossFromContext(ctx) != nil || LeaseLossFromContext(f.origin) != nil {
		if fleet {
			return f.retainFleet(dispositionCtx, ws, fleetTerminalUnconfirmed)
		}
		return recovery.Hold(dispositionCtx, f.config.Provisioner, ws)
	}
	if fleet {
		switch {
		case !f.fleetDrainProven(ws):
			return f.retainFleet(dispositionCtx, ws, fleetDrainUnproven)
		case inspection || keepCheckpoint || recovery.held:
			return f.retainFleet(dispositionCtx, ws, fleetClearancePending)
		}
		if err := f.fleetCleanupReady(ws); err != nil {
			return errors.Join(err, f.retainFleet(dispositionCtx, ws, fleetClearancePending))
		}
	}
	cleared := !keepCheckpoint
	if f.config.Checkpoints != nil && !keepCheckpoint {
		deleteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), TerminalDrainBudget)
		cleared = DeleteCheckpointMetered(deleteCtx, f.config.Checkpoints, f.config.Lease.TaskID)
		cancel()
	}
	recovery.CheckpointRemoved(cleared)
	if f.config.ReportPhase != nil && (inspection || ws == nil) {
		f.config.ReportPhase()
	}
	if inspection {
		if keepCheckpoint && recovery.terminalConfirmed && !recovery.held {
			// An acknowledged inspection can retain its recovery checkpoint.
			// This marker preserves the workspace; it grants neither checkpoint
			// deletion nor cleanup readiness. Explicit holds above stay sticky.
			return NotifyWorkspaceDisposition(dispositionCtx, f.config.Provisioner, ws, WorktreeInspectionOnly)
		}
		return recovery.PreserveInspection(dispositionCtx, f.config.Provisioner, ws)
	}
	if !cleared {
		if fleet {
			return f.retainFleet(dispositionCtx, ws, fleetClearancePending)
		}
		return recovery.Hold(dispositionCtx, f.config.Provisioner, ws)
	}
	if fleet {
		dispositionCtx = context.WithValue(dispositionCtx, fleetDispositionKey{}, fleetDisposition{drainProven: true, terminalConfirmed: true})
	}
	allowed, err := recovery.PrepareCleanup(dispositionCtx, f.config.Provisioner, ws)
	if err != nil || !allowed {
		return err
	}
	if f.config.CleanupPhase != nil {
		f.config.CleanupPhase()
	}
	if ws == nil || ws.RootDir == "" {
		return nil
	}
	if !f.owner.CanCleanup() || LeaseLossFromContext(ctx) != nil || LeaseLossFromContext(f.origin) != nil {
		return recovery.Hold(dispositionCtx, f.config.Provisioner, ws)
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if branch != nil {
		cleanupCtx = context.WithValue(cleanupCtx, failedLeaseBranchKey{}, branch)
	} else if fleet {
		cleanupCtx = context.WithValue(cleanupCtx, fleetCleanupKey{}, ws.ManagedIdentity.Lease)
	}
	if err := f.config.Provisioner.Cleanup(cleanupCtx, ws); err != nil {
		if errors.Is(err, errLeaseBranchRetained) {
			if branch != nil && branch.outcome.State == "unconfirmed" {
				slog.Warn("lease branch disposition unconfirmed", "ref", branch.outcome.Ref, "reason", branch.outcome.Reason, "error", err)
			}
			return nil
		}
		slog.Warn("workspace cleanup failed", "workspace", ws.RootDir, "error", err)
		if cleanupErrorsFatal {
			return err
		}
	}
	if _, ok := f.config.Provisioner.(TeardownVerifier); ok {
		if err := VerifyTeardown(ws.RootDir); err != nil {
			slog.Warn("workspace teardown verification failed", "workspace", ws.RootDir, "error", err)
		}
	}
	return nil
}

// LossSettlement is the finalizer's disposition of a lease loss.
type LossSettlement struct {
	// Loss is the selected loss; nil means the lease was not lost.
	Loss *LeaseLoss
	// Receipt is the terminal receipt after settlement.
	Receipt TerminalReceipt
	// Superseded reports that a confirmed terminal won over the loss, so no
	// loss-only report is owed.
	Superseded bool
}

// SettleLoss selects the run's lease-loss disposition. It is called after the
// runners return. Without a loss it settles nothing. With one, an unconfirmed
// run is stopped on this finalizer (Stop joins a finished finalization), and a
// confirmed terminal supersedes the loss.
func (f *RunFinalizer) SettleLoss(ctx context.Context, cause error) LossSettlement {
	loss := f.owner.selectedLoss()
	if loss == nil {
		return LossSettlement{}
	}
	receipt := f.Receipt()
	if !receipt.Confirmed {
		_ = f.Stop(ctx, cause)
		receipt = f.Receipt()
	}
	return LossSettlement{Loss: loss, Receipt: receipt, Superseded: receipt.Confirmed}
}

func (f *RunFinalizer) Stop(ctx context.Context, cause error) error {
	f.lockAfterNotificationPreparation()
	if f.done != nil {
		done := f.done
		f.mu.Unlock()
		<-done
		f.mu.Lock()
		result := f.result
		f.mu.Unlock()
		return result
	}
	f.done = make(chan struct{})
	f.mu.Unlock()
	f.stopPhase(cause)
	result := f.hold(ctx, cause)
	f.mu.Lock()
	f.result = result
	close(f.done)
	f.mu.Unlock()
	return result
}
func (f *RunFinalizer) hold(ctx context.Context, cause error) error {
	if err := f.Check(ctx, cause); err != nil {
		if !recoveryOutcome(cause) {
			cause = err
		}
	}
	f.mu.Lock()
	ws := f.workspace
	failed := f.prepared.Payload.Kind == TerminalReportFail || f.requested.Payload.Kind == TerminalReportFail
	attempted := f.attempted
	f.mu.Unlock()
	holdCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if isFleetWorkspace(ws) {
		var gitErr *FleetGitError
		if errors.As(cause, &gitErr) && gitErr.Code == FleetGitPushUnconfirmed {
			return errors.Join(cause, f.retainFleet(holdCtx, ws, fleetPublicationUnconfirmed))
		}
		var reportErr *TerminalReportError
		if attempted || errors.As(cause, &reportErr) {
			return errors.Join(cause, f.retainFleet(holdCtx, ws, fleetTerminalUnconfirmed))
		}
		return errors.Join(cause, f.retainFleet(holdCtx, ws, fleetClearancePending))
	}
	if failed {
		if branch := f.failedLeaseBranch(ws, false); branch != nil {
			branch.publish()
		}
	}
	return errors.Join(cause, f.config.Recovery.Hold(holdCtx, f.config.Provisioner, ws))
}
func (f *RunFinalizer) FinishRun(ctx context.Context, cause error) error {
	f.mu.Lock()
	done, preparing := f.done, f.preparation != nil
	f.mu.Unlock()
	if done != nil {
		<-done
		f.mu.Lock()
		result := f.result
		f.mu.Unlock()
		return f.StopAfterDelivery(ctx, result)
	}
	var progress *ProgressReportError
	if RunDeadlineExceeded(ctx) {
		ctx = budgetFrom(ctx).authority
		var state *RunStateRecoveryError
		if !preparing && !recoveryOutcome(cause) && !errors.As(cause, &state) && !errors.As(cause, &progress) &&
			f.owner.LossError() == nil && leaseLossCause(ctx, cause) == nil {
			return f.Finalize(ctx, f.deadlineFailure())
		}
	}
	if recovery := reportableEffectRecovery(cause); recovery != nil && f.effectRecoveryReportable(ctx, cause) {
		return f.finalizeEffectRecovery(ctx, cause, recovery)
	}
	if f.canSettleDirtyResult(ctx, cause) {
		return f.Finalize(ctx, Finalization{
			Payload:            TerminalPayload{Kind: TerminalReportFail, Reason: WorkspaceResultUncommittedReason},
			AcceptedResult:     &HandledRunError{Reason: WorkspaceResultUncommittedReason},
			InspectionRequired: true,
		})
	}
	if recoveryOutcome(cause) {
		return f.Stop(ctx, cause)
	}
	if errors.As(cause, &progress) {
		// A classified notification refusal already determined the outcome. Preserve
		// its precedence over racing local cancellation, never over ownership loss.
		if loss := f.owner.LossError(); loss != nil {
			return f.Stop(ctx, loss)
		}
		if loss := leaseLossCause(ctx, cause); loss != nil {
			return f.Stop(ctx, loss)
		}
		reason := "PROGRESS_REPORT_" + strings.ToUpper(progress.Outcome) + ": " + cause.Error()
		f.mu.Lock()
		ready := f.preparation
		f.mu.Unlock()
		if ready != nil {
			<-ready
			f.mu.Lock()
			preparedCtx, prepareErr := f.reportCtx, f.prepareErr
			f.mu.Unlock()
			if prepareErr != nil {
				return f.Stop(ctx, errors.Join(cause, prepareErr))
			}
			if err := f.SelectNotificationFailure(preparedCtx, cause); err != nil {
				return f.Stop(ctx, err)
			}
		} else {
			deadline := time.Now().Add(TerminalDrainBudget)
			if bound, ok := ctx.Deadline(); ok && bound.Before(deadline) {
				deadline = bound
			}
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(context.WithoutCancel(ctx), deadline)
			defer cancel()
		}
		return f.StopAfterDelivery(ctx, f.finalize(ctx, Finalization{
			Payload:        TerminalPayload{Kind: TerminalReportFail, Reason: reason},
			AcceptedResult: errors.Join(&HandledRunError{Reason: reason}, cause),
		}, progress.Outcome == ProgressReportRefused))
	}
	if err := f.Check(ctx, cause); err != nil {
		return f.Stop(ctx, err)
	}
	if preparing && (errors.Is(cause, context.DeadlineExceeded) || errors.Is(cause, context.Canceled)) {
		return f.Stop(ctx, cause)
	}
	return f.HoldUnreported(ctx, cause)
}
func (f *RunFinalizer) StopAfterDelivery(ctx context.Context, result error) error {
	if f.owner.Confirmed() {
		return result
	}
	return f.hold(ctx, result)
}
func (f *RunFinalizer) fail(ctx context.Context, reason, classification string) error {
	return f.Finalize(ctx, Finalization{Payload: TerminalPayload{Kind: TerminalReportFail, Reason: reason}, AcceptedResult: &HandledRunError{Reason: classification}})
}
func (f *RunFinalizer) timeout(ctx context.Context, timeout time.Duration) error {
	result := FinalizeAttemptTimeout(ctx, f, timeout)
	if f.owner.Confirmed() {
		f.mu.Lock()
		ws := f.workspace
		f.mu.Unlock()
		if ws != nil && ws.RootDir != "" && ws.ManagedIdentity == nil && !f.processDrain.Unknown() {
			slog.Warn("execution timeout; partial work not captured", "task_id", f.config.Lease.TaskID, "workspace_path", ws.RootDir, "workspace_mode", string(ws.Mode), "note", "no checkpoint or artifact captured; any partial work survives only if the provisioner's Cleanup preserves the workspace")
		}
	}
	return result
}

// TerminalOutcomeLatch returns the captured owner shared with lease admission.
func (f *RunFinalizer) TerminalOutcomeLatch() *TerminalOutcomeLatch { return f.owner }

// Context preserves caller scope while carrying the captured outcome owner.
// Lease identity alone cannot establish provider authority on an unbound caller.
func (f *RunFinalizer) Context(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, attemptDrainKey{}, f.processDrain)
	return WithTerminalOutcomeLatch(ctx, f.owner)
}

// preparedRetentionAllowed delegates post-confirmation cleanup authority to the
// same captured owner. A frozen terminal context cannot authorize retention
// before its report is confirmed or replace disposition/clearance fences.
func preparedRetentionAllowed(ctx context.Context, binding LeaseBinding) bool {
	capability := preparedRunEventFromContext(ctx)
	owner := TerminalOutcomeLatchFromContext(ctx)
	return capability != nil && capability.payload.Kind == TerminalReportFail &&
		owner != nil && owner.Binding().Equal(binding) && owner.CanCleanup()
}
