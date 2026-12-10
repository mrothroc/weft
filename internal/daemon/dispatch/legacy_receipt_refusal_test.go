package dispatch

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func TestRetainedLegacySubmissionRefusesBeforeProviderEffect(t *testing.T) {
	journal := admissionstore.New(filepath.Join(t.TempDir(), "daemon.db"))
	request := EnqueueRequest{TaskID: "task", RequiredEngine: "engine", Contract: daemonproto.EnqueueContract{ExecutionTimeout: "30m"}}
	raw, err := json.Marshal(enqueueAdmissionSnapshot{Request: request})
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "scope", Kind: "enqueue", Key: "key", Digest: "input", FrozenRequest: raw, SessionRef: "legacy-session"}, func() string { return "legacy-run" })
	if err != nil {
		t.Fatal(err)
	}
	q := new(admissionQueue)
	service := NewService(Deps{AdmissionJournal: journal, Enqueuer: q})
	request.Run, request.AdmissionKey = r.Run, r.ProviderAdmissionKey
	outcome, _, err := service.submitJournal(t.Context(), r, request, q, true, false)
	if !errors.Is(err, ErrOccurrenceNeedsRecovery) || outcome != SubmissionUnknown || len(q.requests) != 0 {
		t.Fatalf("legacy authority guessed: outcome=%s calls=%d err=%v", outcome, len(q.requests), err)
	}
}
