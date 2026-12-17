package mcp

import (
	"context"
	"errors"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/config"
)

// DispatchParams is the surface-neutral parameter bag for enqueuing a task to
// the worker queue. It mirrors the arguments the MCP daemon tool accepts for
// action=enqueue but carries no MCP wire type, so callers on any surface (the
// `weft tasks dispatch` CLI, the MCP tasks surface) can dispatch without
// constructing a gomcp request. Zero-valued string fields and an empty
// ProviderOptions map are omitted from the underlying request so the existing
// handler applies its own defaults exactly as it does for MCP callers.
type DispatchParams struct {
	// AdmissionKey identifies this producer admission; empty generates a key.
	AdmissionKey string
	// Placement selects the dispatch authority. Empty uses the default pool.
	Placement string
	// ImageSelection names an image choice understood by a named placement.
	ImageSelection string
	// TaskID selects an existing task to enqueue. Mutually exclusive with
	// Prompt (one is required).
	TaskID string
	// Prompt enqueues an ad-hoc task built from freeform text. Requires
	// ProjectID. Mutually exclusive with TaskID.
	Prompt string
	// ProjectID is required when enqueuing with Prompt (the ad-hoc task is
	// created in this project before it is queued).
	ProjectID string
	// Executor names the engine that must lease the task (e.g. claude, codex,
	// opencode). Required for push-based remote dispatch. Local dispatch uses an explicit name,
	// then daemon.yaml default_executor, then the sole automatic inventory engine.
	Executor string
	// Model overrides the executor's default model. Empty leaves the worker's
	// default in place.
	Model string
	// Root sets the working directory passed to the executor.
	Root string
	// Workflow names a process to run instead of a single execution cycle.
	Workflow string
	// Target selects the dispatch backend: empty for the active queue, or "remote"
	// for push-based remote provider execution.
	Target string
	// TargetRoot routes the task to a worker bound to a different project
	// directory (requires worker.allow_cross_directory).
	TargetRoot string
	// Force reaches prerequisite policy after stored-task workflow resolution.
	// For taskless ad hoc prompts, it skips automatic workflow selection.
	Force bool
	// ProviderOptions are opaque, per-dispatch options forwarded verbatim to
	// the selected dispatch provider. The host does not interpret the keys.
	ProviderOptions map[string]string
	// RunTimeout is an ad hoc per-run execution_timeout override. It is a
	// host-side field and is never serialized onto the MCP wire. Nil leaves the
	// stage, executor and daemon timeouts in force.
	RunTimeout     *time.Duration
	CommitIdentity config.CommitIdentity
}

// DispatchTask is the surface-neutral entry point for enqueuing a task to the
// worker queue. It is the single "dispatch" seam shared by the CLI
// (weft tasks dispatch) and the MCP surface: both reuse the EXACT enqueue
// implementation in handleEnqueue (hydration, workflow resolution, work-session
// tracking, prerequisite-policy dispatch-blocking, and remote or local enqueuer
// selection) rather than duplicating any of it. DispatchTask is a typed adapter
// over the guarded enqueue action that keeps the gomcp wire types encapsulated in
// this package.
//
// It returns the handler's rendered result text on success, and a Go error
// carrying the handler's error text when the result is rejected. Workflow and
// admission policy refusals preserve their types for the CLI. A guarded policy
// refusal also returns the rendered queue outcome for run correlation.
func (t *DaemonTool) DispatchTask(ctx context.Context, p DispatchParams) (string, error) {
	if t == nil {
		return "", errors.New("dispatch unavailable: no daemon tool configured")
	}

	args := map[string]any{"action": "enqueue"}
	if p.Placement != "" {
		args["placement"] = p.Placement
	}
	if p.ImageSelection != "" {
		args["image_selection"] = p.ImageSelection
	}
	if p.TaskID != "" {
		args["task_id"] = p.TaskID
	}
	if p.Prompt != "" {
		args["prompt"] = p.Prompt
	}
	if p.ProjectID != "" {
		// host-owned-neutral: "project_id" is the host daemon-enqueue tool's own
		// argument key. This args map is consumed by this package's
		// Handle(action=enqueue)/handleEnqueue (a host sink, not a plugin
		// component route); the value only reaches a plugin via CreateTask, whose
		// wire is already neutral (protocol_taskcreate maps it to ContainerID).
		args["project_id"] = p.ProjectID
	}
	if p.Executor != "" {
		args["executor"] = p.Executor
	}
	if p.CommitIdentity != (config.CommitIdentity{}) {
		args["commit_identity"] = p.CommitIdentity.String()
	}
	if p.Model != "" {
		args["model"] = p.Model
	}
	if p.Root != "" {
		args["root"] = p.Root
	}
	if p.Workflow != "" {
		args["workflow"] = p.Workflow
	}
	if p.Target != "" {
		args["target"] = p.Target
	}
	if p.TargetRoot != "" {
		args["target_root"] = p.TargetRoot
	}
	if p.Force {
		args["force"] = true
	}
	if p.AdmissionKey != "" {
		args["admission_key"] = p.AdmissionKey
	}
	if len(p.ProviderOptions) > 0 {
		args["provider_options"] = p.ProviderOptions
	}

	var req gomcp.CallToolRequest
	req.Params.Name = "daemon"
	req.Params.Arguments = args

	res, err := t.handle(ctx, req)
	text, _ := resultText(res)
	if err != nil {
		return text, err
	}
	if res != nil && res.IsError {
		if text == "" {
			text = "dispatch failed"
		}
		return "", errors.New(text)
	}
	return text, nil
}
