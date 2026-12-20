package mcp

import (
	"fmt"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/placement"
)

// dispatchService adapts composition-provided dependencies without resolving
// providers or adding another admission check.
func (t *DaemonTool) dispatchService() *dispatch.Service {
	return t.newDispatchService(nil, DispatchServiceOptions{})
}

// ForegroundDispatchService preserves typed outcomes and observes the existing
// run sink. Each caller gets its own immutable dependency copy.
func (t *DaemonTool) ForegroundDispatchService(wrap func(executor.EventSink) executor.EventSink) *dispatch.Service {
	return t.ForegroundDispatchServiceWithOptions(wrap, DispatchServiceOptions{})
}

// DispatchServiceOptions supplies dependencies for an individual dispatch service.
// Zero PreparationTimeout retains dispatch.DefaultPreparationTimeout.
type DispatchServiceOptions struct {
	PreparationTimeout time.Duration
}

// ForegroundDispatchServiceWithOptions constructs an independent foreground service.
func (t *DaemonTool) ForegroundDispatchServiceWithOptions(wrap func(executor.EventSink) executor.EventSink, options DispatchServiceOptions) *dispatch.Service {
	if t == nil {
		return nil
	}
	return t.newDispatchService(wrap, options)
}

func (t *DaemonTool) newDispatchService(wrap func(executor.EventSink) executor.EventSink, options DispatchServiceOptions) *dispatch.Service {
	var adhoc *dispatch.AdhocDeps
	if t.dispatch.adhoc != nil {
		copy := *t.dispatch.adhoc
		if wrap != nil {
			configured := copy.WrapSink
			copy.WrapSink = func(base executor.EventSink) executor.EventSink {
				if configured != nil {
					base = configured(base)
				}
				return wrap(base)
			}
		}
		adhoc = &copy
	}
	return dispatch.NewService(dispatch.Deps{
		Placements:           t.dispatch.placements,
		SourceRevision:       t.dispatch.sourceRevision,
		PreparationTimeout:   options.PreparationTimeout,
		ValidateTaskWorkflow: t.dispatch.validateTaskWorkflow,
		GateContextValidator: t.dispatch.gateContextValidator,
		Adhoc:                adhoc,
		AdmissionScope:       t.dispatch.admissionScope, ValidateBindings: t.validateBindings,
		Hydration: t.dispatch.hydration, Enqueuer: t.dispatch.enqueuer, LocalEnqueuer: t.dispatch.localEnqueuer,
		TaskCreator: t.dispatch.taskCreator, PrerequisitePolicy: t.provenance.prerequisitePolicy,
		WorkSessionBeginner: t.provenance.workSessionBeginner, WorkspaceUploader: t.dispatch.workspaceUploader,
		ProcessResolver: t.dispatch.processResolver, WorkflowStartStateResolver: t.dispatch.workflowStartStateResolver,
		EscalationProvider: t.observe.escalationProvider, EventSubscriber: t.observe.eventSubscriber,
		Registry: t.pool.registry, ModelCatalog: t.listModelCatalog,
		ConsumerLiveness: t.dispatch.consumerLiveness, Liveness: t.dispatch.liveness, ProjectRoot: t.dispatch.projectRoot,
		ConfigSource: t.dispatch.dispatchConfigSource, BootConfig: dispatch.ConfigSnapshot{AllowCrossDirectory: t.dispatch.allowCrossDirectory, ExecutionTimeout: t.dispatch.executionTimeout},
	})
}
func decodeEnqueueInput(req gomcp.CallToolRequest) (dispatch.EnqueueInput, error) {
	var input dispatch.EnqueueInput
	a := req.Params.Arguments
	key, err := decodeAdmissionKey(a["admission_key"])
	if err != nil {
		return input, err
	}
	input.AdmissionKey = key
	input.TaskID, _ = a["task_id"].(string)
	input.Prompt, _ = a["prompt"].(string)
	input.Executor, _ = a["executor"].(string)
	input.Model, _ = a["model"].(string)
	input.Root, _ = a["root"].(string)
	input.Workflow, _ = a["workflow"].(string)
	input.TargetRoot, _ = a["target_root"].(string)
	input.Target, _ = a["target"].(string)
	input.ProjectID, _ = a["project_id"].(string)
	input.Force, _ = a["force"].(bool)
	input.ProviderOptions, err = parseProviderOptions(a["provider_options"])
	return input, err
}

func decodeAdmissionKey(raw any) (string, error) {
	if raw == nil {
		return "", nil
	}
	key, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("admission_key must be a string")
	}
	return key, nil
}

func decodeDispatchInput(req gomcp.CallToolRequest) (dispatch.DispatchInput, error) {
	input, err := decodeEnqueueInput(req)
	if err != nil {
		return dispatch.DispatchInput{}, err
	}

	value := ""
	if raw := req.Params.Arguments["placement"]; raw != nil {
		var ok bool
		value, ok = raw.(string)
		if !ok {
			return dispatch.DispatchInput{}, fmt.Errorf("placement must be a string")
		}
	}
	normalized, err := placement.Normalize(value)
	if err != nil {
		return dispatch.DispatchInput{}, err
	}
	imageSelection := ""
	if raw := req.Params.Arguments["image_selection"]; raw != nil {
		var ok bool
		imageSelection, ok = raw.(string)
		if !ok {
			return dispatch.DispatchInput{}, fmt.Errorf("image_selection must be a string")
		}
	}
	out := dispatch.DispatchInput{EnqueueInput: input, Placement: normalized, ImageSelection: imageSelection}
	if raw, present := req.Params.Arguments["commit_identity"]; present {
		text, _ := raw.(string)
		out.CommitIdentity, err = config.ParseCommitIdentity(text)
		if err != nil {
			return dispatch.DispatchInput{}, fmt.Errorf("commit_identity: %w", err)
		}
	}
	return out, nil
}
