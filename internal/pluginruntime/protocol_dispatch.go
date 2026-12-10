package pluginruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type protocolDispatchLifecycle struct {
	router *plugin.ComponentRouter

	mu             sync.Mutex
	escalatedState string
	configLoaded   bool
}

// NewProtocolDispatchLifecycle returns an mcp.DispatchLifecycle backed by the
// active plugin's daemon-dispatch protocol surface.
func NewProtocolDispatchLifecycle(router *plugin.ComponentRouter) mcp.DispatchLifecycle {
	if router == nil {
		return nil
	}
	return &protocolDispatchLifecycle{router: router}
}

func (p *protocolDispatchLifecycle) Get(ctx context.Context, taskID string) (*mcp.DispatchTask, error) {
	var out daemon.TaskGetResult
	if err := routeDaemon(ctx, p.router, daemon.MethodTaskGet, daemon.TaskGetParams{TaskID: taskID}, &out); err != nil {
		return nil, err
	}
	if !out.Found || out.Task == nil {
		return nil, nil
	}
	return &mcp.DispatchTask{
		ID:        out.Task.ID,
		Title:     out.Task.Title,
		Status:    out.Task.Status,
		ProjectID: out.Task.ContainerID,
		ReleaseID: out.Task.ScopeID,
	}, nil
}

func (p *protocolDispatchLifecycle) ProjectProcessNameForTask(ctx context.Context, taskID string) (string, error) {
	var out daemon.TaskProjectProcessNameResult
	if err := routeDaemon(ctx, p.router, daemon.MethodTaskProjectProcessName, daemon.TaskProjectProcessNameParams{TaskID: taskID}, &out); err != nil {
		return "", err
	}
	return out.ProcessName, nil
}

func (p *protocolDispatchLifecycle) ReopenForRedispatch(ctx context.Context, taskID, reason, claimant string) error {
	return routeDaemon(ctx, p.router, daemon.MethodTaskReopenForRedispatch, daemon.TaskReopenForRedispatchParams{
		TaskID:   taskID,
		Reason:   reason,
		Claimant: claimant,
	}, nil)
}

func (p *protocolDispatchLifecycle) RestoreEscalated(ctx context.Context, taskID, reason string) error {
	return routeDaemon(ctx, p.router, daemon.MethodTaskRestoreEscalated, daemon.TaskRestoreEscalatedParams{
		TaskID: taskID,
		Reason: reason,
	}, nil)
}

func (p *protocolDispatchLifecycle) EscalatedState() string {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.configLoaded {
		return p.escalatedState
	}

	var out daemon.TaskDispatchConfigResult
	if err := routeDaemon(context.Background(), p.router, daemon.MethodTaskDispatchConfig, daemon.TaskDispatchConfigParams{}, &out); err != nil {
		return ""
	}
	p.escalatedState = out.EscalatedState
	p.configLoaded = true
	return p.escalatedState
}

type protocolHydrator struct {
	router *plugin.ComponentRouter
}

// NewProtocolHydrator returns an executor.Hydrator backed by the active
// plugin's daemon hydrate_task method.
func NewProtocolHydrator(router *plugin.ComponentRouter) executor.Hydrator {
	if router == nil {
		return nil
	}
	return &protocolHydrator{router: router}
}

func (p *protocolHydrator) Hydrate(ctx context.Context, contextMap map[string]any) (*executor.Quest, error) {
	taskID, ok := stringValue(contextMap["task_id"])
	if !ok || taskID == "" {
		return nil, fmt.Errorf("protocol hydrator requires task_id")
	}

	if _, captured := contextMap["work_item_payload"]; captured {
		if err := p.router.ValidateBindings("daemon.hydrate_task"); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		quest, err := daemon.NewQuestPayloadHydrator().Hydrate(ctx, contextMap)
		if err != nil {
			return nil, err
		}
		if quest.Task.ID != taskID {
			return nil, fmt.Errorf("scheduler payload does not match selected task")
		}
		return quest, nil
	}

	var out daemon.HydrateTaskResult
	if err := routeDaemon(ctx, p.router, daemon.MethodHydrateTask, daemon.HydrateTaskParams{TaskID: taskID}, &out); err != nil {
		return nil, err
	}
	return out.Quest, nil
}

func stringValue(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

// NewProtocolPrerequisitePolicy returns an mcp.PrerequisitePolicyFunc backed by
// the active plugin's prerequisite_check daemon method.
func NewProtocolPrerequisitePolicy(router *plugin.ComponentRouter) mcp.PrerequisitePolicyFunc {
	if router == nil {
		return nil
	}
	return func(ctx context.Context, task mcp.DispatchTask, force bool) (mcp.PrerequisiteResult, error) {
		var out daemon.PrerequisiteCheckResult
		if err := routeSchedulerPolicy(ctx, router, dispatch.SchedulerSelectionFromContext(ctx), daemon.MethodPrerequisiteCheck, daemon.PrerequisiteCheckParams{
			TaskID: task.ID,
			Force:  force,
		}, &out); err != nil {
			return mcp.PrerequisiteResult{}, err
		}

		primers := make([]mcp.PrimerRef, len(out.RequiredPrimers))
		for i, primer := range out.RequiredPrimers {
			primers[i] = mcp.PrimerRef{Type: primer.Type, State: primer.State}
		}
		return mcp.PrerequisiteResult{
			MayBegin:        out.MayBegin,
			Reason:          out.Reason,
			RequiredPrimers: primers,
		}, nil
	}
}

type protocolWorkSessionBeginner struct {
	router *plugin.ComponentRouter
}

// NewProtocolWorkSessionBeginner returns a work-session collaborator backed by
// the daemon lifecycle bridge's work_session_begin/work_session_end methods.
func NewProtocolWorkSessionBeginner(router *plugin.ComponentRouter) mcp.WorkSessionBeginner {
	if router == nil {
		return nil
	}
	return &protocolWorkSessionBeginner{router: router}
}

// workSessionBeginWire is the MCP-dispatch caller-side serialization VARIANT
// of daemonproto.WorkSessionBeginParams: same method, same field names, but
// executor_name/repo_root carry omitempty here because this path never stamps
// a worker executor and historically omitted the empty keys. The plugin
// handler decodes both forms identically; the omitempty variant is kept so
// this path's wire bytes stay exactly as they were. The method names and the
// result/end shapes are the shared daemonproto declarations.
type workSessionBeginWire struct {
	TaskID          string            `json:"task_id"`
	ExecutorName    string            `json:"executor_name,omitempty"`
	RepoRoot        string            `json:"repo_root,omitempty"`
	AgentID         string            `json:"agent_id,omitempty"`
	ExecutionSource string            `json:"execution_source,omitempty"`
	ReleaseID       string            `json:"release_id,omitempty"`
	Metadata        map[string]string `json:"metadata,omitempty"`
}

func (p *protocolWorkSessionBeginner) BeginWorkSession(ctx context.Context, begin mcp.WorkSessionBegin) (*mcp.WorkSessionRecord, error) {
	var raw json.RawMessage
	if err := routeDaemon(ctx, p.router, daemonproto.MethodWorkSessionBegin, workSessionBeginWire{
		TaskID:          begin.TaskID,
		RepoRoot:        begin.RepoRoot,
		AgentID:         begin.AgentID,
		ExecutionSource: begin.ExecutionSource,
		ReleaseID:       begin.ReleaseID,
		Metadata:        begin.Metadata,
	}, &raw); err != nil {
		return nil, err
	}
	out, err := daemonproto.DecodeWorkSessionBeginResult(raw)
	if err != nil {
		return nil, err
	}
	return &mcp.WorkSessionRecord{ID: out.SessionID, Resumed: out.Resumed}, nil
}

func (p *protocolWorkSessionBeginner) EndWorkSession(ctx context.Context, id string, status string) error {
	if id == "" {
		return nil
	}
	return routeDaemon(ctx, p.router, daemonproto.MethodWorkSessionEnd, daemonproto.WorkSessionEndParams{
		SessionID: id,
		Status:    status,
	}, nil)
}

var (
	_ mcp.DispatchLifecycle   = (*protocolDispatchLifecycle)(nil)
	_ executor.Hydrator       = (*protocolHydrator)(nil)
	_ mcp.WorkSessionBeginner = (*protocolWorkSessionBeginner)(nil)
)
