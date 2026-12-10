package sqlite

import (
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func decisionContextFixture(t *testing.T) (*SQLiteStore, *DecisionContextStore, daemonproto.OutsideDecisionContextParams) {
	t.Helper()
	return seedDecisionContext(t, newTestStore(t))
}
func seedDecisionContext(t *testing.T, s *SQLiteStore) (*SQLiteStore, *DecisionContextStore, daemonproto.OutsideDecisionContextParams) {
	t.Helper()
	task := sessionTask(t, s)
	changed, err := s.UpdateTaskLifecycle(t.Context(), task.ID, sessionPatch(task, model.TaskStatusEscalated))
	if err != nil {
		t.Fatal(err)
	}
	ns, err := queueDedupNamespace(t.Context(), s.DB())
	if err != nil {
		t.Fatal(err)
	}
	record := storage.DecisionRecord{ProviderNamespace: ns, RepoRoot: s.projectRoot, Decision: daemonproto.OutsideDecisionView{ID: "native-question", EntityRef: task.ID, Revision: "question-revision", Origin: "legacy", Question: "Which path?", Options: []string{"retry"}, Metadata: map[string]string{}, CreatedAt: time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC), ConsumptionState: "unclaimed"}}
	if err = s.WithTx(t.Context(), func(tx storage.Store) error {
		return tx.(storage.DecisionRepository).CreateTaskDecision(t.Context(), record)
	}); err != nil {
		t.Fatal(err)
	}
	return s, s.DecisionContextStore(), daemonproto.OutsideDecisionContextParams{Version: 1, ExpectedProviderNamespace: ns, RepoRoot: s.projectRoot, EntityRef: changed.ID}
}
func decisionReserve(t *testing.T, s *SQLiteStore, c daemonproto.OutsideDecisionContextResult) daemonproto.WorkSessionReserveParams {
	t.Helper()
	p := reservationParams(t, s, c.EntityRef)
	p.Begin.ExecutionSource = "redispatch"
	p.Begin.Metadata = map[string]string{"settlement_contract": daemonproto.DispatchSettlementContract, "escalation_id": c.Decisions[0].ID, "escalation_revision": c.Decisions[0].Revision, daemonproto.OutsideDecisionContextRevision: c.ContextRevision}
	return p
}
func TestDecisionContextStaleRealReservation(t *testing.T) {
	s, native, p := decisionContextFixture(t)
	snapshot, err := native.Context(t.Context(), p)
	if err != nil || !snapshot.RedispatchEligible {
		t.Fatal("fresh coherent context", err, snapshot)
	}
	request := decisionReserve(t, s, snapshot)
	request.Begin.Metadata[daemonproto.OutsideDecisionContextRevision] = "stale-context"
	if _, err = native.ReserveDispatchSession(t.Context(), request); err == nil {
		t.Fatal("real Reserve accepted stale context")
	}
	var count int
	if err = s.DB().QueryRow(`SELECT count(*) FROM dispatch_session_reservations`).Scan(&count); err != nil || count != 0 {
		t.Fatal("stale context left reservation effects", err)
	}
	request = decisionReserve(t, s, snapshot)
	if _, err = native.ReserveDispatchSession(t.Context(), request); err != nil {
		t.Fatal("fresh real Reserve refused", err)
	}
}

func TestDecisionContextLatestSelectionIsPartOfReservationFence(t *testing.T) {
	s, native, p := decisionContextFixture(t)
	old, err := native.Context(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.WithTx(t.Context(), func(store storage.Store) error {
		repo := store.(storage.DecisionRepository)
		next, e := repo.ReadTaskDecision(t.Context(), "native-question")
		if e != nil {
			return e
		}
		next.Decision.ID = "new-latest-question"
		next.Decision.CreatedAt = next.Decision.CreatedAt.Add(time.Second)
		return repo.CreateTaskDecision(t.Context(), next)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = native.ReserveDispatchSession(t.Context(), decisionReserve(t, s, old)); err == nil {
		t.Fatal("superseded latest selection reserved")
	}
	// An explicit pending selection remains a different, valid read scope.
	p.DecisionID = "native-question"
	explicit, err := native.Context(t.Context(), p)
	if err != nil || !explicit.RedispatchEligible {
		t.Fatal(err)
	}
	if _, err = native.ReserveDispatchSession(t.Context(), decisionReserve(t, s, explicit)); err != nil {
		t.Fatal("explicit pending selection refused", err)
	}
}

func TestDecisionContextCompetingQuestionMakesTaskIneligible(t *testing.T) {
	s, native, p := decisionContextFixture(t)
	if err := s.WithTx(t.Context(), func(store storage.Store) error {
		repo := store.(storage.DecisionRepository)
		next, e := repo.ReadTaskDecision(t.Context(), "native-question")
		if e != nil {
			return e
		}
		next.Decision.ID = "other-question"
		return repo.CreateTaskDecision(t.Context(), next)
	}); err != nil {
		t.Fatal(err)
	}
	p.DecisionID = "native-question"
	first, err := native.Context(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = native.ReserveDispatchSession(t.Context(), decisionReserve(t, s, first)); err != nil {
		t.Fatal(err)
	}
	p.DecisionID = "other-question"
	rival, err := native.Context(t.Context(), p)
	if err != nil || rival.RedispatchEligible || rival.RefusalReason != "task_held" {
		t.Fatal("competing decision hold was omitted from coherent eligibility", err, rival)
	}
}
