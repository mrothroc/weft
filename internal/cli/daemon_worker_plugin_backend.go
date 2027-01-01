package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/worker"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
)

// pluginWorkerBackend is the host-side NEUTRAL driver for the worker_* daemon
// protocol. The wire contract (method names, param/result structs, error
// codes) is the shared declaration in internal/daemon/daemonproto — imported
// by this client AND the plugin handlers
// (plugins/weft-local/pluginserver/bridge_daemon_worker.go) so the two sides
// cannot drift.
type pluginWorkerBackend struct {
	drainPolicy       executor.ProcessDrainPolicy
	workspaceWorkerID atomic.Pointer[string]
	continuation      atomic.Bool
	processSettlement func(daemonproto.WorkerProcessDrainStatus)
	router            *plugin.ComponentRouter
	routeFn           func(context.Context, string, any, any) error
}

func newPluginWorkerBackend(router *plugin.ComponentRouter) (worker.TaskLeaser, executor.TaskSource, worker.WorkerLifecycle) {
	return NewPluginWorkerBackend(router)
}

// NewPluginWorkerBackend composes the selected provider worker protocol client.
func NewPluginWorkerBackend(router *plugin.ComponentRouter) (worker.TaskLeaser, executor.TaskSource, worker.WorkerLifecycle) {
	backend := &pluginWorkerBackend{router: router, drainPolicy: capturedProcessDrainPolicy(router)}
	return backend, backend, backend
}

func (b *pluginWorkerBackend) Register(ctx context.Context, identity coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	var out coreworker.RegisterResponse
	identity.Labels = maps.Clone(identity.Labels)
	enabled := false
	if b.router != nil && identity.Labels[daemonproto.RunContinuationLabel] == "v1" && identity.Labels[daemonproto.ExternalEffectWorkspaceKindLabel] == daemonproto.ExternalEffectWorkspaceManaged {
		for _, capability := range b.router.Binding("daemon").Capabilities {
			if capability.Name == daemonproto.CapabilityRunContinuation {
				enabled = true
				break
			}
		}
	}
	if !enabled {
		delete(identity.Labels, daemonproto.RunContinuationLabel)
	}
	if err := b.route(ctx, hostproto.MethodWorkerRegister, hostproto.WorkerRegisterParams{Identity: identity}, &out); err != nil {
		if daemonproto.WorkerRegistrationBusy(err) {
			// The provider asked for a retry. The loop classifies the typed
			// error; the wire refusal stays attached as its cause.
			return coreworker.RegisterResponse{}, fmt.Errorf("%w: %w", executor.ErrRegistrationBusy, err)
		}
		return coreworker.RegisterResponse{}, err
	}
	if out.Accepted {
		id := identity.WorkerID
		b.workspaceWorkerID.Store(&id)
		b.continuation.Store(enabled)
	}
	return out, nil
}

func (b *pluginWorkerBackend) Heartbeat(ctx context.Context) (coreworker.HeartbeatResponse, error) {
	var out coreworker.HeartbeatResponse
	if err := b.route(ctx, hostproto.MethodWorkerHeartbeat, nil, &out); err != nil {
		return coreworker.HeartbeatResponse{}, err
	}
	return out, nil
}

// workerDeregisterTimeout bounds the deregister RPC a clean shutdown sends.
// Close() has no context of its own, so it supplies a short, bounded one here:
// a worker that is exiting must not be pinned by a wedged daemon, and a
// deregister that does not complete simply leaves the pulse to age out under
// the host's staleness threshold.
const workerDeregisterTimeout = 2 * time.Second

// Close tells the daemon plugin this worker is shutting down, so the per-project
// liveness pulse is cleared immediately instead of looking alive until the
// host's staleness threshold elapses. core/worker calls it exactly at "drain
// complete" — after the heartbeat goroutine is stopped and waited for — so no
// heartbeat can re-create the pulse; a crash never calls it at all and still
// relies on the threshold.
//
// It is BEST-EFFORT: a missing method, a transport failure, or an unwired router
// is logged and Close still returns nil. Shutdown must not fail over bookkeeping
// (the operator asked the worker to stop), and the surviving pulse is bounded by
// the same threshold a crash relies on. Repeated calls are safe.
func (b *pluginWorkerBackend) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), workerDeregisterTimeout)
	defer cancel()
	if err := b.route(ctx, hostproto.MethodWorkerDeregister, nil, nil); err != nil {
		slog.Warn("worker shutdown could not deregister its liveness pulse; it will age out under the staleness threshold",
			"method", hostproto.MethodWorkerDeregister, "error", err)
	}
	return nil
}

func (b *pluginWorkerBackend) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	var out daemonproto.WorkerLeaseResult
	host, err := b.requiredProcessHost(ctx)
	if err != nil {
		return nil, err
	}
	if err := b.route(ctx, daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{RunContractVersion: hostproto.WorkerRunContractVersion, ProcessDrainVersion: 1, ProcessHost: host}, &out); err != nil {
		if isPluginNoTasks(err) {
			return nil, executor.ErrNoTasks
		}
		return nil, err
	}
	enabled := b.continuation.Load()
	if err := out.ValidateContinuation(enabled); err != nil {
		return nil, err
	}
	if out.LeaseToken == "" && out.TaskID == "" {
		return nil, executor.ErrNoTasks
	}
	lease := out.ToTaskLease()
	lease.CapturePark = enabled
	return &lease, nil
}

func (b *pluginWorkerBackend) AckTask(ctx context.Context, leaseToken string) error {
	return b.route(ctx, hostproto.MethodWorkerAck, hostproto.LeaseTokenParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: leaseToken}, nil)
}

// EnterWorkflowState requires an explicit matching acknowledgment; old peers fail closed.
func (b *pluginWorkerBackend) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	var out daemonproto.WorkflowStateResult
	err := b.route(ctx, daemonproto.MethodWorkerWorkflowState, hostproto.BoundWorkerWorkflowStateParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: token, From: from, State: state}}, &out)
	if err == nil {
		err = daemonproto.ValidateWorkflowStateEcho(state, out)
	}
	return hostproto.DecodeProgressReportError(ctx, err)
}

func (b *pluginWorkerBackend) Progress(ctx context.Context, leaseToken string, percentage int, message string) error {
	return hostproto.DecodeProgressReportError(ctx, b.route(ctx, hostproto.MethodWorkerProgress, hostproto.WorkerProgressParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx),
		LeaseToken: leaseToken,
		Percentage: percentage,
		Message:    message,
	}, nil))
}

func (b *pluginWorkerBackend) ReportOutput(ctx context.Context, leaseToken string, output string) error {
	return b.route(ctx, hostproto.MethodWorkerOutput, hostproto.WorkerOutputParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx),
		LeaseToken: leaseToken,
		Output:     output,
	}, nil)
}

func (b *pluginWorkerBackend) Complete(ctx context.Context, leaseToken string, result executor.RunResult) error {
	params := daemonproto.WorkerCompleteParams{
		WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: leaseToken, Result: result,
	}
	if result.ExecutionEvidence == nil {
		return b.route(ctx, daemonproto.MethodWorkerComplete, params, nil)
	}
	return b.completeWithReplay(ctx, params)
}

func (b *pluginWorkerBackend) Fail(ctx context.Context, token, reason string) error {
	return b.FailWithDrain(ctx, token, reason, executor.ProcessDrainEvidenceFromContext(ctx))
}
func (b *pluginWorkerBackend) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	return b.EscalateWithDrain(ctx, token, event, executor.ProcessDrainEvidenceFromContext(ctx))
}

func (b *pluginWorkerBackend) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	// The serving plugin id is host-side evidence, not worker wire data; the
	// plugin store records the verdict, not which local plugin served it, and an
	// empty field stays out of the shared record encoding.
	record, err := daemonproto.GateAuditFor(b.router.Binding("daemon").Capabilities).Project(record)
	if err != nil {
		return err
	}
	record.Provider = ""
	return b.route(ctx, hostproto.MethodWorkerGateEvaluation, hostproto.WorkerGateEvaluationParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), Record: record}, nil)
}

func (b *pluginWorkerBackend) route(ctx context.Context, method string, params any, out any) error {
	var err error
	if method == daemonproto.MethodWorkerLease || method == hostproto.MethodWorkerResolveRunBinding {
		if !b.processRecoveryDeclared() {
			return daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "process drain recovery capability required before grant", daemonproto.ErrorKindProcessDrainRequired)
		}
		raw, encodeErr := marshalPluginWorkerParams(params)
		if encodeErr != nil {
			return encodeErr
		}
		switch method {
		case daemonproto.MethodWorkerLease:
			_, err = daemonproto.DecodeWorkerLeaseParamsForRecovery(raw)
		case hostproto.MethodWorkerResolveRunBinding:
			_, err = hostproto.DecodeWorkerResolveRunBindingParamsForRecovery(raw)
		}
		if err != nil {
			return MapPluginWorkerError(ctx, err)
		}
	}
	if b.routeFn != nil {
		err = b.routeFn(ctx, method, params, out)
	} else {
		err = b.routeDirect(ctx, method, params, out)
	}
	mapped := MapPluginWorkerError(ctx, err)
	var refusal *WorkerWorkspaceError
	if errors.As(mapped, &refusal) && refusal != nil && string(refusal.Reason) == daemonproto.ErrorKindProcessWorkspaceReuseUnproven {
		workerID := ""
		if id := b.workspaceWorkerID.Load(); id != nil {
			workerID = *id
		}
		leaseID := ""
		if binding, ok := executor.LeaseBindingFromContext(ctx); ok {
			leaseID = coreworker.LeaseID(binding.Lease)
		}
		slog.Warn("worker workspace admission refused", "provider", b.drainPolicy.Provider, "worker_id", workerID, "lease_id", leaseID)
	}
	return mapped
}

func (b *pluginWorkerBackend) routeDirect(ctx context.Context, method string, params any, out any) error {
	if err := b.router.ValidateBindings("worker report"); err != nil {
		return err
	}
	rawParams, err := marshalPluginWorkerParams(params)
	if err != nil {
		return err
	}
	if err := validateProcessDrainRequest(method, rawParams); err != nil {
		return err
	}
	request := &plugin.Request{
		Type:      plugin.TypeRequest,
		Method:    method,
		Params:    rawParams,
		RequestID: uuid.NewString(),
	}
	resp, err := b.router.RouteDaemon(ctx, request)
	if err != nil {
		return err
	}
	if method == daemonproto.MethodWorkerComplete && resp != nil && resp.RequestID == request.RequestID && resp.Error != nil {
		return daemonproto.DecodeWorkerCompleteDeliveryError(resp.Error)
	}
	rawResult, err := hostproto.DecodeDaemonResponse(method, resp)
	if err != nil {
		return err
	}
	if method == daemonproto.MethodWorkerLease {
		destination, ok := out.(*daemonproto.WorkerLeaseResult)
		if !ok || destination == nil {
			return daemonproto.Error(hostproto.CodeInternal, "worker_lease response destination must be *WorkerLeaseResult")
		}
		lease, err := daemonproto.DecodeWorkerLeaseForRequest(rawResult, params)
		if err != nil {
			return err
		}
		*destination = lease
		return nil
	}
	if method == hostproto.MethodWorkerResolveRunBinding {
		destination, ok := out.(*hostproto.WorkerResolveRunBindingResult)
		request, requestOK := params.(hostproto.WorkerResolveRunBindingParams)
		if !ok || destination == nil || !requestOK {
			return daemonproto.Error(hostproto.CodeInternal, "invalid saved run binding destination/request")
		}
		result, err := hostproto.DecodeWorkerResolveRunBindingResultForRecovery(rawResult, request.Lease)
		if err == nil && (result.ProcessHost != request.ProcessHost || result.ProcessDrainVersion != request.ProcessDrainVersion) {
			err = daemonproto.Error(hostproto.CodeInternal, "process recovery saved-binding echo mismatch")
		}
		if err != nil {
			return err
		}
		if result.RunContractVersion > request.RunContractVersion {
			return daemonproto.Error(hostproto.CodeInternal, "saved binding exceeds negotiated run contract")
		}
		*destination = result
		return nil
	}
	if out == nil || len(rawResult) == 0 || string(rawResult) == "null" {
		return nil
	}
	if err := json.Unmarshal(rawResult, out); err != nil {
		return fmt.Errorf("decode daemon plugin %s response: %w", method, err)
	}
	return nil
}

func marshalPluginWorkerParams(params any) (json.RawMessage, error) {
	if params == nil {
		return nil, nil
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("encode daemon plugin worker params: %w", err)
	}
	return raw, nil
}

// mapPluginWorkerError maps the shared wire protocol codes back to the neutral
// executor sentinel errors. Which sentinel a code maps to is host client
// policy, not wire contract — only the code vocabulary lives in daemonproto.
func mapPluginWorkerError(err error) error { return MapPluginWorkerError(context.Background(), err) }

// MapPluginWorkerError is the neutral worker protocol boundary, also used by
// bundled protocol integration tests to exercise actual host classification.
func MapPluginWorkerError(ctx context.Context, err error) error {
	var existing *WorkerWorkspaceError
	if errors.As(err, &existing) && existing != nil {
		return err
	}
	var refusal *plugin.ProtocolError
	if errors.As(err, &refusal) && refusal != nil && refusal.ErrorKind() == daemonproto.ErrorKindProcessWorkspaceReuseUnproven {
		return workspaceRefusal("", "", WorkerWorkspaceReason(daemonproto.ErrorKindProcessWorkspaceReuseUnproven), "persistent workspace is retained by an unproven process hold", daemonproto.ProcessWorkspaceReuseRemedy, &safeWorkspaceAdmissionCause{err: err})
	}

	err = daemonproto.DecodeLeaseAcquisitionError(err)
	var acquisition *daemonproto.LeaseAcquisitionError
	if errors.As(err, &acquisition) && acquisition != nil {
		return err
	}
	if loss := daemonproto.DecodeLeaseLossError(ctx, err); errors.Is(loss, executor.ErrLeaseLost) {
		return loss
	}
	var pe *plugin.ProtocolError
	if errors.As(err, &pe) && pe != nil {
		switch pe.Code {
		case hostproto.CodeNoTask, hostproto.CodeNoTasks, hostproto.CodeQueueEmpty:
			return executor.ErrNoTasks
		case hostproto.CodeNotRegistered:
			return executor.ErrNotRegistered
		case hostproto.CodeUnhealthy:
			return executor.ErrUnhealthy
		case daemonproto.CodeLeaseExpired:
			return executor.ErrLeaseExpired
		case daemonproto.CodeLeaseNotFound:
			return executor.ErrLeaseNotFound
		}
	}
	return err
}

func isPluginNoTasks(err error) bool {
	return errors.Is(err, executor.ErrNoTasks)
}

var _ worker.TaskLeaser = (*pluginWorkerBackend)(nil)
var _ executor.TaskSource = (*pluginWorkerBackend)(nil)
var _ worker.WorkerLifecycle = (*pluginWorkerBackend)(nil)
var _ coreworker.LeaseLossReporter = (*pluginWorkerBackend)(nil)
var _ executor.OutputReporter = (*pluginWorkerBackend)(nil)
var _ executor.GateEvaluationRecorder = (*pluginWorkerBackend)(nil)
var _ executor.WorkflowStateReporter = (*pluginWorkerBackend)(nil)

func (b *pluginWorkerBackend) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	err := b.route(ctx, daemonproto.MethodWorkerLeaseLost, daemonproto.WorkerLeaseLostParams{Loss: loss, ProcessDrain: b.wireProcessDrain(executor.ProcessDrainEvidenceFromContext(ctx))}, nil)
	// Transform-only: an unknown, absent or malformed code is returned unchanged
	// so decoding never refuses or drops a loss report.
	return daemonproto.DecodeLeaseLossReportError(err)
}

// ResolveRunBinding retrieves an existing saved grant without allocating an attempt.
func (b *pluginWorkerBackend) ResolveRunBinding(ctx context.Context, binding executor.LeaseBinding) (executor.RunBinding, error) {
	var out hostproto.WorkerResolveRunBindingResult
	host, err := b.requiredProcessHost(ctx)
	if err != nil {
		return executor.RunBinding{}, err
	}
	err = b.route(ctx, hostproto.MethodWorkerResolveRunBinding, hostproto.WorkerResolveRunBindingParams{RunContractVersion: hostproto.WorkerRunContractVersion, ExecutionID: binding.ExecutionID, Lease: binding.Lease, ProcessDrainVersion: 1, ProcessHost: host}, &out)
	if err != nil {
		return executor.RunBinding{}, err
	}
	if err := out.Validate(binding.Lease); err != nil {
		return executor.RunBinding{}, err
	}
	return out.Run, nil
}

func (b *pluginWorkerBackend) processRecoveryDeclared() bool {
	if b.router == nil {
		return false
	}
	for _, declaration := range b.router.Binding("daemon").Capabilities {
		if declaration.Name == daemonproto.CapabilityProcessDrainRecovery {
			return true
		}
	}
	return false
}

var processRecoveryNativeHost = procidentity.ProcessHostIdentity

func (b *pluginWorkerBackend) requiredProcessHost(ctx context.Context) (daemonproto.ProcessHostIdentity, error) {
	if !b.processRecoveryDeclared() {
		return daemonproto.ProcessHostIdentity{}, daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "process drain recovery capability required before grant", daemonproto.ErrorKindProcessDrainRequired)
	}
	host, err := processRecoveryNativeHost(ctx)
	if err != nil {
		// The capture ran in this process, so its ordered source diagnostic is
		// the operator's remedy: keep it verbatim behind the typed refusal.
		return host, daemonproto.ErrorWithKind("UNAUTHORIZED", "native process origin unavailable: "+err.Error(), daemonproto.ErrorKindProcessRecoveryOriginCaptureFailed)
	}
	return host, nil
}
