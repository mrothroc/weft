package poolstore

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/fleetssh"
)

func enrollmentFromStore(t *testing.T, s *Store, worker string) Enrollment {
	t.Helper()
	e, err := s.Get(t.Context(), s.root, worker)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func scopeChangeEvidence(e Enrollment) (fleetssh.Enrollment, fleetssh.ScopeChanged) {
	snapshot := fleetssh.Enrollment{
		ID: e.EnrollmentID, Project: e.ProjectRoot, Revision: e.Revision, AuthorityEpoch: 1,
		NativeOrigin: e.NativeScopeID, Build: e.ExpectedBuild, Contract: e.ExpectedContract, Profile: e.LauncherProfile,
	}
	snapshot.Worker.Identity.WorkerID, snapshot.Worker.Identity.MaxParallel = e.WorkerID, e.Capacity
	snapshot.Worker.Identity.Engines = e.Engines
	return snapshot, fleetssh.ScopeChanged{
		ExpectedScopeID: e.NativeScopeID, PresentedScopeID: strings.Repeat("b", 64),
	}
}

func TestFleetScopeChangedFencesEnrollmentSessions(t *testing.T) {
	s, e, open := fleetEnrollmentFixture(t)
	draining := open
	draining.SessionInstance = "draining-instance"
	seedFleetWorker(t, s, open, "open")
	seedFleetWorker(t, s, draining, "draining")

	otherReq := e.EnrollRequest
	otherReq.EnrollmentID, otherReq.WorkerID = "other-enrollment", "other-worker"
	if _, err := s.Enroll(t.Context(), otherReq); err != nil {
		t.Fatal(err)
	}
	unrelated := open
	unrelated.WorkerID, unrelated.SessionInstance = otherReq.WorkerID, "unrelated-instance"
	otherBinding := *open.Fleet
	otherBinding.EnrollmentID = otherReq.EnrollmentID
	unrelated.Fleet = &otherBinding
	seedFleetWorker(t, s, unrelated, "open")

	snapshot, change := scopeChangeEvidence(e)
	if err := s.OnScopeChanged(t.Context(), snapshot, change); err != nil {
		t.Errorf("record authenticated scope change: %v", err)
	}
	reopened := openPool(t, s.root, s.now)
	record := enrollmentFromStore(t, reopened, e.WorkerID)
	if record.State != "active" || record.NativeScopeID != e.NativeScopeID {
		t.Errorf("committed state/scope = %q/%q, want active with original scope %q", record.State, record.NativeScopeID, e.NativeScopeID)
	}
	for _, reg := range []Registration{open, draining, unrelated} {
		columns, _, _ := readFleetWorker(t, reopened, reg.WorkerSession)
		want := "fenced"
		if reg.WorkerSession == unrelated.WorkerSession {
			want = "open"
		}
		if !columns.admission.Valid || columns.admission.String != want ||
			columns.revision.V != reg.Fleet.Revision || columns.scope.String != reg.Fleet.NativeScopeID {
			t.Errorf("session %s after scope change = %+v, want %s and immutable enrollment binding", reg.SessionInstance, columns, want)
		}
	}
	if err := reopened.OnScopeChanged(t.Context(), snapshot, change); err != nil {
		t.Errorf("scope change replay: %v", err)
	}
	if replay := enrollmentFromStore(t, reopened, e.WorkerID); !reflect.DeepEqual(replay, record) {
		t.Errorf("scope change replay changed enrollment from %+v to %+v", record, replay)
	}
	open.SessionInstance = "fresh"
	open.Fleet.NativeScopeID = change.PresentedScopeID
	requireFleetRefusal(t, reopened.Register(t.Context(), open), "FLEET_ENROLLMENT_MISMATCH")
	var workers int
	if err := reopened.db.QueryRowContext(t.Context(), `SELECT count(*) FROM pool_workers WHERE row_key=?`,
		open.rowKey()).Scan(&workers); err != nil || workers != 0 {
		t.Errorf("old enrollment created %d fresh sessions after scope change: %v", workers, err)
	}
}

func TestFleetScopeChangedReceiptAndReplay(t *testing.T) {
	s, e, first := fleetEnrollmentFixture(t)
	second := first
	second.SessionInstance = "another-instance"
	seedFleetWorker(t, s, first, "open")
	seedFleetWorker(t, s, second, "draining")
	snapshot, change := scopeChangeEvidence(e)
	receipt, err := s.RecordScopeChange(t.Context(), snapshot, change)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`{"enrollment_id":%q,"enrollment_revision":%d,"committed_scope":%q,"observed_scope":%q,"fenced_sessions":[%q,%q],"observed_at":%q}`,
		e.EnrollmentID, e.Revision, e.NativeScopeID, change.PresentedScopeID, second.SessionInstance, first.SessionInstance, timefmt.Format(testTime))
	anchor, err := json.Marshal([2]string{e.ProjectRoot, e.EnrollmentID})
	if err != nil {
		t.Fatal(err)
	}
	reopened := openPool(t, s.root, func() time.Time { return testTime.Add(time.Minute) })
	var key, row, legacyKey, status string
	var raw []byte
	var version int
	err = reopened.db.QueryRowContext(t.Context(), `SELECT o.run_row,r.legacy_key,o.op_key,o.receipt,o.envelope_version,r.status
		FROM pool_operations o JOIN pool_runs r ON r.row_key=o.run_row WHERE o.kind='fleet-scope-changed'`).
		Scan(&row, &legacyKey, &key, &raw, &version, &status)
	wantRow := fmt.Sprintf("pool-worker-session/fleet-enrollment/%x", sha256.Sum256(anchor))
	if err != nil || string(raw) != want || version != 1 || row != wantRow || legacyKey != wantRow ||
		key != fmt.Sprintf("%d/%s", e.Revision, change.PresentedScopeID) || status != "archived_identity_required" {
		t.Fatalf("stored scope receipt = row %q legacy key %q key %q v%d status %q receipt %s, err=%v", row, legacyKey, key, version, status, raw, err)
	}
	replay, err := reopened.RecordScopeChange(t.Context(), snapshot, change)
	if err != nil || !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("replayed scope observation = %+v, %v, want %+v", replay, err, receipt)
	}
	change.PresentedScopeID = strings.Repeat("c", 64)
	different, err := reopened.RecordScopeChange(t.Context(), snapshot, change)
	if err != nil || different.ObservedScope != change.PresentedScopeID || len(different.FencedSessions) != 0 {
		t.Fatalf("second scope observation = %+v, %v", different, err)
	}
	var receipts int
	err = reopened.db.QueryRowContext(t.Context(), `SELECT count(*) FROM pool_operations
		WHERE run_row=? AND kind='fleet-scope-changed'`, row).Scan(&receipts)
	if err != nil || receipts != 2 {
		t.Fatalf("receipt count after replay and new observation = %d, %v", receipts, err)
	}
}

func TestFleetScopeChangedRollsBackIfReceiptFails(t *testing.T) {
	s, e, first := fleetEnrollmentFixture(t)
	second := first
	second.SessionInstance = "another-instance"
	seedFleetWorker(t, s, first, "open")
	seedFleetWorker(t, s, second, "draining")
	// Refuse the receipt only after both session writes are visible inside the
	// transaction. The trigger's error proves the test reached that boundary.
	_, err := s.db.ExecContext(t.Context(), `CREATE TRIGGER reject_scope_receipt
		BEFORE INSERT ON pool_operations WHEN NEW.kind='fleet-scope-changed'
		AND (SELECT count(*) FROM pool_workers WHERE admission='fenced')=2
		BEGIN SELECT RAISE(ABORT,'scope receipt rejected after fencing'); END`)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, change := scopeChangeEvidence(e)
	if err := s.OnScopeChanged(t.Context(), snapshot, change); err == nil || !strings.Contains(err.Error(), "scope receipt rejected after fencing") {
		t.Fatalf("scope change returned %v, want the receipt failure", err)
	}
	for _, tc := range []struct {
		reg  Registration
		want string
	}{{first, "open"}, {second, "draining"}} {
		columns, _, _ := readFleetWorker(t, s, tc.reg.WorkerSession)
		if columns.admission.String != tc.want {
			t.Errorf("admission after rolled-back scope change = %q, want %q", columns.admission.String, tc.want)
		}
	}
	var row string
	err = s.db.QueryRowContext(t.Context(), `SELECT row_key FROM pool_runs WHERE row_key LIKE 'pool-worker-session/fleet-enrollment/%'
		UNION ALL SELECT run_row FROM pool_operations WHERE kind='fleet-scope-changed'`).Scan(&row)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("rolled-back scope change left anchor or receipt at %q, err=%v", row, err)
	}
}

func TestFleetScopeChangedFencingChecksSessionRevision(t *testing.T) {
	s, e, current := fleetEnrollmentFixture(t)
	// A synthetic future row isolates the fencing predicate from the preceding
	// enrollment revision check, since Register refuses such a binding.
	future := current
	future.SessionInstance = "future-instance"
	binding := *current.Fleet
	binding.Revision++
	future.Fleet = &binding
	seedFleetWorker(t, s, current, "open")
	seedFleetWorker(t, s, future, "open")
	snapshot, change := scopeChangeEvidence(e)
	receipt, err := s.RecordScopeChange(t.Context(), snapshot, change)
	if err != nil || !slices.Equal(receipt.FencedSessions, []string{current.SessionInstance}) {
		t.Fatalf("scope change fenced %v, err=%v, want only %s", receipt.FencedSessions, err, current.SessionInstance)
	}
	columns, _, _ := readFleetWorker(t, s, future.WorkerSession)
	if columns.admission.String != "open" {
		t.Errorf("scope change fenced a session beyond its revision: %+v", columns)
	}
}

func TestFleetScopeRestoredReadmits(t *testing.T) {
	s, e, old := fleetEnrollmentFixture(t)
	seedFleetWorker(t, s, old, "open")
	snapshot, change := scopeChangeEvidence(e)
	if err := s.OnScopeChanged(t.Context(), snapshot, change); err != nil {
		t.Fatal(err)
	}
	// The 2026-12-05 coordinator amendment permits a fresh session with
	// exactly the committed scope. Previously fenced instances stay fenced.
	fresh := old
	fresh.SessionInstance = "restored-scope"
	registerPoolWorker(t, s, fresh)
	columns, _, _ := readFleetWorker(t, s, fresh.WorkerSession)
	if columns.admission.String != "open" {
		t.Fatalf("restored scope admission = %q, want open", columns.admission.String)
	}
	waiting := enqueueFleetTestRun(t, s, "restored-scope-work", fresh.Engines[0])
	if got := mustOffer(t, s, fresh, "restored-poll"); got.Run.RunID != waiting.RunID {
		t.Errorf("restored session got run %q, want %q", got.Run.RunID, waiting.RunID)
	}
	columns, _, _ = readFleetWorker(t, s, old.WorkerSession)
	if columns.admission.String != "fenced" {
		t.Errorf("old session admission = %q, want fenced", columns.admission.String)
	}
}

func TestFleetScopeChangedRejectsStaleRevision(t *testing.T) {
	s, e, reg := fleetEnrollmentFixture(t)
	snapshot, change := scopeChangeEvidence(e)
	updateFleetFixture(t, s, `UPDATE pool_fleet_enrollments SET revision=revision+1`)
	reg.Fleet.Revision++
	seedFleetWorker(t, s, reg, "open")
	requireFleetRefusal(t, s.OnScopeChanged(t.Context(), snapshot, change), "FLEET_ENROLLMENT_MISMATCH")
	record := enrollmentFromStore(t, s, e.WorkerID)
	columns, _, _ := readFleetWorker(t, s, reg.WorkerSession)
	if record.State != "active" || record.Revision != reg.Fleet.Revision || columns.admission.String != "open" {
		t.Errorf("stale evidence changed active enrollment or session: state=%q revision=%d admission=%q",
			record.State, record.Revision, columns.admission.String)
	}
}

func successorEnrollment(e Enrollment, scope string) EnrollRequest {
	next := e.EnrollRequest
	next.PinFile += ".next"
	next.PinDigest = fmt.Sprintf("%x", sha256.Sum256([]byte("successor public pins")))
	next.HostKeyFingerprints = []string{e.IdentityFingerprint}
	next.IdentityFile += ".next"
	next.IdentityFingerprint = e.HostKeyFingerprints[0]
	next.NativeScopeID = scope
	return next
}

func mustStageEnrollment(t *testing.T, s *Store, e Enrollment, next EnrollRequest) PendingEnrollment {
	t.Helper()
	base := EnrollmentFence{ProjectRoot: e.ProjectRoot, EnrollmentID: e.EnrollmentID, Revision: e.Revision, AuthorityEpoch: 1}
	pending, err := s.StageEnrollment(t.Context(), base, next)
	if err != nil {
		t.Fatalf("stage successor: %v", err)
	}
	if pending.Base != base || pending.Revision <= e.Revision || pending.CandidateID == "" {
		t.Fatalf("staged fence = %+v, want a successor to %+v", pending, base)
	}
	return pending
}

func assertActiveSelector(t *testing.T, s *Store, want EnrollRequest, revision uint64) {
	t.Helper()
	got := enrollmentFromStore(t, s, want.WorkerID)
	if got.Revision != revision || got.NativeScopeID != want.NativeScopeID ||
		got.PinFile != want.PinFile || got.PinDigest != want.PinDigest ||
		!reflect.DeepEqual(got.HostKeyFingerprints, want.HostKeyFingerprints) ||
		got.IdentityFile != want.IdentityFile || got.IdentityFingerprint != want.IdentityFingerprint {
		t.Errorf("committed selector = %+v at revision %d, want %+v at revision %d",
			got.EnrollRequest, got.Revision, want, revision)
	}
}

func TestFleetPromoteChecksPendingFence(t *testing.T) {
	for _, name := range []string{"pending revision", "candidate identity", "authority epoch", "base revision after revoke"} {
		t.Run(name, func(t *testing.T) {
			s, e, _ := fleetEnrollmentFixture(t)
			next := e.EnrollRequest
			next.IdentityFile += ".next"
			next.IdentityFingerprint = e.HostKeyFingerprints[0]
			pending := mustStageEnrollment(t, s, e, next)
			reopened := openPool(t, s.root, s.now)
			assertActiveSelector(t, reopened, e.EnrollRequest, e.Revision)
			proof := fleetssh.ReadinessResult{ScopeID: next.NativeScopeID, Build: next.ExpectedBuild}
			stale := pending
			switch name {
			case "pending revision":
				stale.Revision++
			case "candidate identity":
				stale.CandidateID += "-superseded"
			case "authority epoch":
				stale.Base.AuthorityEpoch++
			case "base revision after revoke":
				// Keep the proof handle unchanged and simulate a committed revoke
				// by an independent writer while readiness was in flight.
				updateFleetFixture(t, reopened, `UPDATE pool_fleet_enrollments SET revision=revision+1,state='revoked',
					revoked_at=?,candidate_identity_file=NULL,candidate_identity_fingerprint=NULL,candidate_staged_at=NULL`,
					timefmt.Format(testTime))
			}
			_, err := s.CompleteEnrollmentProof(t.Context(), stale, proof, nil)
			requireFleetRefusal(t, err, "FLEET_ENROLLMENT_MISMATCH")
			if name == "base revision after revoke" {
				assertActiveSelector(t, reopened, e.EnrollRequest, e.Revision+1)
				if got := enrollmentFromStore(t, reopened, e.WorkerID); got.State != "revoked" {
					t.Errorf("late proof changed revoked state to %q", got.State)
				}
				return
			}
			assertActiveSelector(t, reopened, e.EnrollRequest, e.Revision)
			promoted, err := reopened.CompleteEnrollmentProof(t.Context(), pending, proof, nil)
			if err != nil || promoted.State != "active" || promoted.Revision != pending.Revision {
				t.Errorf("current proof promotion = state %q revision %d, %v", promoted.State, promoted.Revision, err)
			}
			assertActiveSelector(t, s, next, pending.Revision)
		})
	}
}

func TestFleetFailedOrAbortedProofPreservesSelector(t *testing.T) {
	for _, name := range []string{"failed proof", "wrong scope", "abort"} {
		t.Run(name, func(t *testing.T) {
			s, e, _ := fleetEnrollmentFixture(t)
			next := successorEnrollment(e, e.NativeScopeID)
			pending := mustStageEnrollment(t, s, e, next)
			assertActiveSelector(t, s, e.EnrollRequest, e.Revision)
			switch name {
			case "failed proof":
				dialErr := errors.New("readiness SSH authentication failed")
				if _, err := s.CompleteEnrollmentProof(t.Context(), pending, fleetssh.ReadinessResult{}, dialErr); !errors.Is(err, dialErr) {
					t.Errorf("failed readiness proof = %v, want %v", err, dialErr)
				}
			case "wrong scope":
				proof := fleetssh.ReadinessResult{ScopeID: strings.Repeat("c", 64), Build: next.ExpectedBuild}
				_, err := s.CompleteEnrollmentProof(t.Context(), pending, proof, nil)
				requireFleetRefusal(t, err, "FLEET_ENROLLMENT_MISMATCH")
			case "abort":
				if err := s.AbortEnrollmentProof(t.Context(), pending); err != nil {
					t.Errorf("abort readiness proof: %v", err)
				}
			}
			reopened := openPool(t, s.root, s.now)
			assertActiveSelector(t, reopened, e.EnrollRequest, e.Revision)
			if got := enrollmentFromStore(t, reopened, e.WorkerID); got.State != "active" {
				t.Errorf("%s left enrollment in %q, want active", name, got.State)
			}
			valid := fleetssh.ReadinessResult{ScopeID: next.NativeScopeID, Build: next.ExpectedBuild}
			_, err := reopened.CompleteEnrollmentProof(t.Context(), pending, valid, nil)
			requireFleetRefusal(t, err, "FLEET_ENROLLMENT_MISMATCH")
			assertActiveSelector(t, reopened, e.EnrollRequest, e.Revision)
		})
	}
}

func TestFleetRotationDrainsLiveGrantAndFencesIdleSession(t *testing.T) {
	s, e, live := fleetEnrollmentFixture(t)
	idle := live
	idle.SessionInstance = "idle-instance"
	seedFleetWorker(t, s, live, "open")
	seedFleetWorker(t, s, idle, "open")
	enqueueFleetTestRun(t, s, "running", live.Engines[0])
	offer := mustOffer(t, s, live, "live-poll")

	next := successorEnrollment(e, e.NativeScopeID)
	pending := mustStageEnrollment(t, s, e, next)
	proof := fleetssh.ReadinessResult{ScopeID: next.NativeScopeID, Build: next.ExpectedBuild}
	if _, err := s.CompleteEnrollmentProof(t.Context(), pending, proof, nil); err != nil {
		t.Fatalf("promote rotation: %v", err)
	}
	for _, tc := range []struct {
		reg  Registration
		want string
	}{{live, "draining"}, {idle, "fenced"}} {
		columns, _, _ := readFleetWorker(t, s, tc.reg.WorkerSession)
		if columns.admission.String != tc.want || columns.revision.V != e.Revision ||
			columns.epoch.V != pending.Base.AuthorityEpoch {
			t.Errorf("rotation changed %s to %+v, want %s with old revision and epoch", tc.reg.SessionInstance, columns, tc.want)
		}
	}
	assertFleetGrantUnchanged(t, s, offer.Grant)
	if renewed, err := s.RenewExecution(t.Context(), offer.ExecutionRef(s.root), "after-rotation", 2*time.Minute); err != nil ||
		renewed.ExpiresAt != timefmt.Format(testTime.Add(2*time.Minute)) {
		t.Errorf("existing routed grant renewal after rotation: expiry=%q err=%v", renewed.ExpiresAt, err)
	}
	fresh := live
	fresh.SessionInstance = "promoted-instance"
	updated := *live.Fleet
	updated.Revision = pending.Revision
	fresh.Fleet = &updated
	registerPoolWorker(t, s, fresh)
	waiting := enqueueFleetTestRun(t, s, "after-rotation", fresh.Engines[0])
	if got := mustOffer(t, s, fresh, "first-successor-poll"); got.Run.RunID != waiting.RunID {
		t.Errorf("promoted instance got run %q, want %q", got.Run.RunID, waiting.RunID)
	}
	enqueueFleetTestRun(t, s, "over-capacity", fresh.Engines[0])
	if _, err := s.AcquireNext(t.Context(), offerRequest(fresh, "second-successor-poll")); !errors.Is(err, ErrUnavailable) {
		t.Errorf("promoted instance exceeded shared capacity while old grant drains: %v", err)
	}
}

func TestFleetReenrollmentPreservesHoldAndRequiresSuccessorScope(t *testing.T) {
	s, e, old := fleetEnrollmentFixture(t)
	seedFleetWorker(t, s, old, "open")
	held := enqueueFleetTestRun(t, s, "old-hold", old.Engines[0])
	offer := mustOffer(t, s, old, "hold-poll")
	ref := offer.ExecutionRef(s.root)
	terminal, err := s.SettleTerminal(t.Context(), TerminalRequest{
		ExecutionRef: ref, Kind: TerminalComplete, OperationKey: "old-complete",
	})
	if err != nil || terminal.CapacityHeld {
		t.Fatalf("retire the fixture grant so only the process hold counts: held=%v err=%v", terminal.CapacityHeld, err)
	}
	binding, err := json.Marshal(ref.Binding)
	if err != nil {
		t.Fatal(err)
	}
	// The store owns accounting for this recorded process hold. Populate its
	// evidence directly while the hold writer is outside this slice.
	updateFleetFixture(t, s, `INSERT INTO pool_process_holds
		(hold_id,run_row,generation,retirement_generation,hold_revision,worker_id,host_namespace,
		 material_root,capacity_state,material_state,held_at,binding_json,process_drain_json)
		VALUES ('retained',?,?,?,?,?,?,?,'held','held',?,?,'{"state":"unknown"}')`,
		held.RowKey, offer.Grant.Generation, offer.Grant.Generation, 7, old.WorkerID, e.NativeScopeID,
		s.root+"/held-worktree", timefmt.Format(testTime), binding)
	assertHold := func(t *testing.T) {
		t.Helper()
		var revision, generation int64
		var worker, scope, capacity, material, root, drain string
		var storedBinding []byte
		err := s.db.QueryRowContext(t.Context(), `SELECT hold_revision,generation,worker_id,host_namespace,
			capacity_state,material_state,material_root,binding_json,process_drain_json
			FROM pool_process_holds WHERE hold_id='retained'`).
			Scan(&revision, &generation, &worker, &scope, &capacity, &material, &root, &storedBinding, &drain)
		if err != nil || revision != 7 || generation != offer.Grant.Generation || worker != old.WorkerID ||
			scope != e.NativeScopeID || capacity != "held" || material != "held" || root != s.root+"/held-worktree" ||
			string(storedBinding) != string(binding) || drain != `{"state":"unknown"}` {
			t.Errorf("old hold changed: revision=%d generation=%d worker=%q scope=%q capacity=%q material=%q root=%q err=%v",
				revision, generation, worker, scope, capacity, material, root, err)
		}
		columns, _, _ := readFleetWorker(t, s, old.WorkerSession)
		if columns.scope.String != e.NativeScopeID || columns.revision.V != e.Revision || columns.admission.String != "fenced" {
			t.Errorf("original session binding changed: %+v", columns)
		}
	}
	snapshot, change := scopeChangeEvidence(e)
	if err := s.OnScopeChanged(t.Context(), snapshot, change); err != nil {
		t.Fatalf("observe changed native scope: %v", err)
	}
	current := enrollmentFromStore(t, s, e.WorkerID)
	next := successorEnrollment(e, change.PresentedScopeID)
	next.Capacity = 1
	pending := mustStageEnrollment(t, s, current, next)
	assertActiveSelector(t, s, e.EnrollRequest, current.Revision)
	assertHold(t)
	oldProof := fleetssh.ReadinessResult{ScopeID: e.NativeScopeID, Build: next.ExpectedBuild}
	_, err = s.CompleteEnrollmentProof(t.Context(), pending, oldProof, nil)
	requireFleetRefusal(t, err, "FLEET_ENROLLMENT_MISMATCH")
	assertActiveSelector(t, s, e.EnrollRequest, current.Revision)
	assertHold(t)
	pending = mustStageEnrollment(t, s, current, next)
	proof := fleetssh.ReadinessResult{ScopeID: next.NativeScopeID, Build: next.ExpectedBuild}
	if _, err := s.CompleteEnrollmentProof(t.Context(), pending, proof, nil); err != nil {
		t.Fatalf("promote re-enrollment with successor proof: %v", err)
	}
	assertActiveSelector(t, s, next, pending.Revision)
	assertHold(t)
	var sessions, grants int
	if err := s.db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM pool_workers),
		(SELECT count(*) FROM pool_grants)`).Scan(&sessions, &grants); err != nil || sessions != 1 || grants != 1 {
		t.Errorf("readiness created a registration or grant: sessions=%d grants=%d err=%v", sessions, grants, err)
	}
	successor := old
	successor.SessionInstance, successor.Capacity = "fresh-instance", next.Capacity
	successor.Fleet = &FleetRegistration{EnrollmentID: e.EnrollmentID, Revision: pending.Revision,
		AuthorityEpoch: pending.Base.AuthorityEpoch, NativeScopeID: next.NativeScopeID}
	registerPoolWorker(t, s, successor)
	work := enqueueFleetTestRun(t, s, "successor-work", successor.Engines[0])
	if got, err := s.AcquireNext(t.Context(), offerRequest(successor, "successor-poll")); !errors.Is(err, ErrUnavailable) || got.Run.RunID != "" {
		t.Errorf("successor bypassed original hold capacity debt: got run %q, err=%v", got.Run.RunID, err)
	}
	// A different worker can take the same eligible run, proving the debt
	// belongs to the original worker rather than to the queue entry.
	unrelated := testRegistration(s.root, "unrelated-worker", 1)
	unrelated.Engines = successor.Engines
	registerPoolWorker(t, s, unrelated)
	if got := mustOffer(t, s, unrelated, "unrelated-poll"); got.Run.RunID != work.RunID {
		t.Errorf("unrelated worker got run %q, want %q", got.Run.RunID, work.RunID)
	}
}
