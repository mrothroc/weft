package worker

import (
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

func TestAcceptedRenewalClockRegressionKeepsEvidenceStale(t *testing.T) {
	observer := newLeaseRenewalObserver()
	ref := executor.LeaseRef{Token: "clock-grant", Generation: "1"}
	now := time.Now().UTC()
	initial := LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}
	observer.recordAccepted(initial, 1)
	closeSink, err := observer.subscribe(ref, func(reply LeaseRenewal) error {
		if reply.ServerTime.Before(now) {
			return errors.New("physical anchor would regress")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeSink()
	waitRenewalRecordStatus(t, observer, ref, 1, false)
	regressed := initial
	regressed.ServerTime = now.Add(-time.Second)
	regressed.ExpiresAt = regressed.ServerTime.Add(time.Minute)
	observer.recordAccepted(regressed, 2)
	waitRenewalRecordStatus(t, observer, ref, 1, true)
	_, stale, accepted, persisted, anchor, state := observer.status(ref)
	if !stale || accepted != 2 || persisted != 1 || !anchor.Equal(now) || state != "failed" {
		t.Fatalf("accepted clock regression silently reported recorded: %v %d %d %v %s", stale, accepted, persisted, anchor, state)
	}
}
