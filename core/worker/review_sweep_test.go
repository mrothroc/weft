package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestReviewSweepRunAdmissionNoDoubleWrap(t *testing.T) {
	inner := &RunAdmissionError{Cause: errors.New("capture failed")}
	var w WorkerLoop
	got := w.refuseRunAdmission(context.Background(), nil, nil, inner)
	if got != error(inner) {
		t.Fatalf("cause was rewrapped: %v", got)
	}
	if n := strings.Count(got.Error(), "worker run admission refused:"); n != 1 {
		t.Fatalf("prefix appeared %d times: %q", n, got.Error())
	}
}

func TestReviewSweepRenewalObservationNilObserver(t *testing.T) {
	facts := snapshotAcceptedRenewalObservation(&renewalController{})
	if facts["record_state"] != "not_applicable" {
		t.Fatalf("record_state = %v", facts["record_state"])
	}
	if facts["record_status_known"] != false || facts["record_activity_stale"] != false {
		t.Fatalf("unexpected known/stale: %v", facts)
	}
}
