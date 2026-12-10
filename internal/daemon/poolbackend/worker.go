// Package poolbackend adapts the core pool store to the worker ports.
package poolbackend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	coord "wefthq.dev/weft/core/plugin/poolcoordproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

// Worker serves pool runs from the caller-owned store. A registration
// binds this instance to one session for its lifetime.
type Worker struct {
	store        *poolstore.Store
	coordination *Coordination
	target       string
	ttl          time.Duration
	heartbeat    time.Duration

	mu         sync.Mutex
	session    poolstore.WorkerSession
	registered bool
	closed     bool
	pollKey    string
}

// LeaseRequest carries dispatch's frozen execution inputs.
type LeaseRequest struct {
	TaskSpec      json.RawMessage        `json:"task_spec"`
	Contract      executor.TaskContract  `json:"contract"`
	Workflow      *executor.WorkflowSpec `json:"workflow,omitempty"`
	SessionID     string                 `json:"session_id,omitempty"`
	OccurrenceKey string                 `json:"occurrence_key,omitempty"`
}

type TaskCoordinationRequiredError struct{}

func (*TaskCoordinationRequiredError) Error() string {
	return "task-backed pool effects require task coordination"
}

func NewWorker(store *poolstore.Store, root, target string, ttl, heartbeat time.Duration) (*Worker, error) {
	if store == nil || root == "" || target == "" || heartbeat <= 0 || ttl <= heartbeat {
		return nil, fmt.Errorf("%w: worker requires a store, root, target and heartbeat shorter than the lease", poolstore.ErrInvalid)
	}
	return &Worker{
		store: store, target: target, ttl: ttl, heartbeat: heartbeat,
		session: poolstore.WorkerSession{ProjectRoot: root, SessionInstance: rand.Text()},
	}, nil
}

func NewCoordinatedWorker(coordination *Coordination, target string, ttl, heartbeat time.Duration) (*Worker, error) {
	w, err := NewWorker(coordination.Store, coordination.Scope.ProjectRoot, target, ttl, heartbeat)
	if err != nil {
		return nil, err
	}
	w.coordination = coordination
	return w, nil
}

func (w *Worker) Register(ctx context.Context, identity worker.WorkerIdentity) (worker.RegisterResponse, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return worker.RegisterResponse{}, poolstore.ErrUnavailable
	}
	if w.session.WorkerID != "" && w.session.WorkerID != identity.WorkerID {
		return worker.RegisterResponse{}, poolstore.ErrConflict
	}
	// Keep the same identity across an uncertain registration commit.
	w.session.WorkerID = identity.WorkerID
	capacity := identity.MaxParallel
	if capacity == 0 {
		capacity = 1
	}
	err := w.store.Register(ctx, poolstore.Registration{
		WorkerSession: w.session, Engines: identity.Engines, Capacity: capacity, Target: w.target,
	})
	if err != nil {
		return worker.RegisterResponse{}, err
	}
	w.registered = true
	return worker.RegisterResponse{Accepted: true, WorkerID: identity.WorkerID, HeartbeatInterval: w.heartbeat}, nil
}

func (w *Worker) activeSession() (poolstore.WorkerSession, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.registered || w.closed {
		return poolstore.WorkerSession{}, poolstore.ErrUnavailable
	}
	return w.session, nil
}

func (w *Worker) Heartbeat(ctx context.Context) (worker.HeartbeatResponse, error) {
	session, err := w.activeSession()
	if err != nil {
		return worker.HeartbeatResponse{}, err
	}
	now, err := w.store.Pulse(ctx, session)
	if err != nil {
		return worker.HeartbeatResponse{}, err
	}
	losses, err := w.store.SessionLosses(ctx, session, now)
	if err != nil {
		return worker.HeartbeatResponse{}, err
	}
	return worker.HeartbeatResponse{OK: true, ServerTime: now, LostLeases: losses}, nil
}

func (w *Worker) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	if w.registered {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := w.store.CloseSession(ctx, w.session); err != nil {
			return err
		}
	}
	w.closed = true
	return nil
}

func (w *Worker) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.registered || w.closed {
		return nil, executor.ErrNotRegistered
	}
	if w.pollKey == "" {
		w.pollKey = rand.Text()
	}
	offer, err := w.store.AcquireNext(ctx, poolstore.AcquireNextRequest{
		WorkerSession: w.session, OperationKey: w.pollKey, TTL: w.ttl, TasklessOnly: w.coordination == nil,
	})
	var uncertain *poolstore.CommitUnknownError
	if errors.As(err, &uncertain) {
		return nil, err // The next poll recovers this exact offer.
	}
	w.pollKey = ""
	if errors.Is(err, poolstore.ErrNotFound) || errors.Is(err, poolstore.ErrUnavailable) ||
		errors.Is(err, poolstore.ErrStaleGrant) || errors.Is(err, poolstore.ErrExpired) {
		return nil, executor.ErrNoTasks
	}
	if err != nil {
		return nil, err
	}
	ref := offer.ExecutionRef(w.session.ProjectRoot)
	req, err := readLeaseRequest(offer.Run.Request)
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, settleErr := w.store.SettleTerminal(cleanup, poolstore.TerminalRequest{
			ExecutionRef: ref, OperationKey: "invalid-lease-request", Kind: poolstore.TerminalFail,
			Result: []byte(`"invalid frozen lease request"`),
		})
		return nil, errors.Join(err, settleErr)
	}
	return &executor.TaskLease{
		Run: ref.Binding.Run, ExecutionID: ref.Binding.ExecutionID,
		LeaseToken: ref.Binding.Lease.Token, LeaseGeneration: ref.Binding.Lease.Generation,
		LeaseTimeout: w.ttl, RequiredEngine: offer.Run.RequiredEngine,
		TaskSpec: req.TaskSpec, Contract: req.Contract, TaskID: offer.Run.TaskRef, Workflow: req.Workflow,
	}, nil
}

func readLeaseRequest(raw []byte) (LeaseRequest, error) {
	var req LeaseRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return LeaseRequest{}, fmt.Errorf("%w: decode frozen lease request: %v", poolstore.ErrInvalid, err)
	}
	if len(req.TaskSpec) == 0 || bytes.Equal(req.TaskSpec, []byte("null")) || dec.Decode(new(json.RawMessage)) != io.EOF {
		return LeaseRequest{}, fmt.Errorf("%w: frozen lease request requires one task specification", poolstore.ErrInvalid)
	}
	return req, nil
}

func (w *Worker) execution(ctx context.Context, token string) (poolstore.ExecutionRef, error) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if ok && binding.TaskID != "" && w.coordination == nil {
		return poolstore.ExecutionRef{}, &TaskCoordinationRequiredError{}
	}
	if !ok || token == "" || token != binding.Lease.Token || binding.Lease != binding.Run.Lease ||
		binding.Run.Validate() != nil || binding.ExecutionID == "" {
		return poolstore.ExecutionRef{}, executor.ErrInvalidRunBinding
	}
	session, err := w.activeSession()
	return poolstore.ExecutionRef{WorkerSession: session, Binding: binding.Canonical()}, err
}

func boundError(ref poolstore.ExecutionRef, err error) error {
	var reason executor.LeaseLossReason
	switch {
	case errors.Is(err, poolstore.ErrExpired):
		reason = executor.LeaseLossExpired
	case errors.Is(err, poolstore.ErrStaleGrant):
		reason = executor.LeaseLossOwnerMismatch
	default:
		return err
	}
	return &executor.LeaseLostError{
		Loss: executor.LeaseLoss{
			ExecutionID: ref.Binding.ExecutionID, TaskID: ref.Binding.TaskID, Lease: ref.Binding.Lease, Reason: reason,
		},
		Err: err,
	}
}

func (w *Worker) RenewLease(ctx context.Context, lease executor.LeaseRef) (worker.LeaseRenewal, error) {
	ref, err := w.execution(ctx, lease.Token)
	if err != nil {
		return worker.LeaseRenewal{}, err
	}
	if lease != ref.Binding.Lease {
		return worker.LeaseRenewal{}, executor.ErrInvalidRunBinding
	}
	renewal, err := w.store.RenewExecution(ctx, ref, rand.Text(), w.ttl)
	if errors.Is(err, poolstore.ErrBusy) {
		return worker.LeaseRenewal{}, &executor.RenewalTransientError{
			Binding: ref.Binding, Category: "store_busy", Phase: "renewal_update", Err: err,
		}
	}
	if err != nil {
		return worker.LeaseRenewal{}, boundError(ref, err)
	}
	serverTime, err := timefmt.Parse(renewal.RenewedAt)
	if err != nil {
		return worker.LeaseRenewal{}, err
	}
	expiry, err := timefmt.Parse(renewal.ExpiresAt)
	if err != nil {
		return worker.LeaseRenewal{}, err
	}
	return worker.LeaseRenewal{Lease: lease, ServerTime: serverTime, ExpiresAt: expiry}, nil
}

func (w *Worker) DeclineLease(ctx context.Context, lease executor.LeaseRef) error {
	ref, err := w.execution(ctx, lease.Token)
	if err != nil {
		return err
	}
	if lease != ref.Binding.Lease {
		return executor.ErrInvalidRunBinding
	}
	return boundError(ref, w.store.Decline(ctx, ref))
}

func (w *Worker) LockTask(ctx context.Context, taskID, locker string) error {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	if taskID == "" && binding.TaskID == "" {
		return nil
	}
	ref, err := w.taskExecution(ctx, taskID, locker)
	if err != nil {
		return err
	}
	if err := w.coordination.lock(ctx, ref); err != nil {
		return boundError(ref, err)
	}
	offer, err := w.store.ResolveExecution(ctx, ref)
	if err != nil {
		return err
	}
	lease, err := readLeaseRequest(offer.Run.Request)
	if err != nil || lease.Workflow == nil {
		return err
	}
	return boundError(ref, w.coordination.ack(ctx, ref))
}

func (w *Worker) taskExecution(ctx context.Context, task, locker string) (poolstore.ExecutionRef, error) {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	ref, err := w.execution(ctx, binding.Lease.Token)
	if err == nil && (task == "" || task != binding.TaskID || locker != ref.WorkerID) {
		err = executor.ErrInvalidRunBinding
	}
	return ref, err
}

func (w *Worker) UnlockTask(ctx context.Context, taskID, lockerID string) error {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	if taskID == "" && binding.TaskID == "" {
		return nil
	}
	ref, err := w.taskExecution(ctx, taskID, lockerID)
	if err != nil {
		return err
	}
	return boundError(ref, w.coordination.release(ctx, ref))
}

func (w *Worker) AckTask(ctx context.Context, token string) error {
	ref, err := w.execution(ctx, token)
	if err != nil {
		return err
	}
	if ref.Binding.TaskID != "" {
		return boundError(ref, w.coordination.ack(ctx, ref))
	}
	return boundError(ref, w.store.AckExecution(ctx, ref))
}

func (w *Worker) Progress(ctx context.Context, token string, percent int, message string) error {
	return w.reportProgress(ctx, token, coord.ProgressCommand{Percentage: percent, Message: message})
}

func (w *Worker) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	return w.reportProgress(ctx, token, coord.ProgressCommand{Workflow: &coord.WorkflowEntry{From: from, State: state}})
}

func (w *Worker) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	return w.reportProgress(ctx, binding.Lease.Token, coord.ProgressCommand{Gate: &record})
}

func (w *Worker) reportProgress(ctx context.Context, token string, command coord.ProgressCommand) error {
	ref, err := w.execution(ctx, token)
	if err != nil {
		return err
	}
	if ref.Binding.TaskID != "" {
		return boundError(ref, w.coordination.progress(ctx, ref, command))
	}
	if command.Workflow != nil || command.Gate != nil {
		return &TaskCoordinationRequiredError{}
	}
	return boundError(ref, w.store.RecordProgress(ctx, ref, command.Percentage, command.Message))
}

func (w *Worker) Complete(ctx context.Context, token string, result executor.RunResult) error {
	return w.terminal(ctx, token, poolstore.TerminalComplete, result, result.WorkspaceResultRef, nil)
}

func (w *Worker) Fail(ctx context.Context, token string, reason string) error {
	return w.FailWithDrain(ctx, token, reason, executor.ProcessDrainEvidenceFromContext(ctx))
}

func (w *Worker) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	return w.EscalateWithDrain(ctx, token, event, executor.ProcessDrainEvidenceFromContext(ctx))
}

func (w *Worker) FailWithDrain(ctx context.Context, token, reason string, drain executor.DrainEvidence) error {
	return w.terminal(ctx, token, poolstore.TerminalFail, reason, nil, &drain)
}

func (w *Worker) EscalateWithDrain(ctx context.Context, token string, event executor.EscalationEvent, drain executor.DrainEvidence) error {
	return w.terminal(ctx, token, poolstore.TerminalEscalate, event, nil, &drain)
}

func (w *Worker) terminal(ctx context.Context, token string, kind poolstore.TerminalKind, payload any, result *executor.WorkspaceResultRef, drain *executor.DrainEvidence) error {
	ref, err := w.execution(ctx, token)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req := poolstore.TerminalRequest{
		ExecutionRef: ref, Kind: kind, OperationKey: runnerTerminalKey, Result: raw, ResultRef: result, Drain: drain,
	}
	if ref.Binding.TaskID != "" {
		if req.Drain == nil {
			evidence := executor.ProcessDrainEvidenceFromContext(ctx)
			req.Drain = &evidence
		}
		req.Drain = executor.CloneDrainEvidence(req.Drain)
		for i := range req.Drain.Evidence {
			if req.Drain.Evidence[i].Owned == nil {
				req.Drain.Evidence[i].Owned = []execproc.ProcessIdentity{}
			}
		}
		return boundError(ref, w.coordination.terminal(ctx, req, payload))
	}
	if kind == poolstore.TerminalEscalate {
		// The core terminal receipt is the taskless run's escalation record.
		req.EscalationID = "pool/" + ref.Binding.ExecutionID
	}
	_, err = w.store.SettleTerminal(ctx, req)
	return boundError(ref, err)
}

func (w *Worker) ProcessDrainPolicy() executor.ProcessDrainPolicy {
	return executor.ProcessDrainPolicy{Provider: "pool", HoldsUnknown: true, AcceptsNoEngineLaunch: true}
}

func (w *Worker) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	ref, err := w.execution(ctx, loss.Lease.Token)
	if err != nil {
		return err
	}
	if loss.ExecutionID != ref.Binding.ExecutionID || loss.TaskID != ref.Binding.TaskID || loss.Lease != ref.Binding.Lease {
		return executor.ErrInvalidRunBinding
	}
	return boundError(ref, w.store.RecordLoss(ctx, ref, loss.Reason, executor.ProcessDrainEvidenceFromContext(ctx)))
}

var (
	_ worker.TaskLeaser                   = (*Worker)(nil)
	_ worker.WorkerLifecycle              = (*Worker)(nil)
	_ worker.LeaseRenewer                 = (*Worker)(nil)
	_ worker.LeaseDecliner                = (*Worker)(nil)
	_ worker.TaskLocker                   = (*Worker)(nil)
	_ executor.TaskSource                 = (*Worker)(nil)
	_ worker.LeaseLossReporter            = (*Worker)(nil)
	_ executor.ProcessDrainPolicyProvider = (*Worker)(nil)
	_ executor.ProcessDrainReporter       = (*Worker)(nil)
)
