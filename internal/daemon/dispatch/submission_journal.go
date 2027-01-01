package dispatch

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

var ErrAdmissionRejected = admissionstore.ErrRejected
var ErrOccurrenceNeedsRecovery = admissionstore.ErrRecovery

// Resolution selects the frozen local or provider settlement mode. Provider
// effects use fenced commands and actual authoritative receipt reads.
func (s *Service) journalEffect(ctx context.Context, r admissionstore.Record, kind string, _ func(context.Context) error) error {
	err := s.withOccurrenceEffectRetry(ctx, r, func() error {
		if err := s.checkAdmissionBinding(); err != nil {
			return err
		}
		state, err := s.journal().ReadSubmission(ctx, r)
		if err != nil {
			return err
		}
		if state.Provider == nil || kind != "resolve" {
			return ErrOccurrenceNeedsRecovery
		}
		if state.Provider.Settlement != nil {
			return s.journalProviderResolution(ctx, r, state)
		}
		return s.journalAtomicResolution(ctx, r)
	})
	if err == nil && s.deps.EventSubscriber != nil {
		var frozen redispatchAdmissionSnapshot
		if err := json.Unmarshal(r.FrozenRequest, &frozen); err != nil {
			return atomicSettlementError(err)
		}
		s.deps.EventSubscriber.Subscribe(frozen.Request.TaskID)
	}
	return err
}

// A retained pre-receipt record has no reservation ownership or fenced command
// authority. Only the existing operator recovery workflow may settle it.
func (*Service) journalCompensate(context.Context, admissionstore.Record) error {
	return ErrOccurrenceNeedsRecovery
}
func (*Service) journalFinalize(context.Context, admissionstore.Record) {}

func (s *Service) submitJournal(ctx context.Context, r admissionstore.Record, request EnqueueRequest, q TaskEnqueuer, storedTask, checkExistence bool) (SubmissionDisposition, EnqueueRequest, error) {
	if err := s.checkAdmissionBinding(); err != nil {
		return SubmissionUnknown, request, err
	}
	if err := ctx.Err(); err != nil {
		return s.expiredSubmission(ctx, r, request, err, q)
	}
	state, err := s.journal().ReadSubmission(ctx, r)
	if err != nil {
		return SubmissionUnknown, request, err
	}
	if state.RefusalDigest != "" {
		return SubmissionRejected, request, ErrAdmissionRejected
	}
	if state.Outcome == "accepted" {
		if len(state.Request) > 0 {
			err = json.Unmarshal(state.Request, &request)
		}
		return SubmissionAccepted, request, err
	}
	if state.Provider == nil {
		return SubmissionUnknown, request, ErrOccurrenceNeedsRecovery
	}
	return s.submitProvider(ctx, r, request, q, storedTask, checkExistence)
}
