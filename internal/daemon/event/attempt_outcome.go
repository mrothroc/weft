package event

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"log/slog"
	"sync"
	"time"
	"wefthq.dev/weft/internal/daemon/queuecontract"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
)

type AttemptEnd string

const (
	AttemptResolved  AttemptEnd = "resolved"
	AttemptRejected  AttemptEnd = "reporting_rejected"
	AttemptUnknown   AttemptEnd = "delivery_unknown"
	AttemptTimeout   AttemptEnd = "execution_timeout"
	AttemptCancelled AttemptEnd = "cancelled"
	AttemptMissing   AttemptEnd = "missing_terminal"
	AttemptRecovery  AttemptEnd = "recovery"
)

// AttemptOutcome carries reporting evidence, never permission to report again.
type AttemptOutcome struct {
	End     AttemptEnd
	Receipt coreexec.TerminalReceipt
	Err     error
}

func OutcomeFromReceipt(receipt coreexec.TerminalReceipt, err error) AttemptOutcome {
	out := AttemptOutcome{Receipt: receipt, Err: err, End: AttemptUnknown}
	if receipt.Confirmed {
		out.End = AttemptResolved
		return out
	}
	var report *coreexec.TerminalReportError
	var recovery *coreexec.GateEvaluationRecoveryError
	var lost *coreexec.LeaseLostError
	var workspace *coreexec.WorkspaceResultRecoveryError
	_, rejected := coreexec.TerminalReportRejection(err)
	switch {
	case errors.As(err, &report):
	case rejected:
		out.End = AttemptRejected
	case errors.As(err, &recovery), errors.As(err, &lost), errors.As(err, &workspace):
		out.End = AttemptRecovery
	case coreexec.TerminalReportWasUnsubmitted(err):
		out.End = AttemptRejected
	case coreexec.ProcessObservationFailure(err) != nil:
		out.End = AttemptRecovery
	case !receipt.Attempted && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		if receipt.Kind == "" {
			out.End = AttemptCancelled
		} else {
			out.End = AttemptRejected
		}
	}
	return out
}

// AttemptAdmission serializes readiness against abandonment of an acquisition.
// It grants only the existing finalizer's bounded, frozen reporting drain.
type AttemptAdmission struct {
	mu               sync.Mutex
	sealed, prepared bool
}

func (a *AttemptAdmission) Seal() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sealed = true
	return a.prepared
}
func (a *AttemptAdmission) Prepare(ctx context.Context, _ coreexec.PreparedOutcome, _ time.Time) (coreexec.TerminalDelivery, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sealed {
		return nil, context.Canceled
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	a.prepared = true
	return attemptDelivery{context.WithoutCancel(ctx)}, nil
}

type attemptDelivery struct{ ctx context.Context }

func (d attemptDelivery) Context() context.Context                 { return d.ctx }
func (d attemptDelivery) Bind(ctx context.Context) context.Context { return ctx }
func (d attemptDelivery) Publish(error)                            {}

// Attempt is private to one acquisition, not keyed by a reusable task identity.
type Attempt struct {
	capture     context.Context
	finalizer   *coreexec.RunFinalizer
	request     coreexec.Finalization
	original    executor.Event
	result      chan AttemptOutcome
	publish     sync.Once
	bookkeeping sync.Once
}

func (p *Processor) NewAttempt(ctx context.Context, task string) *Attempt {
	a := &Attempt{result: make(chan AttemptOutcome, 1)}
	ctx = queuecontract.WithEffectID(ctx, uuid.NewString())
	a.capture = ctx
	a.finalizer = coreexec.NewRunFinalizer(ctx, coreexec.RunFinalizerConfig{Lease: coreexec.TaskLease{TaskID: task, LeaseToken: task}, Source: attemptSource{p: p, capture: ctx}})
	return a
}
func (a *Attempt) Result() <-chan AttemptOutcome { return a.result }
func (a *Attempt) Snapshot() AttemptOutcome {
	r := a.finalizer.Receipt()
	return OutcomeFromReceipt(r, r.Err)
}
func (a *Attempt) Prepare(ctx context.Context, evt executor.Event) error {
	a.original = evt
	switch e := evt.(type) {
	case executor.CompleteEvent:
		a.request.Payload = coreexec.TerminalPayload{Kind: coreexec.TerminalReportComplete, Result: coreexec.RunResult{Output: formatEvidenceSummary(e.Evidence)}}
	case executor.FailedEvent:
		if e.SuppressFailureReport {
			return errors.New("terminal event suppresses reporting without a receipt")
		}
		a.request.AcceptedResult = &coreexec.HandledRunError{Reason: e.Reason}
		a.request.Payload = coreexec.TerminalPayload{Kind: coreexec.TerminalReportFail, Reason: fmt.Sprintf("%s (attempt %d)", e.Reason, e.AttemptCount)}
	case executor.EscalateEvent:
		a.request.AcceptedResult = &coreexec.HandledRunError{Reason: e.Question}
		a.request.Payload = coreexec.TerminalPayload{Kind: coreexec.TerminalReportEscalate, Event: coreexec.EscalationEvent{TaskID: e.TaskID, Question: e.Question, Options: e.Options, Metadata: e.Metadata}}
	default:
		return errors.New("not a terminal event")
	}
	_, err := a.finalizer.Prepare(ctx, a.request)
	return err
}

type AttemptEvent struct{ Attempt *Attempt }

func (AttemptEvent) Type() string { return "daemon_attempt_terminal" }
func (p *Processor) deliverAttempt(ctx context.Context, a *Attempt) {
	err := a.finalizer.Finalize(ctx, a.request)
	a.publish.Do(func() { a.result <- OutcomeFromReceipt(a.finalizer.Receipt(), err) })
	// Bookkeeping does not delay publication of a confirmed lifecycle write.
	a.bookkeeping.Do(func() {
		switch e := a.original.(type) {
		case executor.CompleteEvent:
			p.finishTerminal(a.capture, e.TaskID, e.Usage)
		case executor.FailedEvent:
			p.finishTerminal(a.capture, e.TaskID, e.Usage)
		case executor.EscalateEvent:
			if a.finalizer.Receipt().Confirmed {
				p.notifyEscalation(ctx, e)
			}
		}
	})
}
func (p *Processor) finishTerminal(ctx context.Context, task string, usage *executor.TokenUsage) {
	var endErr error
	if w, ok := queuecontract.AcquisitionFromContext(ctx); ok {
		if tracker, ok := p.sessions.(AcquisitionSessionTracker); ok {
			endErr = tracker.EndAcquisitionSession(ctx, task, w.AcquisitionID, queuecontract.SessionIDFromContext(ctx))
		}
	} else {
		endErr = p.sessions.EndSession(ctx, task)
	}
	if endErr != nil {
		slog.Error("failed to end session", "task_id", task, "error", endErr)
	}
	if p.costs != nil && usage != nil {
		if err := p.costs.RecordUsage(ctx, task, "", usage); err != nil {
			slog.Error("failed to record cost", "task_id", task, "error", err)
		}
	}
}

type attemptSource struct {
	p       *Processor
	capture context.Context
}

func (s attemptSource) bound(ctx context.Context) context.Context {
	if w, ok := queuecontract.AcquisitionFromContext(s.capture); ok {
		ctx = queuecontract.WithAcquisition(ctx, w)
	}
	return queuecontract.WithEffectID(ctx, queuecontract.EffectIDFromContext(s.capture))
}

func (attemptSource) LeaseTask(context.Context) (*coreexec.TaskLease, error) {
	return nil, errors.New("event source does not poll")
}
func (attemptSource) AckTask(context.Context, string) error { return nil }
func (s attemptSource) Progress(ctx context.Context, task string, n int, msg string) error {
	return s.p.tasks.LogProgress(s.bound(ctx), task, n, msg)
}
func (s attemptSource) Complete(ctx context.Context, task string, r coreexec.RunResult) error {
	return s.p.tasks.CompleteTask(s.bound(ctx), task, r.Output)
}
func (s attemptSource) Fail(ctx context.Context, task, reason string) error {
	return s.p.tasks.FailTask(s.bound(ctx), task, reason)
}
func (s attemptSource) Escalate(ctx context.Context, task string, e coreexec.EscalationEvent) error {
	ctx = s.bound(ctx)
	if sink, ok := s.p.tasks.(interface {
		EscalateTask(context.Context, string, coreexec.EscalationEvent) error
	}); ok {
		return sink.EscalateTask(ctx, task, e)
	}
	if _, ok := queuecontract.AcquisitionFromContext(ctx); ok {
		return errors.New("atomic acquisition escalation unavailable")
	}
	pauseErr := s.p.tasks.PauseTask(ctx, task)
	createErr := s.p.escalation.CreateEscalation(ctx, task, e.Question, e.Options, "", e.Metadata, "", e.Metadata[MetadataKeyWorktreePath])
	return errors.Join(pauseErr, createErr)
}
