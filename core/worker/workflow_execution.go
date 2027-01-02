package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

// StageIdentityResolver supplies a restricted authenticated head binding; changing a model or
// inventing a session label cannot supply a distinct principal.
type StageIdentityResolver interface {
	ResolveStageIdentity(context.Context, executor.RunStateContext, string, executor.AffinitySession) (StageIdentity, error)
}
type StageInvocationObserver interface {
	ObserveStageInvocation(context.Context, executor.RunStateContext, string, uint64, executor.AffinitySession) error
}
type FreshInvocationObserver interface {
	ObserveFreshInvocation(context.Context, executor.RunStateContext, string, uint64, StageIdentity) error
}
type StageIdentity struct{ Principal, PortabilityScope string }

func executionAdmission(lease executor.TaskLease, version int, profile executor.PlacementExecutionProfile) (executor.ExecutionMode, error) {
	var mode executor.ExecutionMode
	var err error
	if profile == (executor.PlacementExecutionProfile{}) {
		mode, err = executor.CheckLeaseExecution(lease)
	} else {
		mode, err = executor.CheckLeaseExecutionWithProfile(profile, lease)
	}
	if err != nil {
		return mode, err
	}
	if mode != executor.ExecutionLegacy && version != executor.ExecutionSettingsVersion {
		return "", &executor.ExecutionPlacementError{Reason: executor.ExecutionContractUnsupported, Placement: lease.Run.Placement, Capability: "execution_settings_v1"}
	}
	return mode, nil
}

func continuity(reason string) error { return &executor.SessionContinuityError{Reason: reason} }
func digestValue(value []string) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
func (w *WorkflowRunner) stageRecord(ctx context.Context) (executor.RunStateContext, executor.RunState, error) {
	if w.runStates == nil {
		return executor.RunStateContext{}, executor.RunState{}, continuity("SESSION_AFFINITY_MISSING")
	}
	c, err := w.runStates.ExecutionContext(ctx)
	if err != nil {
		return c, executor.RunState{}, err
	}
	base := w.stageBaseline
	if !c.Run.Equal(base.Run) || c.ExecutionID != base.ExecutionID || c.Subject.TaskRef != base.TaskID {
		return c, executor.RunState{}, executor.ErrContinuityBindingMismatch
	}
	state, err := w.runStates.Load(ctx, base.Run.RunID)
	if errors.Is(err, executor.ErrRunStateNotFound) && !w.stateStarted {
		if _, err = w.runStates.Apply(ctx, 0, executor.RunStateMutation{Kind: "init"}); err == nil {
			state, err = w.runStates.Load(ctx, base.Run.RunID)
		}
	}
	w.stateStarted = true
	if errors.Is(err, executor.ErrRunStateNotFound) {
		return c, state, continuity("SESSION_AFFINITY_MISSING")
	}
	if err == nil && len(state.StageVisits) > 0 && state.StageVisits[len(state.StageVisits)-1].Status != "complete" {
		return c, state, &executor.RunStateRecoveryError{Err: errors.New("unsettled native visit requires inspection")}
	}
	return c, state, err
}

func (w *WorkflowRunner) resolveStage(ctx context.Context, lease *executor.TaskLease, workspace *executor.Workspace, def *process.ProcessDefinition, name string) (executor.RuntimeEngine, context.Context, func(), uint64, error) {
	c, state, err := w.stageRecord(ctx)
	if err != nil {
		return nil, ctx, nil, 0, err
	}
	w.recovered = state.Recovery
	base := w.stageBaseline
	settings := def.States[name].Execution
	stage, err := resolvedStageSettings(base, settings)
	if err != nil {
		if settings != nil && settings.IndependentOf != "" {
			err = errors.Join(continuity(executor.StageEngineUnavailable), err)
		}
		return nil, ctx, nil, 0, err
	}
	selected := stage.Engine
	anchor, independent := "", ""
	if settings != nil {
		anchor, independent = settings.SessionAffinity, settings.IndependentOf
	}
	principal := c.AuthorRef
	scope, err := w.stagePortabilityScope(c, workspace.RootDir, selected, stage.Adapter, principal)
	if err != nil {
		return nil, ctx, nil, 0, err
	}
	if independent != "" {
		author, exists := state.AffinitySessions[independent]
		if !exists {
			return nil, ctx, nil, 0, continuity("SESSION_AFFINITY_MISSING")
		}
		if w.stageIdentityResolver == nil {
			return nil, ctx, nil, 0, continuity("STAGE_IDENTITY_UNAVAILABLE")
		}
		identity, e := w.stageIdentityResolver.ResolveStageIdentity(ctx, c, name, author)
		if e != nil || identity.Principal == "" || identity.Principal == author.Principal || identity.PortabilityScope == "" {
			return nil, ctx, nil, 0, continuity("STAGE_IDENTITY_UNAVAILABLE")
		}
		principal, scope = identity.Principal, identity.PortabilityScope
	}
	var prior *executor.AffinitySession
	if anchor != "" {
		session, exists := state.AffinitySessions[anchor]
		if exists {
			if session.Engine != selected {
				return nil, ctx, nil, 0, continuity("SESSION_CONTEXT_TRANSFER_UNAVAILABLE")
			}
			if base.ParkedStart != nil && state.ImportedFrom != "" {
				if err := checkParkedSession(session, stage, principal, scope); err != nil {
					return nil, ctx, nil, 0, err
				}
			}
			prior = &session
		} else {
			if anchor != name || base.ParkedStart != nil && base.ParkedStart.Origin == anchor {
				return nil, ctx, nil, 0, continuity("SESSION_AFFINITY_MISSING")
			}
			for _, visit := range state.StageVisits {
				if visit.Stage == anchor {
					return nil, ctx, nil, 0, continuity("SESSION_AFFINITY_MISSING")
				}
			}
		}
	}
	profile := w.placementProfile
	if profile == (executor.PlacementExecutionProfile{}) {
		profile, _ = executor.BuiltinPlacementExecutionProfile("pool")
	}
	mode, adapter := "engine", ""
	var fresh FreshInvocationObserver
	if executor.NativeSessionAdapterWithProfile(profile, stage.Adapter) {
		stage.Session = &executor.StageSession{Directory: c.SessionDirectory, Principal: principal, PortabilityScope: scope, SourceRoot: c.ScopeID, RunID: c.Run.RunID, Resume: prior}
	} else if anchor != "" || (independent != "" && c.Run.Placement != "adhoc") {
		return nil, ctx, nil, 0, continuity("SESSION_RESUME_UNAVAILABLE")
	} else if independent != "" {
		author := state.AffinitySessions[independent]
		fresh, _ = w.stageIdentityResolver.(FreshInvocationObserver)
		authorStage, authorErr := executor.ResolveExecution(*base, &process.ExecutionSettings{Engine: author.Engine})
		if fresh == nil || author.Principal != c.AuthorRef || author.SessionID == "" || authorErr != nil ||
			!executor.NativeSessionAdapterWithProfile(profile, authorStage.Adapter) ||
			!executor.ValidFreshEngines(c.Run.Placement, stage.Adapter, selected, author.Engine) {
			return nil, ctx, nil, 0, continuity("STAGE_IDENTITY_UNAVAILABLE")
		}
		mode, adapter = executor.FreshProcessMode, stage.Adapter
	}
	applyStageSettings(lease, stage)
	engine, err := w.engineFactory(selected)
	if err != nil {
		if independent != "" {
			err = errors.Join(continuity(executor.StageEngineUnavailable), err)
		}
		return nil, ctx, nil, 0, err
	}
	receipt, err := w.runStates.Apply(ctx, state.Revision, executor.RunStateMutation{
		Kind: "begin_visit", Stage: name, Anchor: anchor, ActorRef: principal, SelectedEngine: selected,
		IndependentOf: independent, ArtifactDeclarationDigest: executor.ArtifactDeclarationDigest(def.States[name]),
		Mode: mode, Adapter: adapter,
	})
	if err != nil {
		return nil, ctx, nil, 0, err
	}
	visit := uint64(len(state.StageVisits) + 1)
	if w.stageProvenance == nil {
		w.stageProvenance = &stageProvenanceLog{}
	}
	w.stageProvenance.record(executor.StageEngineProvenance{
		Stage: name, Engine: stage.Engine, Model: stage.Model,
		Source: executor.StageProvenanceSource(base, name, settings),
	})
	stop := executor.StopRunOutput(ctx, executor.StartOutputFlushLoop(ctx, lease.LeaseToken, engine, w.reporter, executor.OutputFlushInterval))
	w.finalizer.SetOutputStop(stop)
	if fresh != nil {
		head := StageIdentity{Principal: principal, PortabilityScope: scope}
		ctx = executor.WithFreshLaunch(ctx, principal, func(ctx context.Context, nonce string) error {
			if err := fresh.ObserveFreshInvocation(ctx, c, name, visit, head); err != nil {
				return &executor.SessionContinuityError{Reason: "STAGE_IDENTITY_UNAVAILABLE", Err: err}
			}
			_, err := w.runStates.Apply(ctx, receipt.Revision, executor.RunStateMutation{
				Kind: "observe_launch", Visit: visit, Stage: name, ActorRef: principal,
				SelectedEngine: selected, Adapter: adapter, LaunchNonce: nonce,
			})
			if err != nil {
				return &executor.RunStateRecoveryError{Err: err}
			}
			return nil
		})
		return engine, ctx, stop, visit, nil
	}
	observe := func(ctx context.Context, session executor.AffinitySession) error {
		if session.Engine != selected || session.Principal != principal || session.PortabilityScope != scope || (prior != nil && session.SessionID != prior.SessionID) {
			return &executor.RunStateRecoveryError{Err: errors.New("native session observation mismatch")}
		}
		current, e := w.runStates.Load(ctx, base.Run.RunID)
		if e != nil {
			return &executor.RunStateRecoveryError{Err: e}
		}
		_, e = w.runStates.Apply(ctx, current.Revision, executor.RunStateMutation{Kind: "observe_session", Visit: visit, Session: session})
		if e == nil && independent != "" {
			if priorAuthor := state.AffinitySessions[independent]; session.SessionID == priorAuthor.SessionID {
				return continuity("STAGE_IDENTITY_COLLISION")
			}
			if observer, ok := w.stageIdentityResolver.(StageInvocationObserver); ok {
				e = observer.ObserveStageInvocation(ctx, c, name, visit, session)
			}
		}
		return e
	}
	return engine, executor.WithSessionObserver(ctx, observe), stop, visit, nil
}

func (w *WorkflowRunner) completeStage(ctx context.Context, visit uint64, output gate.StageOutput) error {
	state, err := w.runStates.Load(ctx, w.stageBaseline.Run.RunID)
	if err != nil {
		return &executor.RunStateRecoveryError{Err: err}
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return &executor.RunStateRecoveryError{Err: err}
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	w.finalizer.NoteWorkProductDeliveryAttempt()
	_, err = w.runStates.Apply(ctx, state.Revision, executor.RunStateMutation{Kind: "complete_visit", Visit: visit, Output: executor.RunStateArtifact{Reference: "inline:sha256:" + digest, Digest: digest, Content: string(raw)}})
	return err
}

func (w *WorkflowRunner) finalizeProcessObservation(ctx context.Context, lease *executor.TaskLease, workspace *executor.Workspace, name string, err error) (bool, error) {
	return executor.FinalizeProcessObservation(ctx, w.finalizer, err, func(failure *executor.ExecutionFailureError) (executor.EscalationEvent, error) {
		return w.buildHumanReviewEvent(ctx, lease, workspace, name, "engine", failure.Reason, failure.Message, nil, buildStateEscalationMetadata(name, "engine", workspace))
	})
}

func (w *WorkflowRunner) stageExecutionError(ctx context.Context, lease *executor.TaskLease, workspace *executor.Workspace, name string, err error) error {
	if handled, result := w.finalizeProcessObservation(ctx, lease, workspace, name, err); handled {
		return result
	}
	var failure *executor.SessionContinuityError
	var native *executor.ExecutionFailureError
	reason, message := "", ""
	if errors.As(err, &failure) {
		reason, message = failure.Reason, failure.Message
	} else if errors.As(err, &native) && native.InspectionRequired {
		reason, message = native.Reason, native.Message
	} else {
		return err
	}
	if message == "" {
		message = reason
	}
	message, truncated := executor.NormalizeFailureMessage(message)
	metadata := buildStateEscalationMetadata(name, "engine", workspace)

	var cause error
	if native != nil {
		cause = native
	}
	var unavailable *executor.EngineUnavailableError
	if errors.As(err, &unavailable) {
		cause = unavailable
	}
	var required *executor.ExecutorRequiredError
	if errors.As(err, &required) {
		cause = required
	}
	event, buildErr := w.buildHumanReviewEvent(ctx, lease, workspace, name, "engine", reason, message, nil, metadata)
	if buildErr != nil {
		return buildErr
	}
	return w.submitHumanReviewFinalization(ctx, executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportEscalate, Event: event}, Diagnostic: &executor.FailureDiagnostic{Reason: reason, Message: message, MessageTruncated: truncated}}, "workflow escalated", cause)
}

// applyStageSettings is the only place stage execution writes an engine, model
// or options onto a lease, and stageLease is the stage's own value from
// augmentLeaseForWorkflowPrompt. The lease the caller holds keeps what was
// leased (ADR 0022 section 2); a source guard pins both halves.
func applyStageSettings(stageLease *executor.TaskLease, stage *executor.StageExecution) {
	stageLease.RequiredEngine = stage.Engine
	stageLease.Contract.Model = stage.Model
	stageLease.Contract.ExecutorOptions = maps.Clone(stage.Options)
	stageLease.StageExecution = stage
}

func resolvedStageSettings(base *executor.TaskLease, settings *process.ExecutionSettings) (*executor.StageExecution, error) {
	return executor.ResolveExecution(*base, settings)
}

func (w *WorkflowRunner) stagePortabilityScope(c executor.RunStateContext, workspace, engine, adapter, principal string) (string, error) {
	portable := w.managedWorkspace && w.stageBaseline != nil && w.stageBaseline.CapturePark && adapter == "codex" && c.Subject.TaskRef != "" && c.Subject.TaskRef == w.stageBaseline.TaskID
	if w.rangePlan == nil && !portable {
		return digestValue([]string{c.ScopeID, workspace, engine, adapter, principal})
	}
	return digestValue([]string{c.ScopeID, c.Subject.Owner, c.Subject.Store, c.Subject.TaskRef, c.Workflow.SHA256, engine, adapter, principal})
}
