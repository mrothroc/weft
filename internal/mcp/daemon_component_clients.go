package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin"
)

// DaemonInvoke calls a single method on the active daemon component over the
// host<->plugin stdio protocol and returns the raw JSON result. It is the seam
// the protocol-backed daemon-tool clients in this file use instead of making
// direct HTTP calls to the remote control plane.
//
// The host composition root (internal/app) builds one DaemonInvoke closure from
// the plugin ComponentRouter (marshalling a transport Request with component
// "daemon", attaching a fresh request ID, calling RouteDaemon, and mapping a
// protocol error to a Go error). Keeping the seam as a function value avoids an
// import of internal/plugin here and makes every client trivially unit-testable
// with a fake invoker. See docs/architecture/daemon-stdio-protocol.md.
type DaemonInvoke func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)

// Daemon component method names served by an installed plugin's daemon
// handler. These mirror the handler's switch and are the only methods these
// clients call.
const (
	daemonMethodEnqueue         = daemonproto.MethodEnqueue
	daemonMethodWorkers         = "workers"
	daemonMethodQueue           = "queue"
	daemonMethodCancel          = "cancel"
	daemonMethodRequeue         = "requeue"
	daemonMethodStatus          = "status"
	daemonMethodMetrics         = "metrics"
	daemonMethodGateEvaluations = "gate_evaluations"
	daemonMethodModels          = "models"
	daemonMethodEventPoll       = "event_poll"
	daemonMethodPatchDownload   = "patch_download"
	// daemonMethodCosts is single-sourced from the shared wire contract so the
	// method string cannot drift from the plugin handler's registration.
	daemonMethodCosts = daemonproto.MethodCostsSummary
)

// DaemonMethodStatus returns the wire method name for a task-status query. It
// exposes the unexported constant above so a host caller outside this package
// (e.g. a refusal message in internal/cli) names the capability it needs
// without hard-coding the literal a second time.
func DaemonMethodStatus() string { return daemonMethodStatus }

// DaemonMethodEventPoll returns the wire method name for the task-lifecycle
// event long-poll. Same single-sourcing rationale as DaemonMethodStatus.
func DaemonMethodEventPoll() string { return daemonMethodEventPoll }

// ---------------------------------------------------------------------------
// Enqueue
// ---------------------------------------------------------------------------

// ProtocolEnqueuer implements TaskEnqueuer by routing SubmitTask through the
// daemon component instead of POSTing directly to the remote queue endpoint.
type ProtocolEnqueuer struct {
	invoke             DaemonInvoke
	availableExecutors func() []string
	inventoryExecutors func() []string
	providerName       func() string
	poolAdmissionCheck bool
	resolvePoolOptions bool
}

// NewProtocolEnqueuer creates a TaskEnqueuer backed by the daemon component.
// availableExecutors is invoked per request to attach the host's currently
// registered executor names (matching the previous direct-enqueue payload).
func NewProtocolEnqueuer(invoke DaemonInvoke, availableExecutors func() []string) *ProtocolEnqueuer {
	return &ProtocolEnqueuer{invoke: invoke, availableExecutors: availableExecutors, inventoryExecutors: availableExecutors}
}

// WithExecutorInventory supplies the automatic-selection population at construction.
// A nil source explicitly supplies no inventory; named validation stays unchanged.
func (e *ProtocolEnqueuer) WithExecutorInventory(source func() []string) *ProtocolEnqueuer {
	e.inventoryExecutors = source
	return e
}

// SubmitTask implements TaskEnqueuer.
func (e *ProtocolEnqueuer) SubmitTask(ctx context.Context, req EnqueueRequest) error {
	if err := dispatch.ValidatePoolExecution(ctx, e, req); err != nil {
		return &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: err}
	}
	if e == nil || e.invoke == nil {
		return &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: fmt.Errorf("enqueue unavailable: no daemon component configured")}
	}
	executors := dispatch.OfferedExecutors(req.RequiredEngine, e.availableExecutors, e.inventoryExecutors)
	request, err := json.Marshal(req)
	if err != nil {
		return &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: err}
	}
	params, err := json.Marshal(daemonproto.EnqueueParams{RunContractVersion: daemonproto.RunContractVersion, Request: request, AvailableExecutors: executors, ExpectedDedupNamespaceID: req.ExpectedDedupNamespaceID})
	if err != nil {
		return &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: fmt.Errorf("marshal daemon enqueue request: %w", err)}
	}
	if _, err := daemonproto.DecodeEnqueueParams(params); err != nil {
		return &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: err}
	}
	raw, err := e.invoke(ctx, daemonproto.MethodEnqueue, params)
	if err != nil {
		disposition := dispatch.SubmissionUnknown
		var protocol *transport.ProtocolError
		if errors.As(err, &protocol) {
			switch protocol.Code {
			// CONFLICT may identify an already accepted admission with a different
			// digest, so it cannot establish a pre-acceptance rejection.
			case transport.ProtocolCodeInvalid, transport.ProtocolCodeUnauthorized, transport.ProtocolCodeForbidden, transport.ProtocolCodeNotFound:
				disposition = dispatch.SubmissionRejected
			}
		}
		return &dispatch.SubmissionError{Disposition: disposition, Cause: fmt.Errorf("daemon enqueue: %w", err)}
	}
	if _, err := daemonproto.DecodeEnqueueResultForNamespace(raw, req.AdmissionKey, req.Run, req.ExpectedDedupNamespaceID); err != nil {
		return &dispatch.SubmissionError{Disposition: dispatch.SubmissionUnknown, Cause: err}
	}

	return nil
}

// ---------------------------------------------------------------------------
// Worker / queue administration
// ---------------------------------------------------------------------------

// ProtocolWorkerQuerier implements WorkerQuerier (WorkerLister + QueueAdmin)
// by routing through the daemon component.
type ProtocolWorkerQuerier struct {
	invoke DaemonInvoke
}

// NewProtocolWorkerQuerier creates a WorkerQuerier backed by the daemon component.
func NewProtocolWorkerQuerier(invoke DaemonInvoke) *ProtocolWorkerQuerier {
	return &ProtocolWorkerQuerier{invoke: invoke}
}

// ListWorkers implements WorkerLister.
func (q *ProtocolWorkerQuerier) ListWorkers(ctx context.Context) ([]WorkerInfo, error) {
	if q == nil || q.invoke == nil {
		return nil, fmt.Errorf("list workers unavailable: no daemon component configured")
	}
	raw, err := q.invoke(ctx, daemonMethodWorkers, nil)
	if err != nil {
		return nil, fmt.Errorf("daemon list workers: %w", err)
	}
	var result struct {
		Workers []WorkerInfo `json:"workers"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("daemon list workers: decode: %w", err)
	}
	return result.Workers, nil
}

// ListQueuedTasks implements QueueAdmin.
func (q *ProtocolWorkerQuerier) ListQueuedTasks(ctx context.Context) ([]QueuedTaskInfo, error) {
	if q == nil || q.invoke == nil {
		return nil, fmt.Errorf("list queue unavailable: no daemon component configured")
	}
	raw, err := q.invoke(ctx, daemonMethodQueue, nil)
	if err != nil {
		return nil, fmt.Errorf("daemon list queue: %w", err)
	}
	var result struct {
		Tasks []QueuedTaskInfo `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("daemon list queue: decode: %w", err)
	}
	return result.Tasks, nil
}

// CancelTask implements QueueAdmin.
func (q *ProtocolWorkerQuerier) CancelTask(ctx context.Context, taskID string) error {
	if q == nil || q.invoke == nil {
		return fmt.Errorf("cancel task unavailable: no daemon component configured")
	}
	// force:true preserves the prior direct-HTTP cancel semantics (the cloud
	// handler also forces cancel regardless of the flag).
	params, err := json.Marshal(map[string]any{"task_id": taskID, "force": true})
	if err != nil {
		return fmt.Errorf("marshal daemon cancel request: %w", err)
	}
	if _, err := q.invoke(ctx, daemonMethodCancel, params); err != nil {
		return fmt.Errorf("daemon cancel task: %w", err)
	}
	return nil
}

// RequeueTask implements QueueAdmin.
func (q *ProtocolWorkerQuerier) RequeueTask(ctx context.Context, taskID string) error {
	if q == nil || q.invoke == nil {
		return fmt.Errorf("requeue task unavailable: no daemon component configured")
	}
	params, err := json.Marshal(map[string]any{"task_id": taskID})
	if err != nil {
		return fmt.Errorf("marshal daemon requeue request: %w", err)
	}
	if _, err := q.invoke(ctx, daemonMethodRequeue, params); err != nil {
		return fmt.Errorf("daemon requeue task: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Task status
// ---------------------------------------------------------------------------

// ProtocolTaskStatusQuerier implements TaskStatusQuerier by routing through the
// daemon component.
type ProtocolTaskStatusQuerier struct {
	invoke DaemonInvoke
}

// NewProtocolTaskStatusQuerier creates a TaskStatusQuerier backed by the daemon
// component.
func NewProtocolTaskStatusQuerier(invoke DaemonInvoke) *ProtocolTaskStatusQuerier {
	return &ProtocolTaskStatusQuerier{invoke: invoke}
}

// GetTaskStatus implements TaskStatusQuerier.
func (q *ProtocolTaskStatusQuerier) GetTaskStatus(ctx context.Context, taskID string) (*TaskStatusResult, error) {
	if q == nil || q.invoke == nil {
		return nil, fmt.Errorf("task status unavailable: no daemon component configured")
	}
	params, err := json.Marshal(map[string]any{"task_id": taskID})
	if err != nil {
		return nil, fmt.Errorf("marshal daemon status request: %w", err)
	}
	raw, err := q.invoke(ctx, daemonMethodStatus, params)
	if err != nil {
		return nil, fmt.Errorf("daemon task status: %w", err)
	}
	var result TaskStatusResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("daemon task status: decode: %w", err)
	}
	return &result, nil
}

// ---------------------------------------------------------------------------
// Metrics / gate evaluations
// ---------------------------------------------------------------------------

// ProtocolMetricsQuerier implements MetricsQuerier and GateEvalLister by routing
// through the daemon component.
type ProtocolMetricsQuerier struct {
	invoke DaemonInvoke
}

// NewProtocolMetricsQuerier creates a MetricsQuerier/GateEvalLister backed by
// the daemon component.
func NewProtocolMetricsQuerier(invoke DaemonInvoke) *ProtocolMetricsQuerier {
	return &ProtocolMetricsQuerier{invoke: invoke}
}

// GetOmegaMetrics implements MetricsQuerier. It returns the raw omega payload
// the cloud handler emits verbatim.
func (q *ProtocolMetricsQuerier) GetOmegaMetrics(ctx context.Context, since time.Time) (json.RawMessage, error) {
	if q == nil || q.invoke == nil {
		return nil, fmt.Errorf("omega metrics unavailable: no daemon component configured")
	}
	payload := map[string]any{}
	if !since.IsZero() {
		// timefmt-format-allow: since filter on the daemon component wire request; parsed back by the receiver, not a lexically ordered column
		payload["since"] = since.Format(time.RFC3339)
	}
	params, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal daemon metrics request: %w", err)
	}
	raw, err := q.invoke(ctx, daemonMethodMetrics, params)
	if err != nil {
		return nil, fmt.Errorf("daemon omega metrics: %w", err)
	}
	return raw, nil
}

// ListGateEvaluations implements GateEvalLister.
func (q *ProtocolMetricsQuerier) ListGateEvaluations(ctx context.Context, taskID string) ([]GateEvalSummary, error) {
	if q == nil || q.invoke == nil {
		return nil, fmt.Errorf("gate evaluations unavailable: no daemon component configured")
	}
	params, err := json.Marshal(map[string]any{"task_id": taskID})
	if err != nil {
		return nil, fmt.Errorf("marshal daemon gate evaluations request: %w", err)
	}
	raw, err := q.invoke(ctx, daemonMethodGateEvaluations, params)
	if err != nil {
		return nil, fmt.Errorf("daemon gate evaluations: %w", err)
	}
	var result struct {
		GateEvaluations []GateEvalSummary `json:"gate_evaluations"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("daemon gate evaluations: decode: %w", err)
	}
	return result.GateEvaluations, nil
}

// ---------------------------------------------------------------------------
// Model validation
// ---------------------------------------------------------------------------

// ProtocolModelValidator implements ModelValidator by routing through the daemon
// component. It preserves the ErrModelValidationUnavailable fallback contract so
// callers can accept the caller-supplied model when validation is unavailable.
type ProtocolModelValidator struct {
	invoke DaemonInvoke
}

// NewProtocolModelValidator creates a ModelValidator backed by the daemon
// component.
func NewProtocolModelValidator(invoke DaemonInvoke) *ProtocolModelValidator {
	return &ProtocolModelValidator{invoke: invoke}
}

// ListAvailableModels implements ModelValidator. It returns
// ErrModelValidationUnavailable when the cloud handler reports the model list is
// not available (available:false), matching the prior HTTP 404/501 behavior.
func (v *ProtocolModelValidator) ListAvailableModels(ctx context.Context) ([]string, error) {
	if v == nil || v.invoke == nil {
		return nil, fmt.Errorf("model validation unavailable: no daemon component configured")
	}
	raw, err := v.invoke(ctx, daemonMethodModels, nil)
	if err != nil {
		return nil, fmt.Errorf("daemon model validation: %w", err)
	}
	var result struct {
		Models    []string `json:"models"`
		Available bool     `json:"available"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("daemon model validation: decode: %w", err)
	}
	if !result.Available {
		return nil, ErrModelValidationUnavailable
	}
	return result.Models, nil
}

// ---------------------------------------------------------------------------
// Cost summary
// ---------------------------------------------------------------------------

// ProtocolCostsQuerier implements CostsQuerier by routing costs_summary through
// the daemon component. Unlike metrics (C2-only), the costs_summary method is
// served by the bundled weft-local plugin (bridge_daemon_cost.go), so this
// client is wired for any active daemon provider, not just cloud mode.
type ProtocolCostsQuerier struct {
	invoke DaemonInvoke
}

// NewProtocolCostsQuerier creates a CostsQuerier backed by the daemon component.
func NewProtocolCostsQuerier(invoke DaemonInvoke) *ProtocolCostsQuerier {
	return &ProtocolCostsQuerier{invoke: invoke}
}

// GetCostsSummary implements CostsQuerier. It returns the plugin's raw
// CostsSummaryResult payload verbatim. A zero since is sent as SinceUnixNanos=0
// (epoch), which the plugin interprets as an all-time lower bound.
func (q *ProtocolCostsQuerier) GetCostsSummary(ctx context.Context, groupBy, groupID string, since time.Time) (json.RawMessage, error) {
	if q == nil || q.invoke == nil {
		return nil, fmt.Errorf("costs summary unavailable: no daemon component configured")
	}
	var sinceNanos int64
	if !since.IsZero() {
		sinceNanos = since.UnixNano()
	}
	params, err := json.Marshal(daemonproto.CostsSummaryParams{
		GroupBy:        groupBy,
		GroupID:        groupID,
		SinceUnixNanos: sinceNanos,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal daemon costs request: %w", err)
	}
	raw, err := q.invoke(ctx, daemonMethodCosts, params)
	if err != nil {
		return nil, fmt.Errorf("daemon costs summary: %w", err)
	}
	return raw, nil
}

// ValidateRunContract negotiates with the pinned provider before preparation writes.
func (e *ProtocolEnqueuer) ValidateRunContract(ctx context.Context) error {
	if e == nil || e.invoke == nil {
		return dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), daemonproto.MethodRunContract, nil)
	}
	raw, err := e.invoke(plugin.WithPrivateDiagnostics(ctx), daemonproto.MethodRunContract, nil)
	if err != nil {
		return dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), daemonproto.MethodRunContract, err)
	}
	_, err = daemonproto.DecodeRunContractResult(raw)
	if err != nil {
		return dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), daemonproto.MethodRunContract, err)
	}
	return nil
}

// ValidateExecutionContract preserves the pinned provider's explicit support.
func (e *ProtocolEnqueuer) ValidateExecutionContract(ctx context.Context, req dispatch.EnqueueRequest) error {
	if e == nil || e.invoke == nil {
		return dispatch.ValidatePoolExecutionSupport(req, 0, 0, 0)
	}
	raw, err := e.invoke(ctx, daemonproto.MethodRunContract, public.StageOverrideProbe(req.Workflow))
	if err != nil {
		return err
	}
	contract, err := daemonproto.DecodeRunContractResult(raw)
	if err != nil {
		return err
	}
	return dispatch.ValidatePoolExecutionSupport(req, contract.ExecutionSettingsVersion, contract.RunStateVersion, contract.PoolArtifactHooksVersion, contract.StageOverridesVersion)
}

// SubmissionDedupContract asks the pinned provider for its exact durable namespace.
func (e *ProtocolEnqueuer) SubmissionDedupContract(ctx context.Context) (dispatch.SubmissionDedupAttestation, error) {
	if e == nil || e.invoke == nil {
		return dispatch.SubmissionDedupAttestation{}, fmt.Errorf("dedup provider unavailable")
	}
	raw, err := e.invoke(plugin.WithPrivateDiagnostics(ctx), daemonproto.MethodRunContract, nil)
	if err != nil {
		return dispatch.SubmissionDedupAttestation{}, dispatch.SafeLifecycleDiagnostic(err)
	}
	p, err := daemonproto.DecodeRunContractResult(raw)
	if err != nil {
		return dispatch.SubmissionDedupAttestation{}, dispatch.SafeLifecycleDiagnostic(err)
	}
	return dispatch.SubmissionDedupAttestation{Contract: p.PoolAdmissionDedup, NamespaceID: p.DedupNamespaceID}, nil
}
