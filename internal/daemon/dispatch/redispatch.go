package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	coreprocess "wefthq.dev/weft/core/process"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
)

// PrepareRedispatch checks workflow and consumer liveness before beginning a
// replacement session. Preparation owns cleanup until it returns the attempt.
func (s *Service) PrepareRedispatch(ctx context.Context, input RedispatchInput, dispatchCfg ConfigSnapshot) (*PreparedRedispatch, error) {
	return prepareAttempt(s, ctx, func(ctx context.Context) (*PreparedRedispatch, error) {
		return s.prepareRedispatch(ctx, input, dispatchCfg)
	})
}

func (s *Service) prepareRedispatch(ctx context.Context, input RedispatchInput, dispatchCfg ConfigSnapshot) (*PreparedRedispatch, error) {
	if err := s.checkAdmissionBinding(); err != nil {
		return nil, err
	}
	taskID, modelName := input.TaskID, input.Model
	if taskID == "" {
		return nil, errors.New("invalid: task_id is required for redispatch action")
	}
	if modelName == "" {
		return nil, errors.New("invalid: model is required for redispatch action")
	}
	var replacement *admissionstore.Record
	if record, q, found, err := s.lookupRecorded(ctx, "redispatch", input.AdmissionKey, input, dispatchCfg); err != nil {
		return nil, err
	} else if found {
		prepared, fresh, err := s.recordedRedispatch(ctx, record, q)
		if err != nil {
			return nil, err
		}
		if !fresh {
			return prepared, nil
		}
		replacement = &record
	}
	if s.deps.Hydration == nil || s.deps.Hydration.Lifecycle == nil || s.deps.Hydration.Hydrator == nil {
		return nil, errors.New("redispatch unavailable: task lifecycle and hydrator are required")
	}
	if s.deps.EscalationProvider == nil {
		return nil, errors.New("redispatch unavailable: escalation provider not configured")
	}
	task, esc, err := s.loadRedispatchContext(ctx, taskID)
	if err != nil {
		return nil, err
	}

	if replacement != nil {
		var frozen redispatchAdmissionSnapshot
		if err = json.Unmarshal(replacement.FrozenRequest, &frozen); err != nil {
			return nil, err
		}
		if frozen.Esc == nil {
			return nil, admissionstore.ErrConflict
		}
		pending, e := s.pendingForRedispatch(ctx, taskID)
		if e != nil {
			return nil, e
		}
		matched := false
		for _, candidate := range pending {
			if candidate != nil && candidate.ID == frozen.Esc.ID && candidate.TaskID == taskID {
				esc = candidate
				matched = true
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("recorded escalation is no longer pending: %w", admissionstore.ErrConflict)
		}
	}

	if s.deps.ProjectRoot == "" {
		return nil, s.refuseRedispatchWithoutConsumer(ctx, taskID)
	}
	probeLabels := map[string]string{}
	probeContract := daemonproto.EnqueueContract{}
	replayEnqueuer, replayQueue, _, err := s.redispatchEnqueuerAndContract(esc, probeLabels, &probeContract)
	if err != nil {
		return nil, err
	}
	if err := requireRunContract(ctx, replayEnqueuer); err != nil {
		return nil, err
	}
	key := input.AdmissionKey
	if key == "" {
		key = redispatchOperationKey(taskID, esc.ID)
	}
	identity, err := s.admissionIdentity("redispatch", replayQueue, key, input, dispatchCfg)
	if err != nil {
		return nil, err
	}
	if record, found, err := s.lookupAdmission(ctx, identity); err != nil {
		return nil, err
	} else if found && replacement == nil {
		prepared, fresh, e := s.recordedRedispatch(ctx, record, replayEnqueuer)
		if e != nil {
			return nil, e
		}
		if !fresh {
			return prepared, nil
		}
		replacement = &record
	}
	resolvedModelName, err := s.ResolveModelName(ctx, modelName)
	if err != nil {
		return nil, err
	}

	if task.Status != s.deps.Hydration.Lifecycle.EscalatedState() {
		return nil, fmt.Errorf("task %s is not escalated (status: %s)", taskID, task.Status)
	}
	wfSpec, err := s.buildRedispatchWorkflowSpec(ctx, task, esc, taskID)
	if err != nil {
		return nil, err
	}
	// A redispatch is a new run: its settings contract is frozen from this
	// attempt's snapshot and checked against the provider before any write. A
	// missing executor is refused after the consumer check, as before.
	execName := firstNonEmptyString(input.Executor, esc.ExecutorName, esc.Metadata["engine"])
	var settings coreexecutor.TaskContract
	if execName != "" {
		var def *coreprocess.ProcessDefinition
		if wfSpec != nil && wfSpec.ProcessYAML != "" {
			if def, err = wfSpec.EffectiveDefinition(); err != nil {
				return nil, err
			}
		}
		if settings, err = poolSettingsContract(ctx, replayEnqueuer, wfSpec, executionSettingsContract(wfSpec, def, execName, nil, dispatchCfg.ExecutorDefaults), dispatchCfg.ExecutorDefaults.HasOptions(execName), true); err != nil {
			return nil, err
		}
		if wfSpec != nil {
			staged := settings
			staged.Model = resolvedModelName
			if err := checkStageModels(wfSpec, execName, staged); err != nil {
				return nil, err
			}
		}
	}
	probeContract = withExecutionSettings(probeContract, settings)
	if err := ValidatePoolExecution(ctx, replayEnqueuer, EnqueueRequest{Workflow: wfSpec, Contract: probeContract}); err != nil {
		return nil, err
	}
	if replayQueue == "local" {
		if err := s.validatePoolGateContext(ctx, wfSpec, probeContract); err != nil {
			return nil, err
		}
	}
	// This refusal precedes every write, including session begin and reopen.
	if refusal := s.refuseRedispatchWithoutConsumer(ctx, taskID); refusal != nil {
		return nil, refusal
	}
	if execName == "" {
		return nil, errors.New("redispatch requires executor because the original executor was not captured in escalation metadata")
	}
	metadata := map[string]string{"escalation_id": esc.ID}
	if _, remote := s.deps.EscalationProvider.(RemoteSettlementProvider); remote || s.deps.DecisionSettlement != nil {
		metadata["settlement_contract"] = daemonproto.DispatchSettlementContract
		metadata["escalation_revision"] = esc.Metadata["_settlement_revision"]
		metadata["settlement_namespace"] = esc.Metadata["_settlement_namespace"]
	}
	if s.deps.DecisionContext != nil {
		metadata[daemonproto.OutsideDecisionContextRevision] = esc.Metadata[daemonproto.OutsideDecisionContextRevision]
	}
	return withPoolPreparation(s, ctx, identity, replayEnqueuer, WorkSessionBegin{AgentID: WorkSessionAgentRedispatch, TaskID: taskID, ReleaseID: task.ReleaseID, RepoRoot: s.deps.ProjectRoot, ExecutionSource: WorkSessionSourceRedispatch, Metadata: metadata}, func(sessionID, preparationID string) (*PreparedRedispatch, error) {
		spec, err := s.hydrateRedispatchSpecWithSession(ctx, taskID, sessionID)
		if err != nil {
			return nil, err
		}

		labels := map[string]string{}
		executionTimeout, _, _ := dispatchCfg.executorExecutionTimeout(nil, execName)
		contract := withExecutionSettings(daemonproto.EnqueueContract{
			ExecutionTimeout: ExecutionTimeoutContractStringFor(executionTimeout),
			RevisionBudget:   10,
			WorkspaceMode:    "worktree",
			Model:            resolvedModelName,
		}, settings)

		enqueuer, queueName, hint, err := s.redispatchEnqueuerAndContract(esc, labels, &contract)
		if err != nil {
			return nil, err
		}

		p := &PreparedRedispatch{preparationID: preparationID, service: s, ownership: &sessionOwnership{held: true}, enqueuer: enqueuer, request: EnqueueRequest{
			TaskID:         taskID,
			TaskSpec:       spec,
			RequiredEngine: execName,
			Labels:         labels,
			Contract:       contract,
			Workflow:       wfSpec}, esc: esc, outcome: RedispatchOutcome{
			TaskID:          taskID,
			Status:          "redispatched",
			Queue:           queueName,
			Workflow:        wfSpec.ProcessName,
			WorkflowState:   wfSpec.StartState,
			Executor:        execName,
			Model:           resolvedModelName,
			PreviousModel:   esc.Metadata["model"],
			GateName:        esc.Metadata["gate_name"],
			PreviousAttempt: parseEscalationAttemptCount(esc.Metadata["attempt_count"]),
			EscalationID:    esc.ID,
			Hint:            hint,
			SessionID:       sessionID}}
		p.replace = replacement
		if err := s.resolveRedispatch(ctx, identity, p); err != nil {
			return nil, err
		}
		return p, nil
	}, poolPreparationOptions{push: probeLabels[daemonproto.PlacementLabelDispatchMode] == daemonproto.DispatchModePush, explicitKey: true})
}
func (s *Service) loadRedispatchContext(ctx context.Context, taskID string) (*DispatchTask, *escalation.Escalation, error) {
	if s.deps.DecisionContext != nil {
		return s.loadNativeDecisionContext(ctx, taskID)
	}
	task, err := s.deps.Hydration.Lifecycle.Get(ctx, taskID)
	if err != nil {
		return nil, nil, fmt.Errorf("loading task %s: %v", taskID, err)
	}
	if task == nil {
		return nil, nil, fmt.Errorf("task %s not found", taskID)
	}

	pending, err := s.pendingForRedispatch(ctx, taskID)
	if err != nil {
		return nil, nil, fmt.Errorf("loading escalation context for task %s: %w", taskID, err)
	}
	esc, ok := latestPendingEscalationForTask(taskID, pending)
	if !ok {
		if task.Status != s.deps.Hydration.Lifecycle.EscalatedState() {
			return nil, nil, fmt.Errorf("task %s is not escalated (status: %s)", taskID, task.Status)
		}
		return nil, nil, fmt.Errorf("task %s is escalated but has no pending escalation context", taskID)
	}
	return task, esc, nil
}

func (s *Service) buildRedispatchWorkflowSpec(ctx context.Context, task *DispatchTask, esc *escalation.Escalation, taskID string) (*WorkflowEnqueueSpec, error) {
	var processName string
	var err error
	if s.deps.DecisionContext != nil {
		processName = esc.Metadata["_owner_process_name"]
		if s.deps.ProcessResolver != nil {
			active, e := s.deps.ProcessResolver.ActiveProjectWorkflow()
			if e != nil {
				return nil, e
			}
			if active != nil {
				processName = active.Definition.Name
			}
		}
	} else {
		processName, err = s.selectTaskWorkflow(ctx, taskID)
	}
	if err != nil {
		return nil, fmt.Errorf("resolving workflow for task %s: %v", taskID, err)
	}
	if processName == "" {
		return nil, fmt.Errorf("task %s has no configured workflow process to resume", taskID)
	}
	wfSpec, enqueuedProcess, err := s.ResolveWorkflowSpec(processName)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve workflow %q: %v", processName, err)
	}
	if err := s.validateTaskWorkflow(ctx, wfSpec, enqueuedProcess); err != nil {
		return nil, err
	}
	var recordedState *string
	if v, ok := esc.Metadata["workflow_state"]; ok {
		recordedState = &v
	}
	if err := s.ApplyPluginStartState(ctx, wfSpec, enqueuedProcess, taskID, task.Status, recordedState); err != nil {
		return nil, err
	}
	return wfSpec, nil
}

func (s *Service) hydrateRedispatchSpecWithSession(ctx context.Context, taskID, sessionID string) (json.RawMessage, error) {
	quest, err := s.deps.Hydration.Hydrator.Hydrate(ctx, map[string]any{"task_id": taskID})
	if err != nil {
		return nil, fmt.Errorf("failed to hydrate task %s: %v", taskID, err)
	}
	if quest == nil {
		return nil, fmt.Errorf("failed to hydrate task %s: hydrator returned no quest", taskID)
	}
	if err := s.hydrateKnowledgeContext(ctx, taskID, quest); err != nil {
		slog.WarnContext(ctx, "knowledge lookup failed during redispatch hydration",
			"task_id", taskID,
			"error", err,
		)
	}
	if sessionID != "" {
		if quest.Context.Extra == nil {
			quest.Context.Extra = map[string]any{}
		}
		quest.Context.Extra[WorkSessionExtraKey] = sessionID
	}
	spec, err := json.Marshal(quest)
	if err != nil {
		return nil, fmt.Errorf("failed to serialize task spec: %v", err)
	}
	return spec, nil
}

func (s *Service) redispatchEnqueuerAndContract(esc *escalation.Escalation, labels map[string]string, contract *daemonproto.EnqueueContract) (TaskEnqueuer, string, string, error) {
	if esc == nil || contract == nil {
		return nil, "", "", fmt.Errorf("redispatch unavailable: missing escalation context")
	}

	if s.deps.ProjectRoot != "" {
		labels[daemonproto.PlacementLabelProjectRoot] = s.deps.ProjectRoot
	}
	if workspaceURI := esc.Metadata["workspace_uri"]; workspaceURI != "" {
		if s.deps.Enqueuer == nil {
			return nil, "", "", fmt.Errorf("redispatch unavailable: no remote dispatch provider configured")
		}
		labels[daemonproto.PlacementLabelDispatchMode] = daemonproto.DispatchModePush
		contract.WorkspaceMode = "tarball"
		contract.WorkspaceURI = workspaceURI
		contract.WorkspaceSHA256 = esc.Metadata["workspace_sha256"]
		return s.deps.Enqueuer, "remote", "reused existing workspace tarball", nil
	}

	enqueuer, queueName, err := s.selectTaskEnqueuer("")
	if err != nil {
		return nil, "", "", err
	}
	return enqueuer, queueName, "", nil
}

func latestPendingEscalationForTask(taskID string, pending []*escalation.Escalation) (*escalation.Escalation, bool) {
	var latest *escalation.Escalation
	for _, esc := range pending {
		if esc == nil || esc.TaskID != taskID {
			continue
		}
		if latest == nil || esc.CreatedAt.After(latest.CreatedAt) {
			latest = esc
		}
	}
	return latest, latest != nil
}

func parseEscalationAttemptCount(raw string) int {
	var attempts int
	if raw != "" {
		_, _ = fmt.Sscanf(raw, "%d", &attempts)
	}
	return attempts
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (s *Service) recordedRedispatch(ctx context.Context, r admissionstore.Record, q TaskEnqueuer) (*PreparedRedispatch, bool, error) {
	var frozen redispatchAdmissionSnapshot
	if err := json.Unmarshal(r.FrozenRequest, &frozen); err != nil {
		return nil, false, err
	}
	state, err := s.journal().ReadSubmission(ctx, r)
	// Pending replay has no provider effect here; Submit retains its frozen
	// outcome and performs negotiation. Only cleanup requires this earlier gate.
	if err == nil && state.Sealed && !state.Compensated() {
		if e := requireLifecycleContract(ctx, q); e != nil {
			return nil, false, retainedLifecycleRefusal(e, r)
		}
	}
	if err == nil && state.Sealed {
		r.ObservedRecoveryGeneration = state.Generation
		if state.Provider != nil {
			err = s.compensateRecordedProvider(ctx, r, q)
		} else {
			err = s.journalCompensate(ctx, r)
		}
		if err != nil {
			p, e := s.replayRedispatch(ctx, r, q, frozen.Esc)
			return p, false, e
		}
		state, err = s.journal().ReadSubmission(ctx, r)
		if err != nil {
			return nil, false, err
		}
		if state.Compensated() {
			return nil, true, nil
		}
	}
	p, e := s.replayRedispatch(ctx, r, q, frozen.Esc)
	return p, false, e
}
