package dispatch

import (
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
)

func TestSubmissionErrorWithoutCause(t *testing.T) {
	for _, disposition := range []SubmissionDisposition{SubmissionAccepted, SubmissionRejected, SubmissionUnknown} {
		t.Run(string(disposition), func(t *testing.T) {
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Errorf("Error panicked: %v", recovered)
				}
			}()
			err := &SubmissionError{Disposition: disposition}
			if got, want := err.Error(), "submission "+string(disposition); got != want {
				t.Errorf("Error=%q want %q", got, want)
			}
		})
	}
}

func TestReplayRedispatchRejectsNilEscalation(t *testing.T) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.Errorf("replay panicked: %v", recovered)
		}
	}()
	frozen, err := json.Marshal(redispatchAdmissionSnapshot{Request: EnqueueRequest{TaskID: "task"}, Esc: &escalation.Escalation{ID: "pause", TaskID: "task"}})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := (&Service{}).replayRedispatch(t.Context(), admissionstore.Record{FrozenRequest: frozen}, nil, nil)
	if prepared != nil || !errors.Is(err, admissionstore.ErrConflict) {
		t.Fatalf("prepared=%v error=%v want occurrence conflict", prepared, err)
	}
}
