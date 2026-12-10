package dispatch

import (
	"context"
	"errors"
	"sync"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
)

// ErrAdmissionReplay refuses a second owner of a recorded admission.
var ErrAdmissionReplay = errors.New("recorded admission replay requires verified provider deduplication")

// ErrSessionAlreadyBound identifies a session owned by another admission.
var ErrSessionAlreadyBound = admissionstore.ErrSessionAlreadyBound

var errSubmissionAlreadyAttempted = errors.New("dispatch submission already attempted or finalized")

// sessionOwnership serializes submission and cleanup. A successful queue
// acceptance transfers the session to the worker; uncertain acceptance holds it
// for recovery. It owns no worker lease finalization.
type sessionOwnership struct {
	mu                                sync.Mutex
	submitted, transferred, finalized bool
	held                              bool
}

// beginSubmit holds the ownership lock until the submission outcome is known.
func (o *sessionOwnership) beginSubmit() error {
	o.mu.Lock()
	if o.submitted || o.finalized {
		o.mu.Unlock()
		return errSubmissionAlreadyAttempted
	}
	o.submitted = true
	return nil
}

// submitClassified holds uncertain sessions independently of queue transfer.
func (o *sessionOwnership) submitClassified(effect func() (SubmissionDisposition, error)) (SubmissionDisposition, error) {
	if err := o.beginSubmit(); err != nil {
		return SubmissionUnknown, err
	}
	disposition := SubmissionUnknown
	defer func() {
		o.held = disposition == SubmissionUnknown
		o.transferred = disposition == SubmissionAccepted
		o.mu.Unlock()
	}()
	var err error
	disposition, err = effect()
	return disposition, err
}

// PreparedEnqueue owns a prepared attempt until acceptance transfers it,
// uncertainty holds it, or FinalizeSession abandons a rejected/unused attempt.
// Callers should immediately defer FinalizeSession.
type PreparedEnqueue struct {
	preparationID      string
	preparation        *preparationBudget
	admission          admissionstore.Record
	service            *Service
	ownership          *sessionOwnership
	enqueuer           TaskEnqueuer
	request            EnqueueRequest
	outcome            EnqueueOutcome
	routingRoot, model string
	replay             bool
	storedTask         bool
	replacingRun       string
}

func (p *PreparedEnqueue) FinalizeSession(ctx context.Context) {
	if p.ownership.finalizeRecorded(ctx, p.service, p.admission, p.enqueuer) {
		p.preparation.release()
	}
}
func (p *PreparedEnqueue) Submit(ctx context.Context) (EnqueueOutcome, error) {
	disposition, err := p.ownership.submitClassified(func() (SubmissionDisposition, error) {
		ctx, cancel := p.preparation.submissionContext(ctx)
		defer cancel()
		defer p.preparation.release()
		result, request, e := p.service.submitJournal(ctx, p.admission, p.request, p.enqueuer, p.storedTask, p.replay)
		p.request = request
		p.outcome.DispatchedAt = request.Run.DispatchedAt
		return result, e
	})
	if errors.Is(err, errSubmissionAlreadyAttempted) {
		return EnqueueOutcome{}, err
	}
	p.outcome.SubmissionOutcome = disposition
	if err != nil {
		p.outcome.SubmissionError = err.Error()
		p.outcome.AdhocDiagnostic = DiagnoseAdmissionPolicy(err)
		if p.outcome.AdhocDiagnostic != nil && p.outcome.Details["submission_outcome"] == string(SubmissionNotSubmitted) {
			p.outcome.SubmissionOutcome = SubmissionNotSubmitted
		}
		p.outcome.Status, p.outcome.Hint = submissionErrorDetails(disposition, err, "enqueue_rejected")
		return p.outcome, err
	}
	if p.service.deps.EventSubscriber != nil {
		p.service.deps.EventSubscriber.Subscribe(p.request.TaskID)
	}
	return p.outcome, nil
}

// PreparedRedispatch defers lifecycle reopen until Submit. As with enqueue,
// callers defer finalization; uncertain sessions are held for inspection.
type PreparedRedispatch struct {
	preparationID string
	preparation   *preparationBudget
	admission     admissionstore.Record
	service       *Service
	ownership     *sessionOwnership
	enqueuer      TaskEnqueuer
	request       EnqueueRequest
	outcome       RedispatchOutcome
	esc           *escalation.Escalation
	replay        bool
	replace       *admissionstore.Record
}

func (p *PreparedRedispatch) FinalizeSession(ctx context.Context) {
	if p.ownership.finalizeRecorded(ctx, p.service, p.admission, p.enqueuer) {
		p.preparation.release()
	}
}
func (p *PreparedRedispatch) Submit(ctx context.Context) (RedispatchOutcome, error) {
	var finish context.CancelFunc
	defer func() {
		if finish != nil {
			finish()
			p.preparation.release()
		}
	}()
	disposition, err := p.ownership.submitClassified(func() (SubmissionDisposition, error) {
		ctx, finish = p.preparation.submissionContext(ctx)

		// The admission predates the replay, so recheck task existence and
		// require escalated status before an unacknowledged reopen.
		result, request, e := p.service.submitJournal(ctx, p.admission, p.request, p.enqueuer, true, p.replay)
		p.request = request
		p.outcome.DispatchedAt = request.Run.DispatchedAt
		return result, e
	})
	if errors.Is(err, errSubmissionAlreadyAttempted) {
		return RedispatchOutcome{}, err
	}
	p.outcome.SubmissionOutcome = disposition
	if err != nil {
		p.outcome.SubmissionError = err.Error()
		p.outcome.Status, p.outcome.Hint = submissionErrorDetails(disposition, err, "redispatch_rejected")
		return p.outcome, err
	}
	if err = p.service.journalEffect(ctx, p.admission, "resolve", nil); err != nil {
		p.outcome.ResolutionError = err.Error()
		p.outcome.Status, p.outcome.Hint = resolutionPendingDetails(disposition, err)
		return p.outcome, err
	}
	return p.outcome, nil
}

// resolutionPendingDetails describes an accepted redispatch whose escalation
// resolution did not settle. Only an uncertain effect names operator recovery;
// a precondition refusal names the remedy that lets the same key settle.
func resolutionPendingDetails(disposition SubmissionDisposition, err error) (string, string) {
	if errors.Is(err, ErrOccurrenceNeedsRecovery) {
		return submissionErrorDetails(disposition, err, "redispatched_resolution_pending")
	}
	var pre *ResolutionPreconditionError
	if errors.As(err, &pre) {
		return "redispatched_resolution_pending", "Submission accepted; escalation resolution not started. " + pre.ResolutionRemedy()
	}
	return "redispatched_resolution_pending", "Submission accepted; keep the same admission_key to reconcile resolution. Do not create another redispatch."
}

func submissionErrorDetails(disposition SubmissionDisposition, err error, rejected string) (string, string) {
	if errors.Is(err, ErrOccurrenceNeedsRecovery) {
		return "occurrence_needs_operator_recovery", "Keep the same admission_key and frozen run/session. Use weft dispatch-recovery inspect, begin and complete to reconcile the recorded lifecycle effect."
	}
	if disposition == SubmissionAccepted {
		return "submission_accepted_settlement_pending", "Submission accepted. Keep the same admission_key to reconcile journal settlement; do not start another run."
	}
	if disposition == SubmissionUnknown {
		return "submission_unknown", "Keep the same admission_key; resend requires the recorded provider dedup namespace. For lifecycle uncertainty use weft dispatch-recovery."
	}
	return rejected, ""
}

func (o *sessionOwnership) finalizeRecorded(ctx context.Context, s *Service, r admissionstore.Record, q TaskEnqueuer) (unused bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	unused = !o.submitted
	if o.finalized || o.transferred || o.submitted && o.held {
		return unused
	}
	o.finalized = true
	// Cancellation cannot turn a receipt-managed record into a legacy cleanup
	// path. Read its authority under the same bounded detached cleanup policy.
	cleanup, cancel := DetachedCleanupContext(ctx)
	defer cancel()
	state, err := s.journal().ReadSubmission(cleanup, r)
	if err == nil && state.Provider != nil {
		s.finalizeProvider(ctx, r, q)
	} else {
		s.journalFinalize(ctx, r)
	}
	return unused
}
