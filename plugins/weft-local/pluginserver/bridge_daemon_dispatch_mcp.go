package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/provenance"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
)

// daemonDispatchMCPBackend serves the MCP DaemonTool dispatch protocol from
// inside the plugin process. It is read-mostly (hydrate/task_get/process/
// prerequisite/config) plus the redispatch reopen/rollback lifecycle writes.
// The writes route through service.TaskService with the same forced transition
// options as the former in-process dispatch adapter.
type daemonDispatchMCPBackend struct {
	store              storage.Store
	root               string
	taskSvc            *pluginservice.TaskService
	hydrator           executor.Hydrator
	processDefinitions *pluginservice.WorkflowProcessDefinitionLookup
	prerequisites      *pluginservice.SDLCPrerequisitePolicy
	provenanceReporter provenance.ProvenanceReporter
}

// newDaemonDispatchMCPBackend constructs the backend from the plugin's open
// store. It reuses the same store as the scheduler/lifecycle bridges so all
// stdio handlers observe one schema version against one database.
func newDaemonDispatchMCPBackend(p *weftlocal.Plugin) (*daemonDispatchMCPBackend, error) {
	// p.Store() already returns the concrete plugin storage.Store; it
	// satisfies the narrow read surfaces these services depend on
	// (WorkSessionStore, the hydrator sdlcStore, TaskGetter).
	store := p.Store()

	// The project root comes from the sanctioned DaemonCapabilities surface,
	// not a public Plugin.ProjectRoot() — that accessor was deliberately
	// removed as a boundary leak. It is needed because process definitions
	// resolve a project-local .weft/process.yaml override ahead of the
	// bundled workflows; without it this backend would evaluate the wrong
	// (and possibly looser) definition for an overriding project.
	//
	// The SAME lookup instance serves the prerequisite policy and
	// workflow_start_state: both must resolve the task's process through the
	// identical tiered loader, and the lookup caches per process name, so
	// sharing it also avoids a second bundled-workflow parse at boot.
	processDefinitions := pluginservice.NewWorkflowProcessDefinitionLookup(store, p.DaemonCapabilities().ProjectRoot())
	prerequisites := pluginservice.NewSDLCPrerequisitePolicy(
		pluginservice.WithPrerequisiteReleaseStore(store),
		pluginservice.WithPrerequisiteProcessDefinitions(processDefinitions))
	return &daemonDispatchMCPBackend{
		store: store, root: p.DaemonCapabilities().ProjectRoot(),
		taskSvc:            pluginservice.NewTaskService(pluginservice.DepsFromFullStore(store)),
		hydrator:           runtimeexecutor.NewHydrator(store),
		processDefinitions: processDefinitions,
		prerequisites:      prerequisites,
		provenanceReporter: pluginservice.NewSDLCProvenanceReporter(store, prerequisites, store),
	}, nil
}

// RegisterDaemonDispatchMCPHandlers wires the MCP dispatch handlers onto the
// "daemon" component. Returns ["daemon"] for InitResponse merge. A construction
// failure (a boot-time programmer/configuration error) is returned so the
// plugin process exits cleanly at boot (cmd/weft-local/main.go) instead of
// panicking from a subprocess, like the other daemon bridge registration
// functions.
func RegisterDaemonDispatchMCPHandlers(r *Registry, p *weftlocal.Plugin) ([]string, error) {
	b, err := newDaemonDispatchMCPBackend(p)
	if err != nil {
		return nil, fmt.Errorf("RegisterDaemonDispatchMCPHandlers: %w", err)
	}

	return registerDaemonMethods(r, []daemonMethod{
		{daemon.MethodHydrateTask, b.handleHydrateTask},
		{hostproto.MethodMetrics, b.handleMetrics},
		{daemon.MethodTaskGet, b.handleTaskGet},
		{daemon.MethodTaskCreate, b.handleTaskCreate},
		{daemon.MethodTaskProjectProcessName, b.handleTaskProjectProcessName},
		{daemon.MethodTaskReopenForRedispatch, b.handleTaskReopenForRedispatch},
		{daemon.MethodTaskRestoreEscalated, b.handleTaskRestoreEscalated},
		{daemon.MethodTaskDispatchConfig, b.handleTaskDispatchConfig},
		{daemon.MethodPrerequisiteCheck, b.handlePrerequisiteCheck},
		{daemon.MethodActiveProvenance, b.handleActiveProvenance},
		{daemonproto.MethodWorkflowStartState, b.handleWorkflowStartState},
	}), nil
}

func (b *daemonDispatchMCPBackend) handleHydrateTask(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemon.HydrateTaskParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.TaskID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "hydrate_task requires task_id")
	}
	quest, err := b.hydrator.Hydrate(ctx, map[string]any{"task_id": p.TaskID})
	if err != nil {
		return nil, workerProtocolError("INTERNAL", fmt.Sprintf("hydrate task %s: %v", p.TaskID, err))
	}
	return marshalWorkerResult(daemon.HydrateTaskResult{Quest: quest})
}

func (b *daemonDispatchMCPBackend) handleTaskGet(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemon.TaskGetParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.TaskID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "task_get requires task_id")
	}
	task, err := b.taskSvc.Get(ctx, p.TaskID)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return marshalWorkerResult(daemon.TaskGetResult{Found: false})
		}
		return nil, workerProtocolError("INTERNAL", fmt.Sprintf("load task %s: %v", p.TaskID, err))
	}
	if task == nil {
		return marshalWorkerResult(daemon.TaskGetResult{Found: false})
	}
	return marshalWorkerResult(daemon.TaskGetResult{
		Found: true,
		Task:  dispatchTaskWireFromTask(task),
	})
}

func (b *daemonDispatchMCPBackend) handleTaskCreate(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemon.TaskCreateParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.ContainerID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "task_create requires container_id")
	}
	if p.Title == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "task_create requires title")
	}
	task, err := b.taskSvc.Create(ctx, model.CreateTask{
		ProjectID:   p.ContainerID,
		Title:       p.Title,
		Description: p.Description,
		Priority:    p.Priority,
	})
	if err != nil {
		return nil, workerProtocolError("INTERNAL", fmt.Sprintf("create task: %v", err))
	}
	return marshalWorkerResult(daemon.TaskCreateResult{TaskID: task.ID})
}

func (b *daemonDispatchMCPBackend) handleTaskProjectProcessName(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemon.TaskProjectProcessNameParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.TaskID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "task_project_process_name requires task_id")
	}
	processName, err := b.taskSvc.ProjectProcessNameForTask(ctx, p.TaskID)
	if err != nil {
		return nil, workerProtocolError("INTERNAL", fmt.Sprintf("resolve project process for task %s: %v", p.TaskID, err))
	}
	return marshalWorkerResult(daemon.TaskProjectProcessNameResult{ProcessName: processName})
}

func (b *daemonDispatchMCPBackend) handleTaskReopenForRedispatch(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemon.TaskReopenForRedispatchParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.TaskID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "task_reopen_for_redispatch requires task_id")
	}
	if p.Claimant == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "task_reopen_for_redispatch requires claimant")
	}
	return nil, retiredDispatchMutation()

}

func (b *daemonDispatchMCPBackend) handleTaskRestoreEscalated(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemon.TaskRestoreEscalatedParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.TaskID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "task_restore_escalated requires task_id")
	}
	return nil, retiredDispatchMutation()

}

const completionEvidenceQuestion = `No gate produced an evaluated pass. Declare verification.commands in .weft/verification.yaml as shown under "Declare a repository verification command" (weft docs get --topic first-use-recipes), then rerun.`

func (b *daemonDispatchMCPBackend) handleTaskDispatchConfig(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
	return marshalWorkerResult(daemon.TaskDispatchConfigResult{
		EscalatedState: string(model.TaskStatusEscalated), CompletionEvidenceQuestion: completionEvidenceQuestion,
	})
}

func (b *daemonDispatchMCPBackend) handlePrerequisiteCheck(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemon.PrerequisiteCheckParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.TaskID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "prerequisite_check requires task_id")
	}
	return b.withPolicyTask(ctx, p.TaskID, prerequisiteTaskFailure, func(store storage.Store, task *model.Task) (json.RawMessage, error) {
		policy := b.prerequisites
		if schedulerPolicySelection(ctx) != nil {
			policy = pluginservice.NewSDLCPrerequisitePolicy(pluginservice.WithPrerequisiteReleaseStore(store), pluginservice.WithPrerequisiteProcessDefinitions(pluginservice.NewWorkflowProcessDefinitionLookup(store, b.root)))
		}

		result, err := policy.CheckPrerequisites(ctx, task, p.Force)
		if err != nil {
			return nil, workerProtocolError("INTERNAL", err.Error())
		}

		primers := make([]daemon.PrimerRefWire, len(result.RequiredPrimers))
		for i, p := range result.RequiredPrimers {
			primers[i] = daemon.PrimerRefWire{Type: p.Type, State: p.State}
		}
		return marshalWorkerResult(daemon.PrerequisiteCheckResult{
			MayBegin:        result.MayBegin,
			Reason:          result.Reason,
			RequiredPrimers: primers,
		})
	})
}

func (b *daemonDispatchMCPBackend) handleActiveProvenance(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemon.ActiveProvenanceParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	statuses, err := b.provenanceReporter.ActiveProvenance(ctx, p.RepoRoot)
	if err != nil {
		return nil, err
	}
	return marshalWorkerResult(daemon.ActiveProvenanceResult{
		PolicyOwner: b.provenanceReporter.PolicyOwner(),
		Statuses:    statuses,
	})
}

func dispatchTaskWireFromTask(task *model.Task) *daemon.DispatchTaskWire {
	if task == nil {
		return nil
	}
	return &daemon.DispatchTaskWire{
		ID:          task.ID,
		Title:       task.Title,
		Status:      string(task.Status),
		ContainerID: task.ProjectID,
		ScopeID:     task.ReleaseID,
	}
}

func retiredDispatchMutation() error {
	return daemonproto.RetiredDispatchMutation()
}
