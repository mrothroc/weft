package sqlite

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestDecisionContextOneSnapshotAcrossConcurrentWriter(t *testing.T) {
	s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
	_, native, p := seedDecisionContext(t, s)
	before, err := native.Context(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	other, err := New(s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
	}()
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	trace.Reset(func(ctx context.Context, q string) error {
		if strings.HasPrefix(q, "select id from task_decisions") {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	type result struct {
		view daemonproto.OutsideDecisionContextResult
		err  error
	}
	done := make(chan result, 1)
	go func() { v, e := native.Context(ctx, p); done <- result{v, e} }()
	released, joined := false, false
	defer func() {
		cancel()
		if !released {
			close(release)
		}
		if !joined {
			<-done
		}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("coherent read barrier not reached")
	}
	// Use the normal storage CAS inside the other writer's transaction; no raw
	// task UPDATE, root-service callback or second read connection is involved.
	err = other.WithTx(t.Context(), func(store storage.Store) error {
		task, e := store.GetTask(t.Context(), p.EntityRef)
		if e != nil {
			return e
		}
		title := "new title"
		if _, e = store.UpdateTask(t.Context(), task.ID, model.UpdateTaskData{Title: &title, ExpectedUpdatedAt: &task.UpdatedAt}); e != nil {
			return e
		}
		repo := store.(storage.DecisionRepository)
		d, e := repo.ReadTaskDecision(t.Context(), "native-question")
		if e != nil {
			return e
		}
		old := d.Decision.Revision
		d.Decision.Revision = "new-question-revision"
		d.Decision.Question = "new question"
		return repo.ReplaceTaskDecision(t.Context(), old, d)
	})
	if err != nil {
		t.Fatal(err)
	}
	trace.Reset(nil)
	close(release)
	released = true
	var got result
	select {
	case got = <-done:
		joined = true
	case <-ctx.Done():
		t.Fatal("snapshot read did not finish")
	}
	if got.err != nil || got.view.Entity.Revision != before.Entity.Revision || got.view.Decisions[0].Revision != before.Decisions[0].Revision || got.view.ContextRevision != before.ContextRevision {
		t.Fatal("mixed task/decision snapshot", got.err, got.view)
	}
	after, err := native.Context(t.Context(), p)
	if err != nil || after.Entity.Revision == before.Entity.Revision || after.Decisions[0].Revision == before.Decisions[0].Revision || after.ContextRevision == before.ContextRevision {
		t.Fatal("fresh snapshot did not advance", err)
	}
}

func TestDecisionContextChangedQuestionAndMissingEntity(t *testing.T) {
	s, native, p := decisionContextFixture(t)
	before, err := native.Context(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WithTx(t.Context(), func(store storage.Store) error {
		repo := store.(storage.DecisionRepository)
		d, e := repo.ReadTaskDecision(t.Context(), "native-question")
		if e != nil {
			return e
		}
		old := d.Decision.Revision
		d.Decision.Revision = "question-changed"
		d.Decision.Question = "changed question"
		return repo.ReplaceTaskDecision(t.Context(), old, d)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = native.ReserveDispatchSession(t.Context(), decisionReserve(t, s, before)); err == nil {
		t.Fatal("stale decision context reserved")
	}
	missing := p
	missing.EntityRef = "missing-task"
	result, err := native.Context(t.Context(), missing)
	if err != nil || result.EntityFound || result.RedispatchEligible || len(result.Decisions) != 0 {
		t.Fatal("missing entity is not explicit absence", err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeOutsideDecisionContextResult(raw); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionClaimMigrationRetainsFrozenReservation(t *testing.T) {
	s, native, p := decisionContextFixture(t)
	snapshot, err := native.Context(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	reserve := decisionReserve(t, s, snapshot)
	grant, err := native.ReserveDispatchSession(t.Context(), reserve)
	if err != nil {
		t.Fatal(err)
	}
	var request []byte
	if err = s.DB().QueryRow(`SELECT request FROM dispatch_session_reservations`).Scan(&request); err != nil {
		t.Fatal(err)
	}
	for _, stamp := range []string{"66", "61", "57"} {
		if _, err = s.DB().Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, stamp); err != nil {
			t.Fatal(err)
		}
		path, root := s.dbPath, s.projectRoot
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		s, err = New(path, root, false)
		if err != nil {
			t.Fatal("schema replay", stamp, err)
		}
		native = s.DecisionContextStore()
		replay, e := native.ReserveDispatchSession(t.Context(), reserve)
		if e != nil || replay != grant {
			t.Fatal("reservation identity changed", e)
		}
		var retained []byte
		if e = s.DB().QueryRow(`SELECT request FROM dispatch_session_reservations`).Scan(&retained); e != nil || string(request) != string(retained) {
			t.Fatal("frozen reservation rewritten", e)
		}
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
}

func TestDecisionContextConcurrentReservations(t *testing.T) {
	s, native, p := decisionContextFixture(t)
	snapshot, err := native.Context(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	other, err := New(s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
	}()
	ports := []*DecisionContextStore{native, other.DecisionContextStore()}
	requests := []daemonproto.WorkSessionReserveParams{decisionReserve(t, s, snapshot), decisionReserve(t, s, snapshot)}
	requests[0].PreparationID = "first-candidate"
	requests[1].PreparationID = "second-candidate"
	start := make(chan struct{})
	done := make(chan error, 2)
	for i := range ports {
		go func(i int) { <-start; _, err := ports[i].ReserveDispatchSession(t.Context(), requests[i]); done <- err }(i)
	}
	close(start)
	wins := 0
	for range ports {
		if err := <-done; err == nil {
			wins++
		}
	}
	if wins != 1 {
		t.Fatal("exclusive reservation winners", wins)
	}
	var count int
	if err = s.DB().QueryRow(`SELECT count(*) FROM decision_consumption_claims WHERE state='reserved'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("nonexclusive decision claim", err)
	}
}

func TestDecisionContextWriterSerializesValidationAndClaim(t *testing.T) {
	s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
	_, native, p := seedDecisionContext(t, s)
	view, err := native.Context(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	request := decisionReserve(t, s, view)
	other, err := New(s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err = other.DB().Exec(`PRAGMA busy_timeout=0`); err != nil {
		t.Fatal(err)
	}
	task, err := other.GetTask(t.Context(), p.EntityRef)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	trace.Reset(func(ctx context.Context, q string) error {
		if strings.HasPrefix(q, "insert into dispatch_session_reservations") {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	done := make(chan error, 1)
	go func() { _, err := native.ReserveDispatchSession(ctx, request); done <- err }()
	released, joined := false, false
	defer func() {
		cancel()
		if !released {
			close(release)
		}
		if !joined {
			<-done
		}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("reservation writer barrier not reached")
	}
	title := "competing change"
	patch := model.UpdateTaskData{Title: &title, ExpectedUpdatedAt: &task.UpdatedAt}
	if _, err = other.UpdateTask(t.Context(), task.ID, patch); err == nil {
		t.Fatal("writer crossed context validation and claim")
	}
	trace.Reset(nil)
	close(release)
	released = true
	select {
	case err = <-done:
		joined = true
	case <-ctx.Done():
		t.Fatal("reservation did not finish")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = other.UpdateTask(t.Context(), task.ID, patch); err == nil {
		t.Fatal("competing writer ignored committed claim")
	}
}
