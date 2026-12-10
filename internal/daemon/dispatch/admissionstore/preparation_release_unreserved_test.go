package admissionstore

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// An intent whose reserve never recorded a session holds nothing to release
// yet. That is a typed fact for recovery, never an admission conflict.
func TestPreparationReleaseOfUnreservedIntentIsTyped(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	request := prepRequest(t, "unreserved")
	var p daemonproto.WorkSessionReserveParams
	if err := json.Unmarshal(request, &p); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), request, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, phase, err := s.PreparationRelease(t.Context(), p.PreparationID)
	if phase != "intent" || !errors.Is(err, ErrPreparationUnreserved) || errors.Is(err, ErrConflict) {
		t.Fatalf("release of an unreserved intent: phase=%q err=%v; want intent and ErrPreparationUnreserved", phase, err)
	}
}
