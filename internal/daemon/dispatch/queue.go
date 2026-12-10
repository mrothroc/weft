package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
)

// TaskEnqueuer submits tasks to a remote execution queue provided by an
// installed dispatch plugin. Defined here as an interface so weft-core has no
// import dependency on that plugin or its wire contract.
type TaskEnqueuer interface {
	SubmitTask(ctx context.Context, req EnqueueRequest) error
}

// LocalQueueSpec is the storage-neutral input consumed by LocalQueueEnqueuer.
// TaskSpec carries opaque execution input; the backend owns its storage shape.
type LocalQueueSpec struct {
	ExpectedDedupNamespaceID string
	// AdmissionKey and Run are immutable facts supplied by dispatch admission.
	AdmissionKey   string
	Run            coreexec.RunAdmission
	TaskID         string
	TaskSpec       []byte
	RequiredEngine string
	// ProjectRoot is the worker project_root routing label. Empty
	// means "unscoped" — any local worker may lease the resulting row.
	ProjectRoot string
	Contract    coreexec.TaskContract
	Workflow    *coreexec.WorkflowSpec
}

// LocalQueueEnqueuer is the storage-neutral local-queue backend.
// Its implementation and persistence belong to the selected provider.
type LocalQueueEnqueuer interface {
	Enqueue(ctx context.Context, spec LocalQueueSpec) error
}

// LocalEnqueuer submits opaque task input into the local worker queue.
// The backend is injected so dispatch has no storage implementation dependency.
type LocalEnqueuer struct {
	registry           *executor.ExecutorRegistry
	backend            LocalQueueEnqueuer
	availableExecutors func() []string
	inventoryExecutors func() []string
}

// NewLocalEnqueuer creates a TaskEnqueuer backed by the supplied
// LocalQueueEnqueuer. A nil backend produces a non-nil enqueuer whose
// SubmitTask returns an explicit error on first use; this preserves the
// original contract where callers wired the enqueuer at startup even
// when the underlying database was not yet open.
func NewLocalEnqueuer(registry *executor.ExecutorRegistry, backend LocalQueueEnqueuer) *LocalEnqueuer {
	e := &LocalEnqueuer{registry: registry, backend: backend}
	if registry != nil {
		e.availableExecutors = registry.RegisteredNames
		e.inventoryExecutors = registry.InventoryNames
	}
	return e
}

// SubmitTask delegates engine selection to the dispatch registry resolver and
// inserts the hydrated request through the storage-neutral backend. Direct
// callers retain default selection; the backend receives a nonempty engine.
func (e *LocalEnqueuer) SubmitTask(ctx context.Context, req EnqueueRequest) error {
	if e == nil || e.backend == nil {
		return rejectedSubmission(errors.New("local enqueue unavailable: queue backend not configured"))
	}
	if err := ValidatePoolExecution(ctx, e, req); err != nil {
		return rejectedSubmission(err)
	}
	engine, err := ResolveRegistryEngine(e.registry, req.RequiredEngine, "")
	if err != nil {
		return rejectedSubmission(err)
	}
	req.RequiredEngine = engine

	spec, err := LocalQueueSpecFromRequest(req)
	if err != nil {
		return rejectedSubmission(err)
	}
	return e.backend.Enqueue(ctx, spec)
}

// OfferedExecutors snapshots the population offered for a frozen engine name.
// Explicit names use registered capabilities; omission uses automatic inventory.
// Only the selected source runs. Nil and empty source results stay distinct.
func OfferedExecutors(requiredEngine string, available, inventory func() []string) []string {
	source := available
	if requiredEngine == "" {
		source = inventory
	}
	if source == nil {
		return nil
	}
	return slices.Clone(source())
}

// ResolveRegistryEngine resolves a requested engine using the dispatch registry.
// Explicit names and the frozen default use all registered capabilities,
// including named-only aliases. Explicit names win over the default. Without
// either, omission uses automatic inventory: a sole member is selected,
// otherwise admission refuses. A missing default never falls back to inventory.
// Both forms delegate selection and typed refusals to ResolveLocalEngine.
func ResolveRegistryEngine(registry *executor.ExecutorRegistry, requiredEngine, defaultExecutor string) (string, error) {
	if registry == nil {
		return "", errors.New("local enqueue unavailable: executor registry not configured")
	}
	if requiredEngine == "" {
		requiredEngine = defaultExecutor
	}
	// The registry knows each executor's adapter; carry it so a refusal names
	// what is actually registered ("pig (adapter pi)") rather than a bare name.
	// An adapter name passed as the executor is therefore refused with the
	// registered names and their adapters.
	defaults := registry.ExecutionDefaults()
	adapters := make(map[string]string, len(defaults))
	for name, entry := range defaults {
		adapters[name] = entry.Adapter
	}
	if requiredEngine == "" {
		return ResolveLocalEngine(requiredEngine, registry.InventoryNames(), adapters)
	}
	return ResolveLocalEngine(requiredEngine, registry.RegisteredNames(), adapters)
}

// ResolveLocalEngine selects within a supplied engine population. An explicit
// engine must be present; omission selects its sole member, otherwise refuses
// with EmptyLocalEngineError. ResolveRegistryEngine chooses whether that
// population is named capabilities or automatic inventory. An optional adapter
// map names each executor's adapter in the refusal diagnostic; a names-only
// caller keeps the historical bare-name list. Success is nonempty.
func ResolveLocalEngine(requiredEngine string, available []string, adapters ...map[string]string) (string, error) {
	if requiredEngine == "" {
		if len(available) == 1 {
			return available[0], nil
		}
		return "", EmptyLocalEngineError(available)
	}

	var known map[string]string
	if len(adapters) > 0 {
		known = adapters[0]
	}
	defaults := coreexec.ExecutionSettingsSnapshot{}
	for _, name := range available {
		adapter := name
		if known != nil {
			if a, ok := known[name]; ok && a != "" {
				adapter = a
			}
		}
		defaults[name] = coreexec.ExecutorDefaults{Adapter: adapter}
	}
	stage, err := coreexec.ResolveExecution(coreexec.TaskLease{RequiredEngine: requiredEngine, Contract: coreexec.TaskContract{ExecutorDefaults: defaults}}, nil)
	if err != nil {
		return "", fmt.Errorf("unknown local executor %q; available executors: %s: %w", requiredEngine, availableExecutorDetail(available, known), err)
	}
	return stage.Engine, nil
}

// availableExecutorDetail sorts the offered executors and, when adapters are
// known, names each one's adapter: "pig (adapter pi), codex (adapter codex)".
func availableExecutorDetail(available []string, adapters map[string]string) string {
	names := slices.Clone(available)
	slices.Sort(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		if adapters == nil {
			parts = append(parts, name)
			continue
		}
		adapter, ok := adapters[name]
		if !ok || adapter == "" {
			parts = append(parts, name)
			continue
		}
		parts = append(parts, fmt.Sprintf("%s (adapter %s)", name, adapter))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

// EmptyLocalEngineError is the one refusal for a local enqueue with no engine.
// An empty engine is not "any engine": the worker's engine registry rejects ""
// with EXECUTOR_REQUIRED, so a row enqueued without one is unrunnable.
// The error names the supplied inventory engines so the caller can pick one.
func EmptyLocalEngineError(available []string) error {
	names := slices.Clone(available)
	slices.Sort(names)
	return &coreexec.ExecutorRequiredError{Available: names}
}

// RemoteEngineRequiredError is the refusal for a remote enqueue with no engine
// and no configured default. The remote queue does not yet support provider
// self-selection, so an omitted engine is refused at preparation rather than
// passed to the provider as an empty required_engine.
func RemoteEngineRequiredError(available []string) error {
	names := slices.Clone(available)
	slices.Sort(names)
	return &coreexec.ExecutorRequiredError{Available: names, Queue: "remote"}
}

// LocalQueueSpecFromRequest translates the public EnqueueRequest into the
// storage-neutral LocalQueueSpec consumed by LocalQueueEnqueuer.
// Returns an error when the request's execution timeout cannot be parsed.
func LocalQueueSpecFromRequest(req EnqueueRequest) (LocalQueueSpec, error) {
	if err := CheckPoolExecutionRequest(req); err != nil {
		return LocalQueueSpec{}, err
	}
	timeout, err := time.ParseDuration(req.Contract.ExecutionTimeout)
	if err != nil {
		return LocalQueueSpec{}, fmt.Errorf("enqueue task %s: parse execution timeout %q: %w", req.TaskID, req.Contract.ExecutionTimeout, err)
	}

	var workflow *coreexec.WorkflowSpec
	if req.Workflow != nil {
		workflow = &coreexec.WorkflowSpec{
			ProcessName: req.Workflow.ProcessName,
			ProcessYAML: req.Workflow.ProcessYAML,
			StartState:  req.Workflow.StartState,
			TargetState: req.Workflow.TargetState,
		}
	}

	return LocalQueueSpec{AdmissionKey: req.AdmissionKey, Run: req.Run, ExpectedDedupNamespaceID: req.ExpectedDedupNamespaceID,
		TaskID:         req.TaskID,
		TaskSpec:       req.TaskSpec,
		RequiredEngine: req.RequiredEngine,
		// Copy the project_root routing label onto the queue spec so the
		// local backend (SQLiteTaskLeaser) can scope leases to a worker
		// bound to the matching project_root. Empty when the caller did
		// not specify a routing root, which preserves unscoped behavior.
		// The provider owns the lease-routing filter.
		ProjectRoot: req.Labels[daemonproto.PlacementLabelProjectRoot],
		Contract: coreexec.TaskContract{
			ExecutionSettingsVersion: req.Contract.ExecutionSettingsVersion,
			ExecutorOptions:          cloneOptions(req.Contract.ExecutorOptions),
			ExecutorDefaults:         req.Contract.ExecutorDefaults.Clone(),
			ExecutionTimeout:         timeout,
			RevisionBudget:           req.Contract.RevisionBudget,
			GateNames:                req.Contract.GateNames,
			WorkspaceMode:            req.Contract.WorkspaceMode,
			WorkspaceURI:             req.Contract.WorkspaceURI,
			WorkspaceSHA256:          req.Contract.WorkspaceSHA256,
			Model:                    req.Contract.Model,
			// Provider-specific completion options are deliberately not copied
			// onto the local path: they are cloud-dispatch concerns (carried
			// opaquely in EnqueueContract.ProviderOptions to the dispatch
			// provider) and have no local-worker consumer. Copying them here
			// would re-couple the generic local queue to provider semantics.
		},
		Workflow: workflow,
	}, nil
}

// EnqueueRequest is the wire format for submitting a task to the remote
// dispatch queue.
type EnqueueRequest struct {
	ExpectedDedupNamespaceID string `json:"-"`
	// Run and AdmissionKey carry immutable admission facts to queue adapters.
	// Version negotiation and mandatory protocol checks are separate from this DTO.
	Run            coreexec.RunAdmission       `json:"run_admission"`
	AdmissionKey   string                      `json:"admission_key"`
	TaskID         string                      `json:"task_id"`
	TaskSpec       []byte                      `json:"task_spec"`
	RequiredEngine string                      `json:"required_engine,omitempty"`
	Labels         map[string]string           `json:"labels,omitempty"`
	Contract       daemonproto.EnqueueContract `json:"contract"`
	Workflow       *WorkflowEnqueueSpec        `json:"workflow,omitempty"`
}

// WorkflowEnqueueSpec specifies a multi-stage workflow for the enqueued task.
// When present, the worker delegates to the WorkflowRunner instead of
// running a single execution cycle.
type WorkflowEnqueueSpec struct {
	ProcessName string `json:"process_name"`
	ProcessYAML string `json:"process_yaml,omitempty"`
	StartState  string `json:"start_state,omitempty"`
	TargetState string `json:"target_state,omitempty"`
}

// CheckPoolExecutionRequest refuses explicit settings before provider effects.
func CheckPoolExecutionRequest(req EnqueueRequest) error {
	var workflow *coreexec.WorkflowSpec
	if req.Workflow != nil {
		copy := coreexec.WorkflowSpec(*req.Workflow)
		workflow = &copy
	}
	_, err := coreexec.CheckLeaseExecution(coreexec.TaskLease{Run: coreexec.RunBinding{Placement: "pool"}, Workflow: workflow, Contract: coreexec.TaskContract{ExecutionSettingsVersion: req.Contract.ExecutionSettingsVersion, ExecutorOptions: req.Contract.ExecutorOptions, ExecutorDefaults: req.Contract.ExecutorDefaults}})
	return err
}
