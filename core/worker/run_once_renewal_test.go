//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

type blockingRenewalSink struct {
	windowOpen func() bool
	inside     *atomic.Bool
	entered    chan struct{}
	release    chan struct{}
	inline     atomic.Bool
}

func (s *blockingRenewalSink) Deliver(_ context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	if s.inside.Load() || (s.windowOpen != nil && s.windowOpen()) {
		s.inline.Store(true)
	}
	select {
	case s.entered <- struct{}{}:
	default:
	}
	// Deliberately ignore cancellation until released: a diagnostic writer
	// cannot back-pressure acknowledgment even when it is uncooperative.
	<-s.release
	return executor.EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "local-observation-only"}, nil
}
func TestRunOnceRenewalSinkOutsideAckWindow(t *testing.T) {
	lease := executor.TaskLease{Run: fixtureRun("renewal-bearer", "epoch"), LeaseToken: "renewal-bearer", LeaseGeneration: "epoch"}
	_, h, err := captureRunExecution(t.Context(), &lease, nil, nil, false, func(context.Context, executor.LeaseLoss) {})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Retire()
	authority := &ackWindowRenewer{}
	pump := newRenewalEventPump(h, 500*time.Millisecond)
	defer pump.Close()
	sink := &blockingRenewalSink{inside: &authority.inside, entered: make(chan struct{}, 1), release: make(chan struct{})}
	sink.windowOpen = func() bool {
		authority.mu.Lock()
		defer authority.mu.Unlock()
		return authority.rpc != nil && authority.rpc.Err() == nil
	}
	defer close(sink.release)
	session, err := executor.NewRunEventSession(h.binding, sink, 1)
	if err != nil {
		t.Fatal(err)
	}
	h.ctx = executor.WithRunEventSession(h.ctx, session)
	pump.bind(h.Context(), session)
	bootstrap := make(chan error, 1)
	go func() { bootstrap <- startRunLeaseRenewal(h, authority, 5*time.Second, 500*time.Millisecond, pump) }()
	select {
	case err := <-bootstrap:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("blocked sink delayed bootstrap acknowledgment")
	}

	select {
	case <-sink.entered:
	case <-time.After(time.Second):
		t.Fatal("renewal observation never reached independent sink")
	}
	done := make(chan error, 1)
	go func() { done <- signalRunLeaseRenewal(h, pump) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("blocked sink delayed renewal acknowledgment")
	}
	if authority.calls.Load() != 2 || sink.inline.Load() || h.LossError() != nil {
		t.Fatal("sink entered acknowledgment window or revoked live grant")
	}
}

// TestRunOnceLegacyRenewalRecordOrdering was replaced by
// TestWorkspaceRenewalEvidenceAfterAcceptancePersistsLatest.
func TestRunOnceAcceptedRenewalObservation(t *testing.T) {
	h, _ := newIsolationGrant(t, time.Second, false)
	raw, err := json.Marshal(snapshotAcceptedRenewalObservation(h.renewal))
	if err != nil || len(raw) == 0 {
		t.Fatal("accepted observation missing")
	}
}
