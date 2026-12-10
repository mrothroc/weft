package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

type preparationLedger interface {
	PrepareSession(context.Context, string, string, string, string, json.RawMessage, time.Time) error
	RecordReservation(context.Context, string, json.RawMessage, time.Time) error
	RequestPreparationRelease(context.Context, string, time.Time) error
	RecordPreparationRelease(context.Context, string, json.RawMessage, time.Time) error
	PublishPreparation(context.Context, Candidate, string, string, func() string) (Record, bool, error)
}

func preparationPort(t *testing.T, s *Store) preparationLedger {
	t.Helper()
	p, ok := any(s).(preparationLedger)
	if !ok {
		t.Fatal("missing durable host preparation ledger")
	}
	return p
}

func prepRequest(t *testing.T, id string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: id, ExpectedProviderNamespace: "provider-ns", Begin: daemonproto.DispatchSessionBegin{TaskID: "task", RepoRoot: t.TempDir(), AgentID: "daemon:mcp", ExecutionSource: "enqueue", Metadata: map[string]string{}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func prepGrant(t *testing.T, id string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(daemonproto.WorkSessionReserveResult{Version: 1, PreparationID: id, ProviderNamespace: "provider-ns", SessionID: "reserved-session", OwnershipToken: "private-owner-canary", State: "reserved"})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func prepValue(t *testing.T, s *Store, id, column string) string {
	t.Helper()
	db, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var result string
	// Columns are fixed literals owned by these tests, never external input.
	if err = db.QueryRow("SELECT "+column+" FROM dispatch_preparations WHERE preparation_id=?", id).Scan(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestProviderPreparationIntentSurvivesRestartBeforeGrant(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	p := preparationPort(t, s)
	raw := prepRequest(t, "prep-before-send")
	if err := p.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), raw, time.Now()); err != nil {
		t.Fatal(err)
	}
	if phase := prepValue(t, s, "prep-before-send", "phase"); phase != "intent" {
		t.Fatal("intent not durable before grant")
	}
	if token := prepValue(t, s, "prep-before-send", "ownership_token"); token != "" {
		t.Fatal("host invented reservation authority")
	}
	if err := preparationPort(t, New(s.path)).PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), raw, time.Now()); err != nil {
		t.Fatal("exact intent replay failed", err)
	}
	if err := p.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("changed")), raw, time.Now()); !errors.Is(err, ErrConflict) {
		t.Fatal("changed input intent admitted", err)
	}
	changed := prepRequest(t, "other-prep")
	if err := p.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), changed, time.Now()); err == nil {
		t.Fatal("second unfinished intent admitted")
	}
}

func TestProviderPreparationGrantAndConditionalRelease(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	p := preparationPort(t, s)
	id := "prep-release"
	raw := prepRequest(t, id)
	if err := p.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), raw, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := p.RequestPreparationRelease(t.Context(), id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := p.RecordReservation(t.Context(), id, prepGrant(t, id), time.Now()); err != nil {
		t.Fatal(err)
	}
	if prepValue(t, s, id, "phase") != "release_pending" {
		t.Fatal("lost-grant replay erased cleanup intent")
	}
	bad := daemonproto.WorkSessionReleaseResult{Version: 1, PreparationID: id, SessionID: "foreign-session", ProviderNamespace: "provider-ns", State: "released"}
	b, err := json.Marshal(bad)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.RecordPreparationRelease(t.Context(), id, b, time.Now()); err == nil {
		t.Fatal("foreign release acknowledgement accepted")
	}
	bad.SessionID = "reserved-session"
	b, err = json.Marshal(bad)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.RecordPreparationRelease(t.Context(), id, b, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = preparationPort(t, New(s.path)).RecordPreparationRelease(t.Context(), id, b, time.Now()); err != nil {
		t.Fatal("release replay failed", err)
	}
	if err = p.RecordReservation(t.Context(), id, prepGrant(t, id), time.Now()); err != nil {
		t.Fatal("historical grant identity lost", err)
	}
	if prepValue(t, s, id, "phase") != "released" {
		t.Fatal("delayed grant resurrected released preparation")
	}
}

func TestProviderPreparationPublicationIsAtomicAndCannotRelease(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	p := preparationPort(t, s)
	id := "prep-publish"
	if err := p.PrepareSession(t.Context(), "owner/queue", "enqueue", "producer-key", digest([]byte("prepared-input")), prepRequest(t, id), time.Now()); err != nil {
		t.Fatal(err)
	}
	c := candidate()
	c.Digest = digest([]byte("prepared-input"))
	c.SessionRef = "reserved-session"
	if _, _, err := p.PublishPreparation(t.Context(), c, id, "", func() string { return "run" }); err == nil {
		t.Fatal("ungranted intent published")
	}
	if _, err := s.Lookup(t.Context(), c.Scope, c.Kind, c.Key, c.Digest); !errors.Is(err, ErrNotFound) {
		t.Fatal("failed publication leaked admission", err)
	}
	if err := p.RecordReservation(t.Context(), id, prepGrant(t, id), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.PublishPreparation(t.Context(), c, id, "", func() string { return "" }); err == nil {
		t.Fatal("invalid run admitted")
	}
	if prepValue(t, s, id, "phase") != "reserved" {
		t.Fatal("failed mint published preparation")
	}
	r, created, err := p.PublishPreparation(t.Context(), c, id, "", func() string { return "run" })
	if err != nil || !created {
		t.Fatal("publication failed", err)
	}
	if prepValue(t, s, id, "phase") != "published" || prepValue(t, s, id, "bound_run_id") != r.Run.RunID {
		t.Fatal("run and preparation not co-published")
	}
	if _, created, err = p.PublishPreparation(t.Context(), c, id, "", func() string { t.Error("exact replay minted"); return "other" }); err != nil || created {
		t.Fatal("publication replay failed", err)
	}
	if err = p.RequestPreparationRelease(t.Context(), id, time.Now()); err == nil {
		t.Fatal("published preparation granted preliminary release")
	}
	// The attachment must not accidentally permit the legacy effect path.
	if _, _, err = s.GrantEffect(t.Context(), r, 0, "abandon", json.RawMessage(`{}`)); err == nil {
		t.Fatal("legacy effect bypassed provider epoch")
	}
}

func TestProviderPreparationConcurrentSameOccurrenceHasOneIntent(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	preparationPort(t, s)
	requests := []json.RawMessage{prepRequest(t, "prep-a"), prepRequest(t, "prep-b")}
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, raw := range requests {
		wg.Add(1)
		go func(raw json.RawMessage) {
			defer wg.Done()
			<-start
			results <- preparationPort(t, New(s.path)).PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), raw, time.Now())
		}(raw)
	}
	close(start)
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("concurrent unfinished intent winners=%d", wins)
	}
}

func TestProviderPreparationRejectsMalformedOriginalBeforeOpening(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "missing", "daemon.db"))
	p := preparationPort(t, s)
	raw := json.RawMessage(`{"version":1,"version":1}`)
	if err := p.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), raw, time.Now()); err == nil {
		t.Fatal("malformed original admitted")
	}
	if _, err := s.open(t.Context(), false); !errors.Is(err, ErrNotFound) {
		t.Fatal("malformed original opened store", err)
	}
}

// Keep SQL failures observable when the preparation and admission share a writer.
func TestProviderPreparationPublicationRollbackOnAttachmentFailure(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	p := preparationPort(t, s)
	id := "prep-rollback"
	if err := p.PrepareSession(t.Context(), "owner/queue", "enqueue", "producer-key", digest([]byte("prepared-input")), prepRequest(t, id), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := p.RecordReservation(t.Context(), id, prepGrant(t, id), time.Now()); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", s.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TRIGGER reject_publication BEFORE UPDATE OF phase ON dispatch_preparations WHEN NEW.phase='published' BEGIN SELECT RAISE(ABORT,'injected attachment failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	c := candidate()
	c.Digest = digest([]byte("prepared-input"))
	c.SessionRef = "reserved-session"
	if _, _, err = p.PublishPreparation(t.Context(), c, id, "", func() string { return "run" }); err == nil {
		t.Fatal("attachment failure ignored")
	}
	if _, err = s.Lookup(t.Context(), c.Scope, c.Kind, c.Key, c.Digest); !errors.Is(err, ErrNotFound) {
		t.Fatal("partial admission survived", err)
	}
	if prepValue(t, s, id, "phase") != "reserved" {
		t.Fatal("partial attachment survived")
	}
}

func TestProviderPreparationReservationReplayUnions(t *testing.T) {
	s, r := publishedPreparation(t)
	p := preparationPort(t, s)
	for _, state := range []string{"bound", "transferred", "abandoned"} {
		result := daemonproto.WorkSessionReserveResult{Version: 1, PreparationID: "epoch-prep", ProviderNamespace: "provider-ns", SessionID: r.SessionRef, OwnershipToken: "private-owner-canary", State: state, RunID: &r.Run.RunID}
		if state == "abandoned" {
			effect := "abandon-effect"
			result.AbandonEffectID = &effect
		}
		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if err = p.RecordReservation(t.Context(), result.PreparationID, raw, time.Now()); err != nil {
			t.Fatal("published terminal reservation replay refused", state, err)
		}
		if prepValue(t, s, result.PreparationID, "phase") != "published" {
			t.Fatal("terminal replay became preliminary cleanup")
		}
		wrong := "foreign-run"
		result.RunID = &wrong
		raw, err = json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if err = p.RecordReservation(t.Context(), result.PreparationID, raw, time.Now()); err == nil {
			t.Fatal("wrong terminal run admitted")
		}
	}
	other := New(filepath.Join(t.TempDir(), "daemon.db"))
	p = preparationPort(t, other)
	if err := p.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), prepRequest(t, "lost-release"), time.Now()); err != nil {
		t.Fatal(err)
	}
	result := daemonproto.WorkSessionReserveResult{Version: 1, PreparationID: "lost-release", ProviderNamespace: "provider-ns", SessionID: "reserved-session", OwnershipToken: "private-owner-canary", State: "released"}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.RecordReservation(t.Context(), result.PreparationID, raw, time.Now()); err != nil {
		t.Fatal("retained released reservation refused", err)
	}
	if prepValue(t, other, result.PreparationID, "phase") != "released" {
		t.Fatal("retained release did not settle unpublished intent")
	}
}
