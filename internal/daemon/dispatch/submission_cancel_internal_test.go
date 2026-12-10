package dispatch

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

type cancelledCleanupSessions struct{ ended []string }

func (s *cancelledCleanupSessions) BeginWorkSession(context.Context, WorkSessionBegin) (*WorkSessionRecord, error) {
	return &WorkSessionRecord{ID: "session-1"}, nil
}
func (s *cancelledCleanupSessions) EndWorkSession(_ context.Context, id, status string) error {
	s.ended = append(s.ended, id+":"+status)
	return nil
}

// Compensation owns durable cleanup acknowledgements. It must run on a
// detached cleanup context so a caller whose request context is already
// cancelled cannot abort the abandon effect it still owes.
func TestJournalCompensateSurvivesCancelledCaller(t *testing.T) {
	root := t.TempDir()
	store := admissionstore.New(filepath.Join(root, "daemon.db"))
	sessions := &cancelledCleanupSessions{}
	svc := NewService(Deps{ProjectRoot: root, AdmissionJournal: store, WorkSessionBeginner: sessions})
	record, created, err := store.Resolve(context.Background(), admissionstore.Candidate{
		Scope:         `["","local","/tmp/root"]`,
		Kind:          "enqueue",
		Key:           "cancelled-compensation",
		Digest:        strings.Repeat("a", 64),
		Placement:     "pool",
		FrozenRequest: []byte(`{}`),
		SessionRef:    "session-1",
	}, func() string { return "run-1" })
	if err != nil || !created {
		t.Fatalf("resolve created=%v err=%v", created, err)
	}
	if _, err := store.SealUnused(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Retired unfenced dispatch mutations: legacy uncertainty cannot authorize session cleanup.
	if err := svc.journalCompensate(ctx, record); !errors.Is(err, ErrOccurrenceNeedsRecovery) {
		t.Fatalf("journalCompensate = %v, want typed legacy recovery refusal", err)
	}
	// Exact reconciliation state machine: operator-only legacy records leave session ownership untouched.
	if len(sessions.ended) != 0 {
		t.Fatalf("legacy refusal changed session ownership: %v", sessions.ended)
	}
}
