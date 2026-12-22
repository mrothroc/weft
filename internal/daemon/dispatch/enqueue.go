package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"wefthq.dev/weft/core/plugin/daemonproto"
	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/dispatchoptions"
	"wefthq.dev/weft/internal/executor"
)

// operatorMessage is a complete operator-facing refusal, rather than an error
// chain fragment. Its punctuation is part of the surface's rendering contract.
type operatorMessage string

func (m operatorMessage) Error() string { return string(m) }

// PrepareEnqueue may create a task, reserve a session and upload a workspace.
// On preparation failure, the provider conditionally releases the unpublished
// reservation owned by this attempt. Once published, the recorded admission
// governs cleanup.
func (s *Service) PrepareEnqueue(ctx context.Context, input EnqueueInput, dispatchCfg ConfigSnapshot) (*PreparedEnqueue, error) {
	return prepareAttempt(s, ctx, func(ctx context.Context) (*PreparedEnqueue, error) {
		return s.prepareEnqueue(ctx, input, dispatchCfg)
	})
}

func (s *Service) prepareEnqueue(ctx context.Context, input EnqueueInput, dispatchCfg ConfigSnapshot) (*PreparedEnqueue, error) {
	kind := "enqueue"
	if input.SchedulerOrigin != nil {
		kind = "scheduler"
		if _, ok := schedulerSelection(ctx); !ok {
			return nil, daemonproto.LifecycleInvalid("scheduler_selection")
		}
	}
	if err := s.checkAdmissionBinding(); err != nil {
		return nil, err
	}
	if record, q, found, err := s.lookupRecorded(ctx, kind, input.AdmissionKey, input, dispatchCfg); err != nil {
		return nil, err
	} else if found {
		if kind == "scheduler" {
			state, e := s.journal().ReadSubmission(ctx, record)
			if e != nil {
				return nil, e
			}
			if state.Compensated() {
				return s.prepareSchedulerReplacement(ctx, record, input, dispatchCfg, q)
			}
		}
		return s.replayEnqueue(ctx, record, q, input.TaskID != "")
	}
	taskID, prompt, execName, modelName := input.TaskID, input.Prompt, input.Executor, input.Model
	root, workflow, force, targetRoot, target, projectID := input.Root, input.Workflow, input.Force, input.TargetRoot, input.Target, input.ProjectID
	taskIDProvidedAtEntry := taskID != ""
	if isPushTarget(target) {
		if execName == "" {
			return nil, operatorMessage(
				"executor is required for target=remote (e.g., executor=opencode). " +
					"If model is omitted, the remote worker uses its default model. " +
					"Use daemon action=models to list available models.")
		}
	}

	enqueuer, queueName, err := s.selectTaskEnqueuer(target)
	if err != nil {
		return nil, err
	}
	// Resolve once, independently of the queue adapter. Keep omission errors at
	// their historical post-model boundary, but refuse invalid explicit or default names
	// before any task/session or provider-contract effects.
	resolvedEngine := execName
	var engineErr error
	if queueName == "local" {
		resolvedEngine, engineErr = ResolveRegistryEngine(s.deps.Registry, execName, dispatchCfg.DefaultExecutor)
		if (execName != "" || dispatchCfg.DefaultExecutor != "") && engineErr != nil {
			return nil, engineErr
		}
	}
	// The remote queue does not yet support provider self-selection: an omitted
	// engine uses the configured default, otherwise its refusal is deferred to the
	// same post-model boundary as the local omission, still before any journal,
	// receipt, task-creation or work-session effect. Explicit names are forwarded
	// unchanged.
	if queueName == "remote" && execName == "" {
		if dispatchCfg.DefaultExecutor != "" {
			resolvedEngine = dispatchCfg.DefaultExecutor
		} else {
			engineErr = RemoteEngineRequiredError(OfferedExecutors(execName, s.deps.Registry.RegisteredNames, s.deps.Registry.InventoryNames))
		}
	}

	// Only fresh ordinary remote requests may defer the first provider probe.
	resolver, ok := enqueuer.(PoolOptionsResolver)
	resolve := kind == "enqueue" && continuing(ctx) == nil && (queueName == "remote" || queueName == pushQueue) && ok && resolver.DeclaresPoolOptions()
	if !resolve {
		if err := requireRunContract(ctx, enqueuer); err != nil {
			return nil, err
		}
	}
	if taskID == "" && prompt == "" {
		return nil, errors.New("invalid: task_id or prompt is required for enqueue")
	}
	routingRoot := s.deps.ProjectRoot
	if targetRoot != "" {
		if !dispatchCfg.AllowCrossDirectory {
			return nil, errors.New("cross-directory enqueue is disabled in daemon config (worker.allow_cross_directory: false)")
		}
		routingRoot = targetRoot
	}

	identity, err := s.admissionIdentity(kind, queueName, input.AdmissionKey, input, dispatchCfg)
	if err != nil {
		return nil, err
	}
	// A frozen admission is reconciled even if accepted work advanced task policy.
	if record, found, err := s.lookupAdmission(ctx, identity); err != nil {
		return nil, err
	} else if found {
		return s.replayEnqueue(ctx, record, enqueuer, taskIDProvidedAtEntry)
	}
	// Replays retain the frozen options. Check fresh input before preparation effects.
	providerOptions := cloneOptions(input.ProviderOptions)
	if err := dispatchoptions.ValidateCaller(providerOptions); err != nil {
		return nil, err
	}

	if resolve {
		providerOptions, err = resolvePoolOptions(ctx, resolver, target, providerOptions)
		if err != nil {
			return nil, err
		}
		if err = checkResolutionContext(ctx); err != nil {
			return nil, err
		}
		if err = requireRunContract(ctx, enqueuer); err != nil {
			return nil, err
		}
	}

	resolvedModelName, err := s.resolveRequestModel(ctx, execName, modelName)
	if err != nil {
		return nil, err
	}
	if engineErr != nil {
		return nil, engineErr
	}
	execName = resolvedEngine

	var quest *executor.Quest
	adhocPath := prompt != "" && !taskIDProvidedAtEntry
	var releaseIDForSession string
	var taskStatusForWorkflow string
	var frozenWorkflow *WorkflowEnqueueSpec
	var frozenProcess string
	var workflowErr error
	if taskIDProvidedAtEntry {
		lifecycleWired := s.deps.Hydration != nil && s.deps.Hydration.Lifecycle != nil
		policyWired := s.deps.PrerequisitePolicy != nil
		if lifecycleWired != policyWired {
			return nil, fmt.Errorf(
				"enqueue unavailable: prerequisite enforcement is expected for task %s but is misconfigured "+
					"(the prerequisite policy and task lifecycle must both be wired); refusing to dispatch without prerequisite enforcement", taskID)
		}
		var task *DispatchTask
		if lifecycleWired {
			task, err = s.deps.Hydration.Lifecycle.Get(ctx, taskID)
			if err != nil {
				return nil, fmt.Errorf("loading task %s for prerequisite check: %w", taskID, err)
			}
			if task == nil {
				return nil, fmt.Errorf("task %s not found", taskID)
			}
			releaseIDForSession = task.ReleaseID
			taskStatusForWorkflow = task.Status
		}
		if workflow == "" || force {
			workflow, frozenWorkflow, frozenProcess, err = s.resolveRequiredTaskWorkflow(ctx, taskID, workflow)
			if err != nil {
				if input.Workflow != "" {
					return nil, fmt.Errorf("failed to resolve workflow %q: %w", input.Workflow, err)
				}
				return nil, err
			}
		}
		if task != nil {
			result, policyErr := s.deps.PrerequisitePolicy(ctx, *task, force)
			if policyErr != nil {
				return nil, fmt.Errorf("prerequisite policy error: %w", policyErr)
			}
			if !result.MayBegin {
				return nil, errors.New(FormatDispatchBlocked(result))
			}
		}
	}
	// Ordinary explicit selections retain the historical error boundary inside
	// the preparation, after session and hydration checks and before upload.
	if workflow != "" && frozenWorkflow == nil {
		frozenWorkflow, frozenProcess, workflowErr = s.ResolveWorkflowSpec(workflow)
		if workflowErr == nil {
			if err := s.validateTaskWorkflow(ctx, frozenWorkflow, frozenProcess); err != nil {
				return nil, err
			}
		}
	}
	var def *coreprocess.ProcessDefinition
	if frozenWorkflow != nil {
		def, err = frozenWorkflow.EffectiveDefinition()
		if err != nil {
			return nil, err
		}
	}
	// The settings contract is frozen here, from this attempt's snapshot; a
	// replay reuses the recorded request rather than current defaults.
	settings := executionSettingsContract(frozenWorkflow, def, execName, input.ExecutorOptions, dispatchCfg.ExecutorDefaults)
	if workflowErr == nil {
		// Provider support is settled before task, session or upload effects.
		// A prompt-created task keeps the definition-initial cursor supplied by
		// ResolveWorkflowSpec, so its required artifact stages are known now;
		// an existing task's mapped start is checked again below.
		explicit := input.ExecutorOptions != nil || dispatchCfg.ExecutorDefaults.HasOptions(execName)
		if settings, err = poolSettingsContract(ctx, enqueuer, frozenWorkflow, settings, explicit, adhocPath); err != nil {
			return nil, err
		}
		if adhocPath {
			if err := CheckPoolExecutionRequest(EnqueueRequest{Workflow: frozenWorkflow, Contract: withExecutionSettings(daemonproto.EnqueueContract{}, settings)}); err != nil {
				return nil, err
			}
		}
		if frozenWorkflow != nil && adhocPath && queueName == "local" && routingRoot == s.deps.ProjectRoot {
			if err := s.validatePoolGateContext(ctx, frozenWorkflow, withExecutionSettings(daemonproto.EnqueueContract{}, settings)); err != nil {
				return nil, err
			}
		}
	}
	if frozenWorkflow != nil && !adhocPath {
		if err := s.ApplyPluginStartState(ctx, frozenWorkflow, frozenProcess, taskID, taskStatusForWorkflow, recordedCursor(ctx)); err != nil {
			return nil, err
		}
		if queueName == "local" && routingRoot == s.deps.ProjectRoot {
			if err := s.validatePoolGateContext(ctx, frozenWorkflow, withExecutionSettings(daemonproto.EnqueueContract{}, settings)); err != nil {
				return nil, err
			}
		}
	}
	// From the cursor the run enters, before task creation, the session or any
	// reservation. The worker resolves stages from this frozen contract, so the
	// rule holds for every queue.
	if frozenWorkflow != nil && workflowErr == nil {
		staged := settings
		staged.Model = resolvedModelName
		if err := checkStageModels(frozenWorkflow, execName, staged); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, ok := enqueuer.(GuardedProvider); !ok {
		return nil, NewProviderLifecycleUnavailable("selected daemon provider", "guarded provider", nil)
	}
	preparation := poolPreparationOptions{push: isPushTarget(target), explicitKey: input.AdmissionKey != ""}
	if taskID == "" {
		if s.deps.TaskCreator == nil {
			return nil, errors.New("adhoc enqueue requires task creator (not configured)")
		}
		if projectID == "" {
			return nil, errors.New("project_id is required when enqueuing with a prompt")
		}
		createTask := func() (string, error) {
			id, err := s.deps.TaskCreator.CreateTask(ctx, projectID, TruncateTitle(prompt, 120), prompt, "medium")
			if err != nil {
				return "", fmt.Errorf("failed to create adhoc task: %v", err)
			}
			taskID = id
			slog.Info("created adhoc task in data-service", "task_id", taskID)
			return id, nil
		}
		if preparation.push {
			preparation.createTask = createTask
		} else if _, err := createTask(); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return withPoolPreparation(s, ctx, identity, enqueuer, WorkSessionBegin{AgentID: WorkSessionAgentEnqueue, TaskID: taskID, ReleaseID: releaseIDForSession, RepoRoot: routingRoot, ExecutionSource: WorkSessionSourceEnqueue}, func(sessionID, preparationID string) (*PreparedEnqueue, error) {
		if prompt != "" {
			if s.deps.Hydration != nil && s.deps.Hydration.Hydrator != nil {
				hydrated, err := s.deps.Hydration.Hydrator.Hydrate(ctx, schedulerHydrationContext(ctx, taskID))
				if err != nil {
					slog.Warn("adhoc task hydration failed, using minimal spec", "task_id", taskID, "error", err)
				} else {
					quest = hydrated
				}
			}
			if quest == nil {
				quest = &executor.Quest{
					Task: executor.TaskIdentity{
						ID:          taskID,
						Title:       TruncateTitle(prompt, 120),
						Description: prompt,
					},
					AgentGuide: "",
				}
			}
		} else {
			hydrated, err := s.hydrateStoredTask(ctx, taskID, input.SchedulerOrigin != nil)
			if err != nil {
				return nil, err
			}
			quest = hydrated
		}
		if root != "" {
			if quest.Context.Extra == nil {
				quest.Context.Extra = map[string]any{}
			}
			quest.Context.Extra["root"] = root
		}
		if err := ctx.Err(); err != nil {
			return nil, err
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
		labels := map[string]string{}
		if routingRoot != "" {
			labels[daemonproto.PlacementLabelProjectRoot] = routingRoot
		}
		if isPushTarget(target) {
			labels[daemonproto.PlacementLabelDispatchMode] = daemonproto.DispatchModePush
		}
		executionTimeout, _ := dispatchCfg.executorExecutionTimeout(execName)
		contract := withExecutionSettings(daemonproto.EnqueueContract{
			ExecutionTimeout: ExecutionTimeoutContractStringFor(executionTimeout),
			RevisionBudget:   10,
			WorkspaceMode:    "worktree",
			Model:            resolvedModelName,
			ProviderOptions:  providerOptions,
		}, settings)
		if isPushTarget(target) && s.deps.WorkspaceUploader == nil {
			return nil, errors.New("remote enqueue unavailable: no workspace uploader configured")
		}

		submitReq := EnqueueRequest{
			TaskID:         taskID,
			TaskSpec:       spec,
			RequiredEngine: execName,
			Labels:         labels,
			Contract:       contract,
		}
		if workflowErr != nil {
			return nil, fmt.Errorf("failed to resolve workflow %q: %w", workflow, workflowErr)
		}
		if frozenWorkflow != nil {
			submitReq.Workflow = frozenWorkflow
		}
		// Admission must inspect the plugin-mapped start, not the YAML initial
		// state. This still precedes provider upload and queue submission effects.
		if err := ValidatePoolExecution(ctx, enqueuer, submitReq); err != nil {
			return nil, err
		}

		if isPushTarget(target) {
			uploadResult, err := UploadWithRetry(ctx, s.deps.WorkspaceUploader, taskID, routingRoot)
			if err != nil {
				if errors.Is(err, ErrWorkspaceTooLarge) {
					slog.Warn("workspace upload rejected: tarball too large",
						"task_id", taskID,
						"max_bytes", MaxWorkspaceUploadSize,
					)
					return nil, fmt.Errorf("workspace too large (limit: 1 GB). %s", ErrWorkspaceTooLarge.Error())
				}
				return nil, fmt.Errorf("workspace upload failed: %w", safeUploadFailure(err))
			}
			if uploadResult == nil {
				return nil, dispatchoptions.Refusal(dispatchoptions.Shape)
			}
			options, err := mergeWorkspaceProviderOptions(submitReq.Contract.ProviderOptions, uploadResult.ProviderOptions)
			if err != nil {
				return nil, err
			}
			submitReq.Contract.ProviderOptions = options
			submitReq.Contract.WorkspaceMode = "tarball"
			submitReq.Contract.WorkspaceURI = uploadResult.ArtifactURI
			submitReq.Contract.WorkspaceSHA256 = uploadResult.SHA256
		}

		p := &PreparedEnqueue{preparationID: preparationID, storedTask: taskIDProvidedAtEntry, service: s, ownership: &sessionOwnership{held: true}, enqueuer: enqueuer, request: submitReq, routingRoot: routingRoot, model: resolvedModelName, outcome: EnqueueOutcome{TaskID: taskID, Status: "enqueued", Queue: queueName, Workflow: workflow, Executor: execName, SessionID: sessionID}}
		if err := s.resolveEnqueue(ctx, identity, p); err != nil {
			return nil, err
		}
		return p, nil
	}, preparation)
}

func (s *Service) hydrateStoredTask(ctx context.Context, taskID string, scheduler bool) (*executor.Quest, error) {
	if s.deps.Hydration == nil || s.deps.Hydration.Hydrator == nil {
		return nil, errors.New("enqueue unavailable: task hydrator not configured; cannot hydrate task from the store for dispatch")
	}
	hydrated, err := s.deps.Hydration.Hydrator.Hydrate(ctx, schedulerHydrationContext(ctx, taskID))
	if err != nil {
		return nil, fmt.Errorf("failed to hydrate task %s: %v", taskID, err)
	}
	if hydrated == nil {
		return nil, fmt.Errorf("failed to hydrate task %s: hydrator returned no quest", taskID)
	}
	if scheduler && hydrated.Task.ID != taskID {
		return nil, daemonproto.LifecycleInvalid("scheduler_payload_task")
	}
	if err := s.hydrateKnowledgeContext(ctx, taskID, hydrated); err != nil {
		slog.WarnContext(ctx, "knowledge lookup failed during enqueue hydration",
			"task_id", taskID,
			"error", err,
		)
	}
	return hydrated, nil
}

// resolveRequestModel resolves the requested model and refuses a name that
// names a registered engine: model= and executor= are different parameters.
func (s *Service) resolveRequestModel(ctx context.Context, executor, model string) (string, error) {
	resolved, err := s.ResolveModelName(ctx, model)
	if err != nil {
		return "", err
	}
	if executor == "" && model != "" && s.deps.Registry != nil {
		for _, name := range s.deps.Registry.RegisteredNames() {
			if strings.EqualFold(model, name) {
				return "", operatorMessage(fmt.Sprintf(
					"model=%q looks like an engine name; did you mean executor=%q? "+
						"The model= parameter selects the AI model (e.g. gemini-3.7-flash), "+
						"while executor= selects the engine (e.g. claude, codex, opencode, pi).",
					model, model))
			}
		}
	}
	return resolved, nil
}

const (
	legacyPushTarget = "cloud"
	// pushQueue is the durable admission namespace and response queue label.
	pushQueue = "cloud"
)

func isPushTarget(target string) bool {
	return target == "remote" || target == legacyPushTarget
}

func (s *Service) selectTaskEnqueuer(target string) (TaskEnqueuer, string, error) {
	if isPushTarget(target) {
		if s.deps.Enqueuer == nil {
			return nil, "", errors.New("enqueue unavailable: no remote dispatch provider configured")
		}
		return s.deps.Enqueuer, pushQueue, nil
	}
	// Prefer the active remote enqueuer for polling workers when no push
	// target is selected. Fallback uses the local queue.
	if s.deps.Enqueuer != nil {
		return s.deps.Enqueuer, "remote", nil
	}
	if s.deps.LocalEnqueuer != nil {
		return s.deps.LocalEnqueuer, "local", nil
	}
	return nil, "", errors.New("enqueue unavailable: no enqueuer configured")
}

func TruncateTitle(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	if maxLen <= 0 {
		return ""
	}
	if maxLen == 1 {
		return "…"
	}
	return string(runes[:maxLen-1]) + "…"
}
