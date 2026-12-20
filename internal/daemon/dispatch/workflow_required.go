package dispatch

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/process"
)

const workflowRequiredReason = "dispatch_workflow_required"
const workflowRequiredRemedy = "Supply --workflow <name> or configure the task project's process_name or active project workflow file, then dispatch again."

// WorkflowRequiredError reports a stored-task request without a resolved workflow.
type WorkflowRequiredError struct {
	diagnostic string
	cause      error
}

func (*WorkflowRequiredError) Reason() string       { return workflowRequiredReason }
func (*WorkflowRequiredError) Remedy() string       { return workflowRequiredRemedy }
func (e *WorkflowRequiredError) Diagnostic() string { return e.diagnostic }
func (e *WorkflowRequiredError) Unwrap() error      { return e.cause }
func (e *WorkflowRequiredError) Error() string {
	message := e.Reason() + ": " + e.Remedy()
	if e.diagnostic != "" {
		message += " " + e.diagnostic
	}
	return message
}

const projectWorkflowInvalidReason = "dispatch_project_workflow_invalid"

// ProjectWorkflowInvalidError reports that the project's active workflow file
// exists but cannot be loaded. It is distinct from WorkflowRequiredError: the
// remedy is to fix the named file, not to supply a workflow.
type ProjectWorkflowInvalidError struct {
	file *process.ProjectWorkflowFileError
}

func (*ProjectWorkflowInvalidError) Reason() string { return projectWorkflowInvalidReason }

// Remedy names the file, the decoder's line when it reported one, and the problem.
func (e *ProjectWorkflowInvalidError) Remedy() string {
	location := e.file.Path
	if e.file.Line > 0 {
		location = fmt.Sprintf("%s at line %d", e.file.Path, e.file.Line)
	}
	return fmt.Sprintf("Fix the project workflow file %s: %s. Then dispatch again.", location, e.file.Problem)
}
func (e *ProjectWorkflowInvalidError) Diagnostic() string { return e.file.Error() }
func (e *ProjectWorkflowInvalidError) Path() string       { return e.file.Path }
func (e *ProjectWorkflowInvalidError) Line() int          { return e.file.Line }
func (e *ProjectWorkflowInvalidError) Unwrap() error      { return e.file }
func (e *ProjectWorkflowInvalidError) Error() string      { return e.Reason() + ": " + e.Remedy() }

// WorkflowSelectionRefusal is a stored-task refusal raised while selecting the
// workflow, before any admission effect. Transports render it as INVALID_PARAMS
// with Remedy as the headline.
type WorkflowSelectionRefusal interface {
	error
	Reason() string
	Remedy() string
	Diagnostic() string
}

// AsWorkflowSelectionRefusal finds a workflow-selection refusal in err's chain.
func AsWorkflowSelectionRefusal(err error) (WorkflowSelectionRefusal, bool) {
	var refusal WorkflowSelectionRefusal
	if errors.As(err, &refusal) {
		return refusal, true
	}
	return nil, false
}

// workflowSelectionError keeps a broken project workflow file apart from an
// absent workflow, so only true absence gets the "Supply --workflow" remedy.
func workflowSelectionError(diagnostic string, err error) error {
	var file *process.ProjectWorkflowFileError
	if errors.As(err, &file) {
		return &ProjectWorkflowInvalidError{file: file}
	}
	return &WorkflowRequiredError{diagnostic: diagnostic, cause: err}
}

func (s *Service) resolveRequiredTaskWorkflow(ctx context.Context, taskID, name string) (string, *WorkflowEnqueueSpec, string, error) {
	explicit := name != ""
	if !explicit {
		if s.deps.ProcessResolver == nil {
			file, err := process.LoadProjectWorkflowFile(s.deps.ProjectRoot)
			if err != nil {
				return "", nil, "", workflowSelectionError(err.Error(), err)
			}
			if file != nil {
				return "", nil, "", &WorkflowRequiredError{diagnostic: "The active workflow requires a configured process resolver."}
			}
		}
		var err error
		name, err = s.selectTaskWorkflow(ctx, taskID)
		if err != nil {
			var restart interface{ DaemonRestartRequired() bool }
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
				(errors.As(err, &restart) && restart.DaemonRestartRequired()) {
				return "", nil, "", err
			}
			var lookup *projectWorkflowLookupError
			if errors.As(err, &lookup) {
				return "", nil, "", &WorkflowRequiredError{diagnostic: "Could not read the task project's process_name.", cause: err}
			}
			return "", nil, "", workflowSelectionError(err.Error(), err)
		}
	}
	if name == "" {
		return "", nil, "", &WorkflowRequiredError{}
	}
	spec, processName, err := s.ResolveWorkflowSpec(name)
	if err != nil {
		if explicit {
			return "", nil, "", err
		}
		return "", nil, "", workflowSelectionError(err.Error(), err)
	}
	if err := s.validateTaskWorkflow(ctx, spec, processName); err != nil {
		return "", nil, "", err
	}
	return name, spec, processName, nil
}

func (s *Service) validateTaskWorkflow(ctx context.Context, spec *WorkflowEnqueueSpec, name string) error {
	if s.deps.ValidateTaskWorkflow == nil {
		return nil
	}
	return s.deps.ValidateTaskWorkflow(ctx, name, spec.ProcessYAML)
}
