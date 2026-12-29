package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"log/slog"
	"sort"
	"sync"
	"time"
)

type runEventSessionKey struct{}
type deliveredRunEvent struct {
	event   RunEvent
	receipt EventReceipt
	err     error
}

// RunEventSession serializes all producers with one admitted run stream. It is
// invocation-local, not a durable cursor or another terminal outcome latch.
type RunEventSession struct {
	delivery         chan struct{}
	diagnosticMu     sync.Mutex
	diagnosticCancel context.CancelFunc
	requiredWaiters  int
	diagnosticIO     chan struct{}
	// diagnosticTestHook is nil in production; a test uses it to observe the
	// diagnostic slot at the moment the worker signals completion.
	diagnosticTestHook func()
	requireResult      bool
	stage              *string
	visits             uint64
	binding            LeaseBinding
	sink               EventSink
	mu                 sync.Mutex
	next               uint64
	delivered          map[string]deliveredRunEvent
	failure            *SinkDeliveryError
	failures           []error
	start              time.Time
	drainDeadline      time.Time
}

// NewRunEventSession consumes an authenticated binding and separately supplied
// next sequence. It never derives identity or resets sequence from Attempt.
func NewRunEventSession(binding LeaseBinding, sink EventSink, next uint64, requireResult ...bool) (*RunEventSession, error) {
	if err := binding.Run.Validate(); err != nil {
		return nil, err
	}
	if binding.Run.Lease != binding.Lease {
		return nil, ErrInvalidRunBinding
	}
	if sink == nil || next == 0 {
		return nil, errors.New("sink and positive next sequence required")
	}
	requires := len(requireResult) > 0 && requireResult[0]
	return &RunEventSession{requireResult: requires, delivery: make(chan struct{}, 1), diagnosticIO: make(chan struct{}, 1), binding: binding, sink: sink, next: next, delivered: make(map[string]deliveredRunEvent)}, nil
}
func WithRunEventSession(ctx context.Context, s *RunEventSession) context.Context {
	return context.WithValue(ctx, runEventSessionKey{}, s)
}
func RunEventSessionFromContext(ctx context.Context) *RunEventSession {
	s, _ := ctx.Value(runEventSessionKey{}).(*RunEventSession)
	return s
}
func (s *RunEventSession) CheckWorkflowEffects() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return s.failure
	}
	return nil
}
func (s *RunEventSession) Failures() []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]error(nil), s.failures...)
}
func (s *RunEventSession) Observation() (time.Time, []EventReceipt) {
	s.mu.Lock()
	defer s.mu.Unlock()
	receipts := make([]EventReceipt, 0, len(s.delivered))
	for _, value := range s.delivered {
		receipt := value.receipt
		if receipt.Event != nil {
			copy, err := FreezeRunEvent(*receipt.Event)
			if err == nil {
				receipt.Event = &copy
			}
		}
		receipts = append(receipts, receipt)
	}
	sort.Slice(receipts, func(i, j int) bool { return receipts[i].Sequence < receipts[j].Sequence })
	return s.start, receipts
}

// Deliver orders and freezes an event and retains stable exact-retry receipts.
func (s *RunEventSession) Deliver(ctx context.Context, e RunEvent) (EventReceipt, error) {
	durability := e.Durability
	if durability == "" {
		durability = RunEventDurability(e.Kind)
	}
	if durability == "required" {
		s.preemptDiagnostics()
		defer s.releaseRequiredWaiter()
	}
	select {
	case s.delivery <- struct{}{}:
	case <-ctx.Done():
		return EventReceipt{}, ctx.Err()
	}
	defer func() { <-s.delivery }()
	s.mu.Lock()
	held := true
	// The provider and canonical encoder run outside mu. Unwinding their panic
	// releases the ordered delivery token without unlocking an unheld mutex.
	defer func() {
		if held {
			s.mu.Unlock()
		}
	}()
	if prior, ok := s.delivered[e.EventID]; ok && e.EventID != "" {
		// A retry may omit every field the session assigned on first delivery.
		// Resolve the path-specific pair from the prior receipt, then normalise
		// exactly as first delivery so comparison is against the frozen event.
		if e.Timestamp.IsZero() {
			e.Timestamp = prior.event.Timestamp
		}
		if e.Sequence == 0 {
			e.Sequence = prior.event.Sequence
		}
		e, err := s.normalizeRunEvent(e)
		if err != nil {
			return EventReceipt{}, err
		}
		a, _ := canonicalRunEventJSON(prior.event)
		b, _ := canonicalRunEventJSON(e)
		if !bytes.Equal(a, b) {
			return EventReceipt{}, errors.New("conflicting event retry")
		}
		receipt := prior.receipt
		if receipt.Event != nil {
			copy, err := FreezeRunEvent(*receipt.Event)
			if err != nil {
				return EventReceipt{}, err
			}
			receipt.Event = &copy
		}
		return receipt, prior.err
	}
	if e.EventID == "" {
		e.EventID = uuid.NewString()
	}
	if e.Sequence == 0 {
		e.Sequence = s.next
		s.next++
	}
	e, err := s.normalizeRunEvent(e)
	if err != nil {
		return EventReceipt{}, err
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	frozen, err := FreezeRunEvent(e)
	if err != nil {
		return EventReceipt{}, err
	}
	if s.failure != nil && !s.permitsAfterFailure(ctx, frozen) {
		return EventReceipt{}, s.failure
	}
	held = false
	s.mu.Unlock()
	encoded, encodingErr := canonicalRunEventJSON(frozen)
	if encodingErr != nil {
		s.mu.Lock()
		held = true
		return EventReceipt{}, encodingErr
	}
	if bytes.Contains(encoded, []byte(s.binding.Lease.Token)) {
		s.mu.Lock()
		held = true
		failure := &SinkDeliveryError{Kind: frozen.Kind, EventID: frozen.EventID, Durability: frozen.Durability, Err: errors.New("public event contains private acquisition material")}
		if frozen.Durability == "required" && s.failure == nil {
			s.failure = failure
		}
		s.failures = append(s.failures, failure)
		return EventReceipt{}, failure
	}
	receipt, err := s.deliverFrozen(ctx, frozen)
	s.mu.Lock()
	held = true
	if err == nil {
		err = ValidateEventReceipt(frozen, receipt)
	}
	if err != nil {
		copy, copyErr := FreezeRunEvent(frozen)
		if copyErr != nil {
			return EventReceipt{}, copyErr
		}
		receipt = EventReceipt{EventID: frozen.EventID, Sequence: frozen.Sequence, Guarantee: "delivery-unconfirmed", Event: &copy}
		failure := &SinkDeliveryError{Kind: frozen.Kind, EventID: frozen.EventID, Durability: frozen.Durability, Err: err}
		s.failures = append(s.failures, failure)
		if frozen.Durability == "required" && s.failure == nil {
			s.failure = failure
		}
		err = failure
		if frozen.Durability == "best-effort" {
			slog.Warn("run event diagnostic delivery failed", "kind", frozen.Kind, "event_id", frozen.EventID)
		}
	}
	if err == nil && receipt.Event == nil {
		copy, copyErr := FreezeRunEvent(frozen)
		if copyErr != nil {
			return EventReceipt{}, copyErr
		}
		receipt.Event = &copy
	}
	s.delivered[frozen.EventID] = deliveredRunEvent{frozen, receipt, err}
	if receipt.Event != nil {
		copy, copyErr := FreezeRunEvent(*receipt.Event)
		if copyErr != nil {
			return EventReceipt{}, copyErr
		}
		receipt.Event = &copy
	}
	return receipt, err
}

// normalizeRunEvent rejects a caller-supplied binding mismatch and fills every
// session-owned envelope field from the authenticated binding. Sequence and
// Timestamp stay path-specific and are resolved by the caller.
func (s *RunEventSession) normalizeRunEvent(e RunEvent) (RunEvent, error) {
	if (e.RunID != "" && e.RunID != s.binding.Run.RunID) || (e.Attempt != 0 && e.Attempt != s.binding.Run.Attempt) || (e.LeaseGeneration != "" && e.LeaseGeneration != s.binding.Lease.Generation) {
		return RunEvent{}, ErrInvalidRunBinding
	}
	e.SchemaVersion = 1
	e.RunID = s.binding.Run.RunID
	e.Attempt = s.binding.Run.Attempt
	e.LeaseGeneration = s.binding.Lease.Generation
	if e.Producer == "" {
		e.Producer = "host"
	}
	if e.EvidenceLevel == "" {
		e.EvidenceLevel = "host-observed"
	}
	if e.Durability == "" {
		e.Durability = RunEventDurability(e.Kind)
	}
	return e, nil
}

// preemptDiagnostics reserves priority before waiting for the ordered slot.
func (s *RunEventSession) preemptDiagnostics() {
	s.diagnosticMu.Lock()
	defer s.diagnosticMu.Unlock()
	s.requiredWaiters++
	if s.diagnosticCancel != nil {
		s.diagnosticCancel()
	}
}
func (s *RunEventSession) releaseRequiredWaiter() {
	s.diagnosticMu.Lock()
	s.requiredWaiters--
	s.diagnosticMu.Unlock()
}
func (s *RunEventSession) deliverFrozen(ctx context.Context, e RunEvent) (EventReceipt, error) {
	// A checkpoint save is a synchronous recovery operation, not diagnostic
	// telemetry. Its failure remains best-effort and recovery-pending, but an
	// unrelated diagnostic worker or required waiter cannot skip/cancel it.
	// The ordered delivery slot remains held until the physical save returns.
	if e.Durability != "best-effort" || e.Kind == "checkpoint_save" {
		if _, scheduled := ctx.Value(terminalWriteKey{}).(*terminalWrite); scheduled {
			if err := terminalContextError(ctx); err != nil {
				if e.Kind == "terminal_outcome" && errors.Is(err, context.DeadlineExceeded) {
					err = TerminalDeliveryBudgetExhausted(s.binding.TaskID)
				}
				return EventReceipt{}, err
			}
		}
		return s.sink.Deliver(WithLeaseBinding(ctx, s.binding), e)
	}
	// A canceled, non-cooperative provider cannot accumulate diagnostic workers.
	select {
	case s.diagnosticIO <- struct{}{}:
	default:
		return EventReceipt{}, errors.New("diagnostic delivery still in flight")
	}
	diagnostic, cancel := context.WithCancel(ctx)
	budget := TerminalDrainBudget
	if e.Kind == "output_tail" && OutputFlushInterval < budget {
		budget = OutputFlushInterval
	}
	timer := time.AfterFunc(budget, cancel)
	defer timer.Stop()
	defer cancel()
	s.diagnosticMu.Lock()
	s.diagnosticCancel = cancel
	if s.requiredWaiters > 0 {
		cancel()
	}
	s.diagnosticMu.Unlock()
	defer func() { s.diagnosticMu.Lock(); s.diagnosticCancel = nil; s.diagnosticMu.Unlock() }()
	type reply struct {
		receipt EventReceipt
		err     error
	}
	done := make(chan reply, 1)
	go func() {
		// Release the in-flight slot before signalling completion: the next
		// diagnostic emission must not race the worker's retirement. The slot
		// stays held until the sink call has returned, and the once guard keeps
		// the release single even if the sink panics.
		var once sync.Once
		release := func() { once.Do(func() { <-s.diagnosticIO }) }
		defer release()
		receipt, err := s.sink.Deliver(WithLeaseBinding(diagnostic, s.binding), e)
		release()
		if s.diagnosticTestHook != nil {
			s.diagnosticTestHook()
		}
		done <- reply{receipt, err}
	}()
	select {
	case <-diagnostic.Done():
		return EventReceipt{}, diagnostic.Err()
	case result := <-done:
		if diagnostic.Err() != nil {
			return EventReceipt{}, diagnostic.Err()
		}
		return result.receipt, result.err
	}
}
func (s *RunEventSession) permitsAfterFailure(ctx context.Context, e RunEvent) bool {
	if e.Kind == "recovery_hold" || e.Kind == "checkpoint_clear" {
		return true
	}
	if e.Kind == "workspace_disposition" {
		var disposition eventDisposition
		return json.Unmarshal(e.Payload, &disposition) == nil &&
			(disposition.Value == WorktreeCleanupReady || disposition.Value == WorktreeInspectionOnly) &&
			preparedRetentionAllowed(ctx, s.binding)
	}
	if e.Kind != "terminal_outcome" {
		return false
	}
	cap := preparedRunEventFromContext(ctx)
	if cap == nil || cap.payload.Kind != TerminalReportFail {
		return false
	}
	return s.failure.Kind == "lease_ack" || s.failure.Kind == "state_ack" || s.failure.Kind == "progress"
}
func (s *RunEventSession) emit(ctx context.Context, kind string, payload any) (EventReceipt, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return EventReceipt{}, err
	}
	var stage *string
	if kind == "progress" || kind == "gate_evaluation" {
		s.mu.Lock()
		if s.stage != nil {
			copy := *s.stage
			stage = &copy
			var fields map[string]json.RawMessage
			if json.Unmarshal(data, &fields) == nil && fields != nil {
				visit, _ := json.Marshal(s.visits)
				fields["stage_visit"] = visit
				data, err = json.Marshal(fields)
				if err != nil {
					s.mu.Unlock()
					return EventReceipt{}, err
				}
			}
		}
		s.mu.Unlock()
	}
	return s.Deliver(ctx, RunEvent{Kind: kind, Stage: stage, Payload: data})
}

// RecordRunStart records this invocation's known start, never an original start
// reconstructed from another acquisition. Failure is informational only.
func (s *RunEventSession) RecordRunStart(ctx context.Context) {
	s.mu.Lock()
	if !s.start.IsZero() {
		s.mu.Unlock()
		return
	}
	s.start = time.Now().UTC()
	start := s.start
	s.mu.Unlock()
	run := s.binding.Run
	facts := map[string]any{"run_started_at": start, "start_scope": "invocation", "placement": run.Placement, "dispatched_at": run.DispatchedAt, "latency_ns": start.Sub(run.DispatchedAt).Nanoseconds(), "clock_anomaly": start.Before(run.DispatchedAt)}
	if run.PredecessorRunID != "" {
		facts["predecessor_run_id"] = run.PredecessorRunID
	}
	_, _ = s.emit(ctx, "run_start", facts)
	_, _ = s.emit(ctx, "placement", facts)
	_, _ = s.emit(ctx, "dispatch_to_start_latency", facts)
}
func RecordRunStart(ctx context.Context) {
	if s := RunEventSessionFromContext(ctx); s != nil {
		s.RecordRunStart(ctx)
	}
}
func (s *RunEventSession) BeginTerminalDrain(deadline time.Time) {
	s.diagnosticMu.Lock()
	if s.diagnosticCancel != nil {
		s.diagnosticCancel()
	}
	s.diagnosticMu.Unlock()
	s.mu.Lock()
	s.drainDeadline = deadline
	s.mu.Unlock()
}
func (s *RunEventSession) Drain(ctx context.Context) error {
	s.preemptDiagnostics()
	defer s.releaseRequiredWaiter()
	s.mu.Lock()
	deadline := s.drainDeadline
	s.mu.Unlock()
	if !deadline.IsZero() {
		// A terminal drain reached through a canceled run context still owns its
		// budget: detach cancellation and bound by the deadline. Without a
		// deadline every wait stays bounded by the caller's context.
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(context.WithoutCancel(ctx), deadline)
		defer cancel()
	}
	select {
	case s.delivery <- struct{}{}:
		<-s.delivery
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func StopRunOutput(ctx context.Context, stop func()) func() {
	return func() {
		stop()
		if s := RunEventSessionFromContext(ctx); s != nil {
			_ = s.Drain(ctx)
		}
	}
}
