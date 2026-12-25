package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"

	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskworkflow"
)

// projectGetter is the narrow project read surface needed to select the
// process governing a task. storage.Store satisfies this interface.
type projectGetter interface {
	GetProject(ctx context.Context, id string) (*model.Project, error)
}

type cachedProcessDefinition struct {
	definition *ValidatedProcessDefinition
	err        error
}

// WorkflowProcessDefinitionLookup resolves the process definition governing a
// task, using the SAME tiered resolution the runtime uses
// (coreprocess.LoadWithProvider): a project-local .weft/process.yaml or
// .weft/workflows/default.yaml wins over the workflows bundled into the
// weft-local plugin.
//
// Going through the canonical loader rather than reading the bundled workflow
// directly is load-bearing, not tidiness. A project that overrides the process
// on disk can DIVERGE from the bundled software-engineering lifecycle — for
// instance declaring a design state that is NOT claimable and has no
// needs_design -> claimed edge. Resolving the bundled copy for such a project
// would hand the prerequisite policy a LOOSER definition than the one actually
// governing the task, and the policy would admit a claim the project forbids.
// (An earlier revision of this file read workflows.Read directly and did
// exactly that; test/e2e TestE2EDesignEnforcementFlow caught it.)
//
// Resolved definitions and permanent load failures are cached per process name: the
// backing workflow data is fixed for the lifetime of the plugin process, and
// CheckPrerequisites runs on the dispatch and claim hot paths.
type WorkflowProcessDefinitionLookup struct {
	projects    projectGetter
	projectRoot string
	provider    coreprocess.ProcessProvider
	providerErr error

	mu          sync.Mutex
	definitions map[string]cachedProcessDefinition
}

// NewWorkflowProcessDefinitionLookup constructs a process-definition lookup
// backed by project metadata plus the plugin's bundled workflows, rooted at
// projectRoot so on-disk process overrides are honored. An empty projectRoot
// simply means no on-disk tier is present.
func NewWorkflowProcessDefinitionLookup(projects projectGetter, projectRoot string) *WorkflowProcessDefinitionLookup {
	l := &WorkflowProcessDefinitionLookup{
		projects:    projects,
		projectRoot: projectRoot,
		definitions: make(map[string]cachedProcessDefinition),
	}
	provider, err := taskworkflow.BundledProvider()
	if err != nil {
		// Recorded rather than panicked: the prerequisite policy treats a
		// resolution error as "no definition" and falls back to its
		// fail-closed branch, which is the safe outcome for a plugin whose
		// own embedded assets failed to load.
		l.providerErr = fmt.Errorf("load bundled workflows: %w", err)
		return l
	}
	l.provider = provider
	return l
}

// ProcessDefinitionForTask selects the project's configured process. Missing
// project metadata degrades to the generated task-process default so dispatch
// keeps the same fallback semantics as the rest of the SDLC plugin; note that
// a project-local process file still takes precedence over that name inside
// the loader.
//
// It is a thin wrapper over ResolvedProcessForTask for callers that need only
// the definition.
//
// It returns a DEEP COPY of the resolved definition, never the cached pointer.
// The cache stores a ValidatedProcessDefinition and hands the SAME carrier to
// every caller; if this method returned the carrier's internal definition, one
// caller's mutation would poison the cache for all of them (and for the
// start-state mapping). Returning a copy keeps the legacy
// *coreprocess.ProcessDefinition signature AND closes that hole.
func (l *WorkflowProcessDefinitionLookup) ProcessDefinitionForTask(ctx context.Context, task *model.Task) (*coreprocess.ProcessDefinition, error) {
	_, definition, err := l.ResolvedProcessForTask(ctx, task)
	if err != nil {
		return nil, err
	}
	return definition.DefinitionCopy(), nil
}

// ResolvedProcessForTask selects the project's configured process and returns
// BOTH the resolved process NAME and its definition. Missing project metadata
// degrades to the generated task-process default so dispatch keeps the same
// fallback semantics as the rest of the SDLC plugin; note that a project-local
// process file still takes precedence over that name inside the loader.
//
// The name is returned alongside the definition because a caller that must
// explain a failure needs to name which process it searched — a decline that
// says "this workflow could not be resolved" without naming the workflow is
// not actionable.
func (l *WorkflowProcessDefinitionLookup) ResolvedProcessForTask(ctx context.Context, task *model.Task) (string, *ValidatedProcessDefinition, error) {
	return l.resolve(ctx, task, false)
}

// ResolveWorkflowStart requires a successful project read or confirmed absence.
// Prerequisites and range queries retain their historical fallback on read errors.
func (l *WorkflowProcessDefinitionLookup) ResolveWorkflowStart(ctx context.Context, task *model.Task) (string, *ValidatedProcessDefinition, error) {
	return l.resolve(ctx, task, true)
}

// ProjectReadError distinguishes a failed selection from an invalid definition.
type ProjectReadError struct{ Err error }

func (e *ProjectReadError) Error() string { return "read workflow project: " + e.Err.Error() }
func (e *ProjectReadError) Unwrap() error { return e.Err }

func (l *WorkflowProcessDefinitionLookup) resolve(ctx context.Context, task *model.Task, requireProjectRead bool) (string, *ValidatedProcessDefinition, error) {
	if task == nil {
		return "", nil, fmt.Errorf("ResolvedProcessForTask: nil task: %w", model.ErrInvalid)
	}
	if l.providerErr != nil {
		return "", nil, l.providerErr
	}

	processName := model.TaskProcessName
	if l.projects != nil && task.ProjectID != "" {
		project, err := l.projects.GetProject(ctx, task.ProjectID)
		if requireProjectRead && err != nil && !errors.Is(err, model.ErrNotFound) {
			return "", nil, &ProjectReadError{Err: err}
		}
		if err == nil && project != nil && project.ProcessName != "" {
			processName = project.ProcessName
		}
	}

	definition, err := l.load(ctx, processName)
	if err != nil {
		return processName, nil, err
	}
	return processName, definition, nil
}

func (l *WorkflowProcessDefinitionLookup) load(ctx context.Context, processName string) (*ValidatedProcessDefinition, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if cached, ok := l.definitions[processName]; ok {
		return cached.definition, cached.err
	}

	// LoadValidatedProcess is the loader-path constructor: it validates before a
	// carrier exists, so a cached carrier is validated by construction and its
	// definition is never handed out for mutation.
	definition, err := LoadValidatedProcess(ctx, l.projectRoot, processName, l.provider)
	if err != nil {
		err = fmt.Errorf("load process definition %q: %w", processName, err)
		// A later host attempt must reach the loader again.
		if TransientDefinitionLoad(err) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return nil, err
		}
		definition = nil
	}
	l.definitions[processName] = cachedProcessDefinition{definition: definition, err: err}
	return definition, err
}

// TransientDefinitionLoad recognizes operational causes through loader wrappers.
// ProjectWorkflowFileError alone can also indicate invalid YAML or configuration.
func TransientDefinitionLoad(err error) bool {
	return errors.Is(err, model.ErrServiceUnavailable) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, syscall.ETIMEDOUT) ||
		errors.Is(err, syscall.EIO) || errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.EAGAIN) ||
		errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE)
}
