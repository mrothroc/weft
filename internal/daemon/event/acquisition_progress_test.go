package event

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	coreexec "wefthq.dev/weft/core/executor"

	"wefthq.dev/weft/internal/daemon/queuecontract"
	"wefthq.dev/weft/internal/daemon/session"
	"wefthq.dev/weft/internal/executor"
)

func progressCapture() queuecontract.WorkLease {
	return queuecontract.WorkLease{AcquisitionID: "A", Generation: "1", ProviderNamespace: "provider", RepoRoot: "/project", LeaseToken: "private-fixture-authority", Item: queuecontract.WorkItem{Key: "task"}}
}

type acquisitionProgressSink struct {
	mockTaskUpdater
	t   *testing.T
	ack func()
}

func (s *acquisitionProgressSink) LogProgress(ctx context.Context, task string, n int, notes string) error {
	s.t.Helper()
	w, ok := queuecontract.AcquisitionFromContext(ctx)
	if !ok || w.AcquisitionID != "A" || w.Item.Key != task || queuecontract.EffectIDFromContext(ctx) == "" {
		s.t.Error("buffered progress lost its frozen acquisition/effect identity")
	}
	if err := s.mockTaskUpdater.LogProgress(ctx, task, n, notes); err != nil {
		return err
	}
	if s.ack != nil {
		s.ack()
	}
	return nil
}

type acquisitionProgressTracker struct {
	mockSessionTracker
	actual       *session.Tracker
	beforeUpdate func()
}

func (s *acquisitionProgressTracker) UpdateAcquisitionProgress(_ context.Context, task, acq, sid string, n int, notes string) error {
	if s.beforeUpdate != nil {
		s.beforeUpdate()
	}
	s.actual.UpdateAcquisitionProgress(task, acq, sid, n, notes)
	return nil
}
func (s *acquisitionProgressTracker) EndAcquisitionSession(_ context.Context, task, acq, sid string) error {
	s.actual.EndAcquisitionSession(task, acq, sid)
	return nil
}

func TestSchedulerFencing_BufferedConsumption(t *testing.T) {
	for _, scenario := range []string{"lost_before_consumption", "valid", "lost_after_ack", "replacement_after_ack"} {
		t.Run(scenario, func(t *testing.T) {
			tracker := &acquisitionProgressTracker{actual: session.NewTracker()}
			tracker.actual.StartSessionWithAcquisition("task", "engine", "session-A", "A")
			var live atomic.Bool
			live.Store(true)
			sink := &acquisitionProgressSink{t: t}
			ctx := queuecontract.WithAcquisition(t.Context(), progressCapture())
			envelope, err := BindProgress(ctx, executor.ProgressEvent{TaskID: "task", Percentage: 57, Message: "frozen progress"}, "session-A", live.Load)
			if err != nil {
				t.Fatal(err)
			}
			buffer := make(chan executor.Event, 1)
			buffer <- envelope
			close(buffer)
			before := tracker.actual.GetSession("task")
			switch scenario {
			case "lost_before_consumption":
				live.Store(false)
			case "lost_after_ack":
				sink.ack = func() { live.Store(false) }
			case "replacement_after_ack":
				tracker.beforeUpdate = func() { tracker.actual.StartSessionWithAcquisition("task", "replacement", "session-A", "B") }
			}
			// A consumer's newer context must never retag the frozen producer event.
			replacement := progressCapture()
			replacement.AcquisitionID = "B"
			replacement.Generation = "2"
			consumer := queuecontract.WithAcquisition(t.Context(), replacement)
			consumer = queuecontract.WithEffectID(consumer, queuecontract.EffectIDFromContext(envelope.(acquisitionProgress).ctx))
			NewProcessor(sink, tracker, nil).Process(consumer, buffer)
			calls := sink.getCalls()
			after := tracker.actual.GetSession("task")
			if scenario == "lost_before_consumption" {
				if len(calls) != 0 {
					t.Fatal("buffered progress called provider after local loss")
				}
			} else if len(calls) != 1 {
				t.Fatal("valid progress consumption did not reach provider exactly once")
			}
			if scenario == "valid" {
				if after.Percentage != 57 || after.Notes != "frozen progress" {
					t.Fatal("acknowledged progress did not update its own tracker")
				}
			} else if scenario == "replacement_after_ack" {
				if after.AcquisitionID != "B" || after.Percentage != 0 || after.Notes != "" {
					t.Fatal("A's acknowledged progress changed B's tracker")
				}
			} else if *before != *after {
				t.Fatal("lost acquisition changed tracker after loss")
			}
		})
	}
}

func TestSchedulerFencing_RejectsProgressRetag(t *testing.T) {
	ctx := queuecontract.WithAcquisition(t.Context(), progressCapture())
	if _, err := BindProgress(ctx, executor.ProgressEvent{TaskID: "foreign"}, "session-A", func() bool { return true }); err == nil {
		t.Fatal("engine task label selected a foreign acquisition")
	}
	if _, err := BindProgress(t.Context(), executor.ProgressEvent{TaskID: "task"}, "session-A", func() bool { return true }); err == nil {
		t.Fatal("unbound raw progress obtained a trusted envelope")
	}
}

type acquisitionTerminalSink struct {
	mockTaskUpdater
	t       *testing.T
	effect  string
	refusal error
}

func (s *acquisitionTerminalSink) CompleteTask(ctx context.Context, task, summary string) error {
	w, ok := queuecontract.AcquisitionFromContext(ctx)
	if !ok || w.AcquisitionID != "A" {
		s.t.Error("terminal finalizer retagged A with a different acquisition")
	}
	s.effect = queuecontract.EffectIDFromContext(ctx)
	if s.effect == "" {
		s.t.Error("terminal effect identity was not frozen")
	}
	if err := s.mockTaskUpdater.CompleteTask(ctx, task, summary); err != nil {
		return err
	}
	return s.refusal
}
func TestSchedulerFencing_AttemptPreservesCapture(t *testing.T) {
	sink := &acquisitionTerminalSink{t: t}
	p := NewProcessor(sink, &mockSessionTracker{}, nil)
	a := progressCapture()
	attempt := p.NewAttempt(queuecontract.WithAcquisition(t.Context(), a), a.Item.Key)
	b := a
	b.AcquisitionID = "B"
	b.Generation = "2"
	b.LeaseToken = "replacement-private-authority"
	if err := attempt.Prepare(queuecontract.WithAcquisition(t.Context(), b), executor.CompleteEvent{TaskID: a.Item.Key}); err != nil {
		t.Fatal(err)
	}
	processEvents(p, AttemptEvent{Attempt: attempt})
	out := <-attempt.Result()
	if !out.Receipt.Confirmed || len(sink.getCalls()) != 1 {
		t.Fatalf("valid captured terminal not confirmed: %v", out.Err)
	}
}

func TestSchedulerFencing_TrackerCleanupExactAcquisition(t *testing.T) {
	for _, replacement := range []struct{ acq, sid string }{{"B", "session-A"}, {"A", "session-B"}} {
		tracker := session.NewTracker()
		tracker.StartSessionWithAcquisition("task", "replacement", replacement.sid, replacement.acq)
		if tracker.UpdateAcquisitionProgress("task", "A", "session-A", 80, "old") || tracker.EndAcquisitionSession("task", "A", "session-A") {
			t.Fatal("old acquisition/session affected replacement")
		}
		if tracker.GetSession("task") == nil {
			t.Fatal("stale cleanup removed successor")
		}
		if !tracker.UpdateAcquisitionProgress("task", replacement.acq, replacement.sid, 80, "valid") || !tracker.EndAcquisitionSession("task", replacement.acq, replacement.sid) {
			t.Fatal("valid acquisition/session control refused")
		}
	}
}

func TestSchedulerFencing_FinalizerDoesNotFallbackAfterLoss(t *testing.T) {
	w := progressCapture()
	sink := &acquisitionTerminalSink{t: t, refusal: &coreexec.LeaseLostError{Loss: coreexec.LeaseLoss{ExecutionID: w.AcquisitionID, TaskID: w.Item.Key, Lease: coreexec.LeaseRef{Token: w.LeaseToken, Generation: w.Generation}, Reason: coreexec.LeaseLossOwnerMismatch}}}
	p := NewProcessor(sink, &mockSessionTracker{}, nil)
	ctx := queuecontract.WithAcquisition(t.Context(), w)
	attempt := p.NewAttempt(ctx, w.Item.Key)
	if e := attempt.Prepare(ctx, executor.CompleteEvent{TaskID: w.Item.Key}); e != nil {
		t.Fatal(e)
	}
	processEvents(p, AttemptEvent{Attempt: attempt})
	out := <-attempt.Result()
	if out.Receipt.Confirmed || !errors.Is(out.Err, coreexec.ErrLeaseLost) || len(sink.getCalls()) != 1 {
		t.Fatal("typed lease loss produced fallback reports or a confirmed receipt", len(sink.getCalls()), out.Err)
	}
}
