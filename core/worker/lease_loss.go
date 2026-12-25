package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"wefthq.dev/weft/core/executor"
)

type leaseState uint8

const (
	leaseActive leaseState = iota
	leaseSettling
	leaseLost
	leaseRetired
)

var (
	errLeaseSettling = errors.New("lease is settling a terminal report")
	errLeaseRetired  = errors.New("lease execution retired")
)

// LeaseHandle controls one acquisition. Never reuse a handle for another run,
// even if its provider repeats a task ID or lease token. Local admission is
// independent of provider-side fencing of previously admitted writes.
type LeaseHandle struct {
	binding     executor.LeaseBinding
	hostAdhoc   bool
	parent      context.Context
	ctx         context.Context
	cancel      context.CancelCauseFunc
	stopParent  func() bool
	release     func()
	observe     func(executor.LeaseLoss)
	releaseOnce sync.Once
	observed    chan struct{}

	lossProofConfirmed bool
	mu                 sync.Mutex
	state              leaseState
	outcome            *executor.TerminalOutcomeLatch
	renewal            *renewalController
	attemptDone        chan struct{}
	renewalSettled     chan struct{}
	ordinaryDone       <-chan struct{}
	ordinaryContext    context.Context
	taskToken          string
	cancelOrdinary     context.CancelFunc
	joinStarted        chan<- struct{}
	joinDeadlineSignal <-chan time.Time
	settleDeadline     time.Time
	authorityDeadline  time.Time
	authorityNow       func() time.Time
	delivery           *preparedDelivery
	runs               *leaseRuns
}

func newLeaseHandle(parent context.Context, binding executor.LeaseBinding, release func(), observe func(executor.LeaseLoss)) *LeaseHandle {
	outcome := executor.NewTerminalOutcomeLatch(binding)
	ctx, cancel := context.WithCancelCause(executor.WithTerminalOutcomeLatch(executor.WithLeaseBinding(context.WithoutCancel(parent), binding), outcome))
	// Loss uses the canonical finalizer-owned cancellation path. The child
	// also lets settlement close ordinary effects while reporting stays live.
	ordinary, cancelOrdinary := context.WithCancel(ctx)
	h := &LeaseHandle{outcome: outcome, binding: binding, parent: parent, ctx: ctx, cancel: cancel, release: release, observe: observe, observed: make(chan struct{}), renewalSettled: make(chan struct{}), ordinaryDone: ordinary.Done(), ordinaryContext: ordinary, cancelOrdinary: cancelOrdinary}
	h.ctx = executor.WithManagedEntryCheck(h.ctx, h.confirmManagedEntry)
	h.stopParent = context.AfterFunc(parent, func() { h.localStop(context.Cause(parent)) })
	if parent.Err() != nil {
		h.localStop(context.Cause(parent))
	}
	return h
}

// Context is cancelled by loss, and by local stop before explicit readiness.
// Prepared delivery defers local shutdown only under its original deadline.
func (h *LeaseHandle) Context() context.Context { return h.ctx }

// Binding returns a value copy of the identity captured at acquisition.
func (h *LeaseHandle) Binding() executor.LeaseBinding { return h.binding }

// Active is the renewal admission seam. A renewal callback must check this
// before interpreting a late response; settling is not a renewed acquisition.
func (h *LeaseHandle) Active() bool {
	h.expireConfirmedAuthority()
	if h.parent.Err() != nil {
		h.localStop(context.Cause(h.parent))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.state == leaseActive
}

// Check admits an ordinary effect. The lock marks local admission only;
// remote calls never hold it and receive the separately cancelled run context.
func (h *LeaseHandle) Check() error {
	h.expireConfirmedAuthority()
	if h.parent.Err() != nil {
		h.localStop(context.Cause(h.parent))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.checkLocked()
}

func (h *LeaseHandle) checkLocked() error {
	if loss := h.outcome.LossError(); loss != nil {
		return loss
	}
	switch h.state {
	case leaseActive:
		return nil
	case leaseSettling:
		return errLeaseSettling
	default:
		return errLeaseRetired
	}
}

// BeginSettling closes ordinary effect admission before a terminal call. A
// typed ownership refusal from that call can still transition settling to lost.
func (h *LeaseHandle) BeginSettling() error {
	if h.parent.Err() != nil {
		h.localStop(context.Cause(h.parent))
	}
	return h.beginTerminal("")
}

func (h *LeaseHandle) beginTerminal(kind executor.TerminalReportKind) error {
	if h.parent.Err() != nil {
		h.localStop(context.Cause(h.parent))
	}
	h.mu.Lock()
	if err := h.outcome.BeginReport(kind, h.reportFactsLocked()); err != nil {
		h.mu.Unlock()
		return err
	}
	if h.state == leaseActive {
		close(h.renewalSettled)
	}
	h.closeOrdinaryLocked()
	h.state = leaseSettling
	if h.delivery != nil && kind != "" {
		h.delivery.reportInFlight = true
	}
	if h.settleDeadline.IsZero() {
		h.settleDeadline = time.Now().Add(workerDrainBudget)
	}
	done, deadline := h.attemptDone, h.settleDeadline
	h.mu.Unlock()
	return h.joinTerminal(done, deadline)
}

func (h *LeaseHandle) joinTerminal(done <-chan struct{}, deadline time.Time) error {
	if h.joinStarted != nil {
		select {
		case h.joinStarted <- struct{}{}:
		default:
		}
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	timerC := timer.C
	if h.joinDeadlineSignal != nil {
		timerC = h.joinDeadlineSignal
	}
	h.mu.Lock()
	reportingDone := h.ctx.Done()
	if h.delivery != nil {
		reportingDone = h.delivery.ctx.Done()
	}
	h.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-reportingDone:
			return h.terminalAdmissionError()
		case <-timerC:
			return h.deliveryBudgetError()
		}
	}
	h.mu.Lock()
	var reportingErr error
	if h.delivery != nil {
		reportingErr = h.delivery.ctx.Err()
	}
	now := time.Now
	if h.authorityNow != nil {
		now = h.authorityNow
	}
	expired := !h.authorityDeadline.IsZero() && !now().Before(h.authorityDeadline)
	h.mu.Unlock()
	if err := h.outcome.AdmissionError(nil); err != nil {
		return err
	}
	if reportingErr != nil && time.Now().Before(deadline) {
		return h.outcome.AdmissionError(&unsubmittedTerminalReport{reportingErr})
	}
	if !time.Now().Before(deadline) {
		return h.deliveryBudgetError()
	}
	if expired {
		// Publish revocation before waiting for any observer's administrative work.
		go h.loseRenewal(executor.LeaseLossExpired, errors.New("confirmed lease deadline expired"))
		select {
		case <-h.ctx.Done():
			return h.terminalAdmissionError()
		case <-timerC:
			return h.deliveryBudgetError()
		}
	}
	return nil
}
func (h *LeaseHandle) terminalAdmissionError() error {
	h.mu.Lock()
	var reportingErr error
	if h.delivery != nil {
		reportingErr = h.delivery.ctx.Err()
	}
	h.mu.Unlock()
	if err := h.outcome.AdmissionError(nil); err != nil {
		return err
	}
	if reportingErr != nil && !errors.Is(reportingErr, context.DeadlineExceeded) {
		return h.outcome.AdmissionError(&unsubmittedTerminalReport{reportingErr})
	}
	return h.outcome.AdmissionError(h.deliveryBudgetError())
}
func (h *LeaseHandle) deliveryBudgetError() error {
	err := executor.TerminalDeliveryBudgetExhausted(h.binding.TaskID)
	h.mu.Lock()
	delivery := h.delivery
	h.mu.Unlock()
	if delivery != nil {
		delivery.Publish(err)
	}
	return err
}

// ConfirmTerminal acknowledges the attempted report, separately from retiring
// execution or releasing its permit. Unconfirmed delivery never permits cleanup.
// The shared executor owner arbitrates acceptance against loss for every caller.
func (h *LeaseHandle) ConfirmTerminal() error {
	h.mu.Lock()
	if h.delivery != nil {
		d := h.delivery
		d.reportInFlight = false
		if d.index < len(d.outcome.Reports) {
			d.index++
		}
		d.confirmed = d.index == len(d.outcome.Reports)
		if d.confirmed && h.runs != nil {
			h.runs.confirmDelivery(d.key)
		}
	}
	stop, err := h.outcome.Acknowledge(h.reportFactsLocked())
	controller := h.renewal
	h.mu.Unlock()
	// Never take the controller lock while holding the handle lock.
	if stop && controller != nil {
		controller.stop()
	}
	return err
}

func (h *LeaseHandle) TerminalOutcomeLatch() *executor.TerminalOutcomeLatch { return h.outcome }
func (h *LeaseHandle) reportFactsLocked() executor.TerminalReportFacts {
	facts := executor.TerminalReportFacts{Active: h.state == leaseActive, Settling: h.state == leaseSettling, Unavailable: errLeaseRetired}
	if facts.Settling {
		facts.Unavailable = errLeaseSettling
	}
	if h.delivery != nil {
		facts.Prepared, facts.ReceiptComplete, facts.InFlight = true, h.delivery.confirmed, h.delivery.reportInFlight
	}
	return facts
}

// CanCleanup authorizes deletion of recovery evidence only after a confirmed
// terminal report. Lost/refused runs retain it independently of workspace policy.
func (h *LeaseHandle) CanCleanup() bool {
	if h.parent.Err() != nil {
		h.localStop(context.Cause(h.parent))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.outcome.CanCleanup()
}

// Lose is the only loss transition. True identifies its single winner. It
// cancels execution and returns the permit before observer/cleanup I/O or drain.
// The observer must return promptly, must not reenter setters or Run, and must
// not retire or wait for retirement/drain of its own handle, even indirectly.
func (h *LeaseHandle) Lose(reason executor.LeaseLossReason, cause error) bool {
	return h.lose(reason, cause, false, false)
}

// loseRenewal ignores callbacks after final confirmation. A prepared legacy
// sequence remains subject to authority loss until all reports are acknowledged.
func (h *LeaseHandle) loseRenewal(reason executor.LeaseLossReason, cause error) bool {
	return h.lose(reason, cause, true, reason == executor.LeaseLossExpired)
}

// A matching authenticated refusal is authoritative even if the local
// watchdog's deadline has not elapsed.
func (h *LeaseHandle) loseRenewalRefusal(loss *executor.LeaseLostError, cause error) bool {
	return h.lose(loss.Loss.Reason, cause, true, false)
}

func (h *LeaseHandle) refuseManagedEntry(ctx context.Context, cause error) error {
	h.loseRenewal(executor.LeaseLossRenewalUnavailable, cause)
	if loss := h.LossError(); loss != nil {
		return loss
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}
	// A concurrently closed outcome can decline to latch loss, but still
	// cannot supply confirmation for this invocation.
	return &executor.LeaseLostError{Loss: executor.LeaseLoss{
		ExecutionID: h.binding.ExecutionID, TaskID: h.binding.TaskID, Lease: h.binding.Lease,
		Reason: executor.LeaseLossRenewalUnavailable, ObservedAt: time.Now().UTC(),
	}, Err: cause}
}

func (h *LeaseHandle) lose(reason executor.LeaseLossReason, cause error, renewal, checkDeadline bool) bool {
	h.mu.Lock()
	if checkDeadline && !h.authorityDeadline.IsZero() {
		now := time.Now
		if h.authorityNow != nil {
			now = h.authorityNow
		}
		if now().Before(h.authorityDeadline) {
			h.mu.Unlock()
			return false
		}
	}

	loss := executor.LeaseLoss{ExecutionID: h.binding.ExecutionID, TaskID: h.binding.TaskID, Lease: h.binding.Lease, Reason: reason, ObservedAt: time.Now().UTC()}
	candidate := &executor.LeaseLostError{Loss: loss, Err: cause}
	if !h.outcome.ObserveLoss(candidate, renewal) {
		h.mu.Unlock()
		return false
	}
	h.state = leaseLost
	h.cancel(candidate)
	h.mu.Unlock()
	h.releasePermit()
	defer close(h.observed)
	if h.observe != nil {
		h.observe(loss)
	}
	return true
}

func (h *LeaseHandle) releasePermit() {
	settlement := h.ctx
	h.mu.Lock()
	var frozen *executor.DrainEvidence
	confirmed, complete := false, false
	if h.delivery != nil && len(h.delivery.outcome.Reports) == 1 {
		payload := h.delivery.outcome.Reports[0]
		if h.delivery.notificationFallback != nil {
			payload = *h.delivery.notificationFallback
		}
		frozen = executor.CloneDrainEvidence(payload.ProcessDrain)
		confirmed = h.delivery.confirmed
		complete = confirmed && payload.Kind == executor.TerminalReportComplete
	}
	declared := executor.ProcessDrainPolicyFromContext(h.ctx).HoldsUnknown
	if declared && frozen == nil {
		frozen = h.outcome.LossProcessDrain()
	}
	confirmed = confirmed || h.lossProofConfirmed
	h.mu.Unlock()
	// A declared permit stays owned until the exact original positive outcome
	// is acknowledged. An unknown notification can never be upgraded by a later
	// sample, and retirement alone supplies neither census nor acknowledgement.
	if declared && !complete && (!confirmed || frozen == nil || frozen.State != "proven_drained") {
		return
	}
	h.releaseOnce.Do(func() {
		if frozen != nil {
			settlement = executor.WithProcessDrainEvidence(settlement, *frozen)
		}
		if h.release != nil {
			h.release()
		}
		executor.ObserveProcessSettlement(settlement, h.binding)
	})
}

func (h *LeaseHandle) confirmProcessLoss(d executor.DrainEvidence) {
	h.mu.Lock()
	if frozen := h.outcome.LossProcessDrain(); d.State != "proven_drained" || frozen == nil || !executor.SameDrainEvidence(frozen, &d) {
		h.mu.Unlock()
		return
	}
	h.lossProofConfirmed = true
	h.mu.Unlock()
	h.releasePermit()
}

// Retire releases a healthy or already-lost execution exactly once. It never
// fabricates a loss after accepted completion or performs workspace cleanup.
func (h *LeaseHandle) Retire() {
	h.mu.Lock()
	if h.delivery != nil {
		h.delivery.cancel()
		if h.runs != nil && (h.delivery.failedBeforeStop || (h.parent.Err() == nil && time.Now().Before(h.delivery.deadline))) {
			h.runs.discardDelivery(h.delivery.key)
		}
	}
	h.closeOrdinaryLocked()
	h.state = leaseRetired
	lost := h.outcome.LossError() != nil
	h.outcome.Retire()
	h.mu.Unlock()
	h.stopParent()
	h.cancel(context.Canceled)
	h.releasePermit()
	if lost {
		<-h.observed
	}
}

// LossError preserves captured loss even in a detached reporting context.
func (h *LeaseHandle) LossError() error {
	if h.parent.Err() != nil {
		h.localStop(context.Cause(h.parent))
	}
	return h.outcome.LossError()
}

// localStop arbitrates shutdown with explicit terminal readiness. Provider loss
// uses Lose directly, including provider loss with a cancelled reason.
func (h *LeaseHandle) localStop(cause error) {
	h.mu.Lock()
	deferStop := h.outcome.DeferLocalStop(cause, h.reportFactsLocked())
	h.mu.Unlock()
	if !deferStop {
		h.Lose(executor.LeaseLossCancelled, cause)
	}
}

type deliveryCapabilityKey struct{}
type preparedDelivery struct {
	handle               *LeaseHandle
	outcome              executor.PreparedOutcome
	deadline             time.Time
	ctx                  context.Context
	cancel               context.CancelFunc
	key                  string
	index                int
	confirmed            bool
	notificationErr      error
	failedBeforeStop     bool
	failed               bool
	notificationFallback *executor.TerminalPayload
	entryAttempted       bool
	progressAttempted    bool
	reportInFlight       bool
}

func (d *preparedDelivery) Context() context.Context { return d.ctx }
func (d *preparedDelivery) Bind(ctx context.Context) context.Context {
	ctx, cancel := context.WithDeadline(context.WithValue(ctx, deliveryCapabilityKey{}, d), d.deadline)
	bound, release := d.handle.boundCall(ctx)
	context.AfterFunc(bound, func() { release(); cancel() })
	return bound
}
func (d *preparedDelivery) Publish(err error) {
	if err != nil {
		d.handle.mu.Lock()
		if !d.failed {
			d.failed = true
			d.failedBeforeStop = d.handle.parent.Err() == nil && time.Now().Before(d.deadline)
		}
		d.handle.mu.Unlock()
	}
	if err != nil && d.handle.runs != nil {
		d.handle.runs.failDelivery(d.key, err)
	}
}
func (h *LeaseHandle) Prepare(ctx context.Context, outcome executor.PreparedOutcome, deadline time.Time) (executor.TerminalDelivery, error) {
	if !outcome.Binding.Equal(h.binding) || len(outcome.Reports) != 1 {
		return nil, errors.New("terminal outcome does not match captured acquisition")
	}
	outcome.Reports = append([]executor.TerminalPayload(nil), outcome.Reports...)
	specs := make([]json.RawMessage, len(outcome.Reports))
	for i := range outcome.Reports {
		specs[i], outcome.Reports[i].Event.TaskSpec = append(json.RawMessage(nil), outcome.Reports[i].Event.TaskSpec...), nil
	}
	data, err := json.Marshal(outcome)
	if err != nil {
		return nil, err
	}
	var frozen executor.PreparedOutcome
	if err := json.Unmarshal(data, &frozen); err != nil {
		return nil, err
	}
	for i := range frozen.Reports {
		frozen.Reports[i].Event.TaskSpec = specs[i]
		frozen.Reports[i].ProcessDrain = executor.CloneDrainEvidence(outcome.Reports[i].ProcessDrain)
	}
	first, scheduled := executor.TerminalPreparationDeadline(ctx)
	scheduled = scheduled && frozen.Reports[0].Kind == executor.TerminalReportComplete && frozen.Entry != nil && frozen.Progress != nil
	if !scheduled {
		deadline = minDeliveryDeadline(deadline, time.Now().Add(workerDrainBudget))
	}
	if bound, ok := ctx.Deadline(); ok {
		deadline = minDeliveryDeadline(deadline, bound)
	}
	if bound, ok := h.parent.Deadline(); ok {
		deadline = minDeliveryDeadline(deadline, bound)
	}
	h.mu.Lock()
	if h.parent.Err() != nil {
		h.mu.Unlock()
		h.localStop(context.Cause(h.parent))
		return nil, h.terminalAdmissionError()
	}
	if err := h.checkLocked(); err != nil {
		h.mu.Unlock()
		return nil, err
	}
	if scheduled {
		deadline = h.terminalAuthorityDeadlineLocked(deadline)
	} else if frozen.Reports[0].Result.ExecutionEvidence != nil && !h.authorityDeadline.IsZero() {
		deadline = minDeliveryDeadline(deadline, h.authorityDeadline)
	}
	d := &preparedDelivery{handle: h, outcome: frozen, deadline: deadline, key: h.binding.ExecutionID}
	bound, release := h.boundCall(ctx)
	reportCtx, cancel := context.WithDeadline(bound, deadline)
	d.cancel = func() { cancel(); release() }
	d.ctx = context.WithValue(reportCtx, deliveryCapabilityKey{}, d)
	h.delivery = d
	if h.state == leaseActive {
		close(h.renewalSettled)
	}
	h.closeOrdinaryLocked()
	h.state = leaseSettling
	h.settleDeadline = deadline
	done := h.attemptDone
	if h.runs != nil {
		h.runs.registerDelivery(d.key, h.binding.TaskID)
	}
	h.mu.Unlock()
	if scheduled {
		deadline = minDeliveryDeadline(deadline, first)
	}
	if err := h.joinTerminal(done, deadline); err != nil {
		d.Publish(err)
		d.cancel()
		return nil, err
	}
	return d, nil
}
func minDeliveryDeadline(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}
func (h *LeaseHandle) deliveryReport(ctx context.Context, payload executor.TerminalPayload) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	d := h.delivery
	if d == nil {
		return nil
	}
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || !binding.Equal(h.binding) || ctx.Value(deliveryCapabilityKey{}) != d || d.index >= len(d.outcome.Reports) || d.reportInFlight || (d.failed && d.notificationFallback == nil) {
		return errors.New("terminal delivery capability denied")
	}
	expected := d.outcome.Reports[d.index]
	if d.notificationFallback != nil {
		expected = *d.notificationFallback
	}
	if payload.ProcessDrain != nil && !executor.SameDrainEvidence(payload.ProcessDrain, expected.ProcessDrain) {
		return errors.New("process annotation differs from prepared outcome")
	}
	// Only guardedSource's legacy physical methods call this boundary. They
	// cannot carry neutral metadata. After capability validation, project that
	// metadata from the admitted report, preserving every supplied physical value.
	if expected.Diagnostic != nil {
		diagnostic := *expected.Diagnostic
		payload.Diagnostic = &diagnostic
	}
	if !bytes.Equal(expected.Event.TaskSpec, payload.Event.TaskSpec) {
		return errors.New("terminal task specification differs from prepared outcome")
	}
	expected.Event.TaskSpec, payload.Event.TaskSpec = nil, nil
	wanted, wantedErr := json.Marshal(expected)
	actual, actualErr := json.Marshal(payload)
	if wantedErr != nil || actualErr != nil || !bytes.Equal(wanted, actual) {
		return errors.New("terminal payload differs from prepared outcome")
	}
	return nil
}
func (h *LeaseHandle) finalNotification(ctx context.Context, entry *executor.TerminalEntry, progress *executor.TerminalProgress, call func(context.Context) error) error {
	h.mu.Lock()
	d := h.delivery
	if d == nil || ctx.Value(deliveryCapabilityKey{}) != d {
		h.mu.Unlock()
		return h.ordinary(ctx, call)
	}
	if h.outcome.LossError() != nil {
		loss := h.outcome.LossError()
		h.mu.Unlock()
		return loss
	}
	expected := d.outcome.Entry
	permitted := entry != nil && expected != nil && *entry == *expected
	binding, ok := executor.LeaseBindingFromContext(ctx)
	permitted = permitted && !d.entryAttempted && ok && binding.Equal(h.binding)
	if progress != nil {
		permitted = d.outcome.Progress != nil && *progress == *d.outcome.Progress && !d.progressAttempted && ok && binding.Equal(h.binding)
	}
	if permitted {
		if entry != nil {
			d.entryAttempted = true
		} else {
			d.progressAttempted = true
		}
	}
	h.mu.Unlock()
	if !permitted {
		return errors.New("final notification differs from prepared outcome")
	}
	callCtx, done := h.boundCall(ctx)
	defer done()
	if err := callCtx.Err(); err != nil {
		d.Publish(err)
		return err
	}
	err := call(callCtx)
	if err != nil {
		h.mu.Lock()
		d.notificationErr = err
		h.mu.Unlock()
	}
	h.observeRefusal(err)
	d.Publish(err)
	return err
}

func prepareWorkerTerminal(ctx context.Context, reports ...executor.TerminalPayload) (context.Context, error) {
	h, ok := ctx.Value(leaseHandleKey{}).(*LeaseHandle)
	if !ok {
		return ctx, nil
	}
	if len(reports) != 1 {
		return ctx, errors.New("checkpoint terminal preparation requires one report")
	}
	// The admission supplies the existing latch. RunFinalizer prepares the
	// same drain-bounded delivery and adds the frozen event capability; its
	// child report context is released by the existing delivery retirement.
	finalizer := executor.NewRunFinalizer(ctx, executor.RunFinalizerConfig{Admission: h})
	return finalizer.Prepare(ctx, executor.Finalization{Payload: reports[0]})
}
