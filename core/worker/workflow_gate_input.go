package worker

import (
	"context"
	"encoding/json"
	"slices"

	"wefthq.dev/weft/core/executor"
)

// WorkflowGateInput is the typed payload that workspace-bound gate
// evaluations carry as gate.StageOutput.Data. It bundles the workspace
// root with neutral prompt context so gates
// can reason about completion evidence without re-reading the lease.
type WorkflowGateInput struct {
	Binding *WorkflowGateBinding `json:"binding,omitempty"`
	// Artifact retains the original engine output when flat execution is
	// adapted to rooted gate evidence. Workflow stages may omit it.
	Artifact any `json:"artifact,omitempty"`

	// WorkspaceManaged is the known acquisition mode, independent of capture success.
	WorkspaceManaged  bool                            `json:"workspace_managed,omitempty"`
	WorkspaceSnapshot *executor.WorkspaceGateSnapshot `json:"workspace_snapshot,omitempty"`

	// Root is the workspace root directory (formerly the bare string
	// payload).
	Root string `json:"root"`

	// TaskID is the task this gate is evaluating against.
	TaskID string `json:"task_id,omitempty"`

	// Title is the human-readable title.
	Title string `json:"title,omitempty"`

	// Description is the full task description text.
	Description string `json:"description,omitempty"`

	// Acceptance is the success condition block for the gate. It may be empty.
	Acceptance string `json:"acceptance,omitempty"`
}

// buildWorkflowGateInput populates a WorkflowGateInput from a lease, reading
// the neutral prompt fields through the active PromptContextExtractor so the
// runner does not sniff the spec's (domain-specific) field layout.
func (w *WorkflowRunner) buildWorkflowGateInput(lease *executor.TaskLease, root string) WorkflowGateInput {
	input := WorkflowGateInput{Root: root}
	if lease == nil {
		return input
	}
	input.TaskID = lease.TaskID

	fields := w.promptExtractor().Extract(lease.TaskSpec)
	input.Title = fields.Title
	input.Description = fields.Description
	input.Acceptance = fields.Acceptance
	return input
}

// captureWorkflowGateInput freezes the current attempt's opaque artifact and
// workspace facts before any provider, audit or checkpoint can observe a pass.
func (w *WorkflowRunner) captureWorkflowGateInput(ctx context.Context, lease *executor.TaskLease, ws *executor.Workspace) (WorkflowGateInput, error) {
	snapshot, err := executor.CaptureWorkspaceGateSnapshot(ctx, ws, executor.ProvisionOptsFromLease(*lease).Lease, w.managedWorkspace)
	if err != nil {
		return WorkflowGateInput{}, err
	}
	input := w.buildWorkflowGateInput(lease, ws.RootDir)
	input.WorkspaceManaged, input.WorkspaceSnapshot = w.managedWorkspace, snapshot
	if w.lastWorkOutput != nil {
		input.Artifact = w.lastWorkOutput.Data
	}
	return input, nil
}

// WorkflowGateBinding identifies the selected occurrence in the admitted definition.
type WorkflowGateBinding struct {
	Index   int             `json:"index"`
	From    string          `json:"from"`
	To      string          `json:"to"`
	Gate    string          `json:"gate"`
	Options json.RawMessage `json:"options,omitempty"`
}

func (input WorkflowGateInput) forBinding(b WorkflowGateBinding) WorkflowGateInput {
	input.Binding = nil
	if len(b.Options) > 0 {
		b.Options = slices.Clone(b.Options)
		input.Binding = &b
	}
	return input
}
