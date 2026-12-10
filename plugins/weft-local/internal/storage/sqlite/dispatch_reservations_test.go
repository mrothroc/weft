package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

type reservationTestPort interface {
	ReserveDispatchSession(context.Context, daemonproto.WorkSessionReserveParams) (daemonproto.WorkSessionReserveResult, error)
	ReleaseDispatchSession(context.Context, daemonproto.WorkSessionReleaseParams) (daemonproto.WorkSessionReleaseResult, error)
}

func reservationPort(t *testing.T, s *SQLiteStore) reservationTestPort {
	t.Helper()
	port, ok := any(s).(reservationTestPort)
	if !ok {
		t.Fatal("SQLite store lacks exclusive dispatch reservation port")
	}
	return port
}
func reservationParams(t *testing.T, s *SQLiteStore, task string) daemonproto.WorkSessionReserveParams {
	t.Helper()
	namespace, err := queueDedupNamespace(t.Context(), s.db)
	if err != nil {
		t.Fatal(err)
	}
	return daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "preparation-one", ExpectedProviderNamespace: namespace, Begin: daemonproto.DispatchSessionBegin{TaskID: task, RepoRoot: s.projectRoot, AgentID: "dispatcher", ExecutionSource: "enqueue", Metadata: map[string]string{}}}
}
func releaseParams(r daemonproto.WorkSessionReserveResult) daemonproto.WorkSessionReleaseParams {
	return daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: r.PreparationID, SessionID: r.SessionID, OwnershipToken: r.OwnershipToken, ExpectedProviderNamespace: r.ProviderNamespace}
}
func TestDispatchReservationExclusiveReplayRelease(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	p := reservationParams(t, s, task.ID)
	port := reservationPort(t, s)
	first, err := port.ReserveDispatchSession(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if first.OwnershipToken == "" || first.SessionID == "" || first.State != "reserved" {
		t.Fatal("missing ownership grant")
	}
	replay, err := port.ReserveDispatchSession(t.Context(), p)
	if err != nil || replay != first {
		t.Fatalf("reserve replay changed grant: %v", err)
	}
	rival := p
	rival.PreparationID = "rival"
	if _, err = port.ReserveDispatchSession(t.Context(), rival); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("rival stole slot: %v", err)
	}
	changed := p
	changed.Begin.AgentID = "other"
	if _, err = port.ReserveDispatchSession(t.Context(), changed); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("same identity changed request: %v", err)
	}
	wrong := releaseParams(first)
	wrong.OwnershipToken = "wrong"
	if _, err = port.ReleaseDispatchSession(t.Context(), wrong); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("wrong token released session: %v", err)
	}
	for range 2 {
		released, e := port.ReleaseDispatchSession(t.Context(), releaseParams(first))
		if e != nil || released.State != "released" {
			t.Fatalf("conditional release/replay: %s %v", released.State, e)
		}
	}
	replay, err = port.ReserveDispatchSession(t.Context(), p)
	if err != nil || replay.State != "released" || replay.OwnershipToken != first.OwnershipToken || replay.SessionID != first.SessionID {
		t.Fatalf("released tombstone resurrected: %v", err)
	}
	successor, err := port.ReserveDispatchSession(t.Context(), rival)
	if err != nil || successor.SessionID == first.SessionID {
		t.Fatalf("successor failed: %v", err)
	}
	if _, err = port.ReleaseDispatchSession(t.Context(), releaseParams(first)); err != nil {
		t.Fatal(err)
	}
	ws, err := s.GetWorkSession(t.Context(), successor.SessionID)
	if err != nil || ws.Status != model.WorkSessionStatusActive {
		t.Fatalf("old release closed successor: %v", err)
	}
}
func TestDispatchReservationNamespaceAndStrictInput(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	p := reservationParams(t, s, task.ID)
	port := reservationPort(t, s)
	p.ExpectedProviderNamespace = "foreign"
	if _, err := port.ReserveDispatchSession(t.Context(), p); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("foreign namespace granted: %v", err)
	}
	p = reservationParams(t, s, task.ID)
	p.Version = 0
	if _, err := port.ReserveDispatchSession(t.Context(), p); err == nil {
		t.Fatal("invalid typed payload granted")
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM dispatch_session_reservations`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("invalid calls persisted rows: %d %v", n, err)
	}
}
func TestDispatchReservationConcurrentOwners(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	p := reservationParams(t, s, task.ID)
	other, err := New(s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	ports := []reservationTestPort{reservationPort(t, s), reservationPort(t, other)}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			candidate := p
			candidate.PreparationID = fmt.Sprintf("concurrent-%d", i)
			_, err := ports[i].ReserveDispatchSession(t.Context(), candidate)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	success, conflict := 0, 0
	for err := range errs {
		if err == nil {
			success++
		} else if errors.Is(err, model.ErrConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("exclusive writers: successes=%d conflicts=%d", success, conflict)
	}
}

// Guard tests seed ownership independently so a broken reserve cannot mask a guard.
func seedDispatchReservation(t *testing.T, s *SQLiteStore, task, root, id, state string) *model.WorkSession {
	t.Helper()
	ws, err := s.BeginWorkSession(t.Context(), model.BeginWorkSession{TaskID: task, RepoRoot: root, AgentID: "dispatcher", ExecutionSource: "daemon.enqueue"})
	if err != nil {
		t.Fatal(err)
	}
	var run any
	if state == "bound" || state == "transferred" {
		run = "run-" + id
	}
	request, _ := json.Marshal(map[string]string{"fixture": "independent"})
	_, err = s.db.Exec(`INSERT INTO dispatch_session_reservations(preparation_id,request_digest,request,provider_namespace,task_id,repo_root,session_id,ownership_token,state,run_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, id, "fixture", request, "namespace", task, root, ws.ID, "token-"+id, state, run, formatTime(ws.CreatedAt), formatTime(ws.UpdatedAt))
	if err != nil {
		t.Fatal(err)
	}
	return ws
}
func TestDispatchReservationProtectedFromLegacySessionWriters(t *testing.T) {
	for _, state := range []string{"reserved", "bound"} {
		for _, operation := range []string{"dispatch_begin", "raw_begin", "end", "metadata"} {
			t.Run(state+"/"+operation, func(t *testing.T) {
				s := newTestStore(t)
				task := sessionTask(t, s)
				ws := seedDispatchReservation(t, s, task.ID, s.projectRoot, "owned", state)
				var err error
				switch operation {
				case "dispatch_begin":
					_, _, err = s.BeginDispatchWorkSession(t.Context(), model.BeginWorkSession{TaskID: task.ID, RepoRoot: s.projectRoot, AgentID: "legacy", ExecutionSource: "daemon.enqueue"})
				case "raw_begin":
					_, err = s.BeginWorkSession(t.Context(), model.BeginWorkSession{TaskID: task.ID, RepoRoot: s.projectRoot, AgentID: "legacy", ExecutionSource: "daemon.enqueue"})
				case "end":
					_, err = s.EndWorkSession(t.Context(), ws.ID, model.EndWorkSession{Status: model.WorkSessionStatusAbandoned})
				case "metadata":
					err = s.MergeWorkSessionMetadata(t.Context(), ws.ID, map[string]string{"lease_execution_id": "thief"})
				}
				if !errors.Is(err, model.ErrConflict) {
					t.Fatalf("%s bypassed preliminary ownership: %v", operation, err)
				}
				current, e := s.GetWorkSession(t.Context(), ws.ID)
				if e != nil || current.Status != model.WorkSessionStatusActive || current.Metadata["lease_execution_id"] != "" {
					t.Fatalf("refusal changed owned session: %v", e)
				}
			})
		}
	}
}
func TestDispatchReservationCascadePreservesEveryRoot(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	a := seedDispatchReservation(t, s, task.ID, s.projectRoot, "a", "reserved")
	b := seedDispatchReservation(t, s, task.ID, s.projectRoot+"-other", "b", "bound")
	manual := sessionBegin(t, s, task.ID, "manual")
	if _, err := s.UpdateTaskLifecycle(t.Context(), task.ID, sessionPatch(task, model.TaskStatusCancelled)); err != nil {
		t.Fatal(err)
	}
	for _, ws := range []*model.WorkSession{a, b} {
		got, err := s.GetWorkSession(t.Context(), ws.ID)
		if err != nil || got.Status != model.WorkSessionStatusActive {
			t.Fatalf("cascade stole preliminary ownership: %v", err)
		}
	}
	got, err := s.GetWorkSession(t.Context(), manual.ID)
	if err != nil || got.Status != model.WorkSessionStatusCancelled {
		t.Fatalf("manual session cascade regressed: %v", err)
	}
}

func TestDispatchReservationReleaseIsAtomicAndCannotReleasePublished(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	p := reservationParams(t, s, task.ID)
	port := reservationPort(t, s)
	reserved, err := port.ReserveDispatchSession(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`CREATE TRIGGER refuse_owned_close BEFORE UPDATE OF status ON work_sessions BEGIN SELECT RAISE(ABORT,'injected close failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = port.ReleaseDispatchSession(t.Context(), releaseParams(reserved)); err == nil {
		t.Fatal("release ignored closure failure")
	}
	replay, err := port.ReserveDispatchSession(t.Context(), p)
	if err != nil || replay.State != "reserved" {
		t.Fatalf("failed release lost reservation: %v", err)
	}
	if _, err = s.db.Exec(`DROP TRIGGER refuse_owned_close`); err != nil {
		t.Fatal(err)
	}
	// Published rows can only be retired by fenced abandon, never preliminary release.
	if _, err = s.db.Exec(`UPDATE dispatch_session_reservations SET state='bound',run_id='published-run' WHERE preparation_id=?`, p.PreparationID); err != nil {
		t.Fatal(err)
	}
	if _, err = port.ReleaseDispatchSession(t.Context(), releaseParams(reserved)); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("released published reservation: %v", err)
	}
	ws, err := s.GetWorkSession(t.Context(), reserved.SessionID)
	if err != nil || ws.Status != model.WorkSessionStatusActive {
		t.Fatalf("bound reservation was closed: %v", err)
	}
}

func TestDispatchReservationRetiredRootWhileOtherSubmissionOwnsTask(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	a := reservationParams(t, s, task.ID)
	a.Begin.RepoRoot = t.TempDir()
	old, err := s.ReserveDispatchSession(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReleaseDispatchSession(t.Context(), releaseParams(old)); err != nil {
		t.Fatal(err)
	}
	b := reservationParams(t, s, task.ID)
	b.PreparationID = "other-root"
	bGrant, err := s.ReserveDispatchSession(t.Context(), b)
	if err != nil {
		t.Fatal(err)
	}
	seedDispatchTaskOwner(t, s, task.ID)
	a.PreparationID = "successor-in-retired-root"
	next, err := s.ReserveDispatchSession(t.Context(), a)
	if err != nil {
		t.Fatalf("retired root must admit a new reservation while another root owns the task: %v", err)
	}
	if next.SessionID == old.SessionID || next.SessionID == bGrant.SessionID {
		t.Fatal("new preparation reused an existing session")
	}
	other, err := s.GetWorkSession(t.Context(), bGrant.SessionID)
	if err != nil || other.Status != model.WorkSessionStatusActive {
		t.Fatalf("new preparation changed other root's session: %v", err)
	}
	var owns int
	if err = s.db.QueryRow(`SELECT owns_task FROM dispatch_lifecycle_handles WHERE task_id=?`, task.ID).Scan(&owns); err != nil || owns != 1 {
		t.Fatalf("new reservation changed other submission's task ownership: %v", err)
	}
	if _, err = s.ClaimTaskLifecycle(t.Context(), task.ID, "outsider", &task.UpdatedAt); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("preparation must not confer task mutation authority: %v", err)
	}
}

func TestDispatchReservationSourceCannotBorrowPrivateAdmission(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	seedDispatchTaskOwner(t, s, task.ID)
	if _, err := s.BeginWorkSession(t.Context(), model.BeginWorkSession{TaskID: task.ID, RepoRoot: t.TempDir(), AgentID: "outsider", ExecutionSource: "daemon.enqueue"}); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("caller source must not confer the reservation writer's private admission: %v", err)
	}
}
