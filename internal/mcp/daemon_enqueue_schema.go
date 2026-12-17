package mcp

import (
	"encoding/json"
	"fmt"
	"slices"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/placement"
)

type enqueueProperty struct {
	name   string
	option gomcp.ToolOption
}

func enqueueString(name string, options ...gomcp.PropertyOption) enqueueProperty {
	return enqueueProperty{name, gomcp.WithString(name, options...)}
}

func enqueueBoolean(name string, options ...gomcp.PropertyOption) enqueueProperty {
	return enqueueProperty{name, gomcp.WithBoolean(name, options...)}
}

// Shared daemon properties are declared here when enqueue consumes them.
func daemonEnqueueProperties() []enqueueProperty {
	return []enqueueProperty{
		enqueueString("placement", gomcp.Description("For enqueue: pool queues work (default); adhoc runs once with host-owned authority; a registered placement name dispatches a stored task to its plugin."), gomcp.DefaultString(placement.Default)),
		enqueueString("commit_identity", gomcp.Description("Ad hoc Git author and committer as Name <email>, overriding managed.commit_identity for this run.")),
		enqueueString("image_selection", gomcp.Description("Optional image selection for a named placement. The placement provider resolves this reference.")),
		enqueueString("task_id",
			gomcp.Description("Task ID for enqueue/result/cancel/requeue actions. Use enqueue with placement=pool (default) for queued execution or placement=adhoc for synchronous single-shot execution."),
		),
		enqueueString("prompt",
			gomcp.Description("Freeform execution input for enqueue. An ad hoc prompt without a task ID creates no task."),
		),
		enqueueString("project_id",
			gomcp.Description("Project ID for placement=pool prompt enqueue: when enqueuing with a prompt (no task_id), the task is created in this project. This is the host daemon tool's own parameter; the plugin task-create wire is neutral (ContainerID)."),
		),
		enqueueString("root",
			gomcp.Description("Ad hoc source root must match the session project. The run uses a separate per-lease workspace."),
		),
		enqueueString("executor",
			gomcp.Description("Executor name. Required for scale and for target=remote enqueue. "+dispatch.LocalExecutorSelectionHelp+" Redispatch defaults to the escalated run's recorded engine and refuses when none was recorded, so executor is required there only to override that recorded engine."),
		),
		enqueueString("model",
			gomcp.Description("Optional model override. If omitted, the worker uses its default model. Use `action=models` to list available models."),
		),
		enqueueString("workflow",
			gomcp.Description("Workflow process name. Applies to the selected placement. Stored tasks require a resolved workflow. Omit this to use the active project workflow."),
		),
		enqueueBoolean("force",
			gomcp.Description("Apply force to stored-task prerequisite policy after workflow resolution. For taskless ad hoc prompts, skip automatic selection."),
		),
		enqueueString("target_root",
			gomcp.Description("Target a worker in a different project directory (for enqueue). By default tasks route to workers matching the current session's project root. Use this to enqueue work to a worker in another directory."),
		),
		enqueueString("target",
			gomcp.Description("Enqueue target: omit to use the active queue. Use `target=remote` with `action=enqueue` for push-based remote provider execution with workspace upload and an explicit executor."),
		),
		enqueueString("admission_key", gomcp.Description("Optional producer admission key; generated when omitted and returned with run identity.")),
		enqueueString("provider_options",
			gomcp.Description("Opaque per-dispatch options forwarded verbatim to the selected dispatch provider (a JSON object of string values, or a JSON-encoded object string). The host does not interpret these keys; the provider owns their meaning and validation. Used for provider-specific execution tuning on target=remote dispatch."),
		),
	}
}

func withDaemonEnqueueProperties(tool *gomcp.Tool) {
	for _, property := range daemonEnqueueProperties() {
		property.option(tool)
	}
}

// DaemonEnqueueSchema projects the enqueue properties of the live daemon schema.
func DaemonEnqueueSchema() (toolName, actionName string, parameters []EnqueueParameter, err error) {
	tool := (&DaemonTool{}).Definition()
	action, ok := tool.InputSchema.Properties["action"].(map[string]any)
	if !ok {
		return "", "", nil, fmt.Errorf("daemon schema has no action property")
	}
	actions, ok := action["enum"].([]string)
	if !ok || !slices.Contains(actions, daemonEnqueueAction) {
		return "", "", nil, fmt.Errorf("daemon schema does not advertise enqueue")
	}
	properties := daemonEnqueueProperties()
	parameters = make([]EnqueueParameter, 0, len(properties))
	for _, property := range properties {
		schema, ok := tool.InputSchema.Properties[property.name].(map[string]any)
		if !ok {
			return "", "", nil, fmt.Errorf("invalid enqueue property %q", property.name)
		}
		parameter, err := projectEnqueueParameter(property.name, schema)
		if err != nil {
			return "", "", nil, err
		}
		parameters = append(parameters, parameter)
	}
	return tool.Name, daemonEnqueueAction, parameters, nil
}

func projectEnqueueParameter(name string, schema map[string]any) (EnqueueParameter, error) {
	kind, ok := schema["type"].(string)
	if !ok || (kind != "string" && kind != "boolean" && kind != "number" && kind != "integer") {
		return EnqueueParameter{}, fmt.Errorf("invalid type for enqueue property %q", name)
	}
	values, ok := schema["enum"].([]string)
	if _, exists := schema["enum"]; exists && !ok {
		return EnqueueParameter{}, fmt.Errorf("invalid enum for enqueue property %q", name)
	}
	var defaultValue string
	if raw, exists := schema["default"]; exists {
		switch value := raw.(type) {
		case string:
			defaultValue = value
		case bool, json.Number, float32, float64,
			int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
			encoded, err := json.Marshal(value)
			if err != nil {
				return EnqueueParameter{}, fmt.Errorf("invalid default for enqueue property %q: %w", name, err)
			}
			defaultValue = string(encoded)
		default:
			return EnqueueParameter{}, fmt.Errorf("invalid default for enqueue property %q", name)
		}
	}
	return EnqueueParameter{name, kind, defaultValue, values}, nil
}

// EnqueueParameter describes one property rendered in the dispatch reference.
type EnqueueParameter struct {
	Name, Type, Default string
	Values              []string
}
