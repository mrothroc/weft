package poolstore

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/fleetssh"
)

func revokeRequest(e Enrollment) RevokeRequest {
	return RevokeRequest{ProjectRoot: e.ProjectRoot, WorkerID: e.WorkerID, ExpectedRevision: e.Revision, UpdatedBy: "operator-2"}
}

// otherFleetWorker enrolls a second worker with an open session and a live grant.
func otherFleetWorker(t *testing.T, s *Store, e Enrollment, template Registration) (Registration, Offer) {
	t.Helper()
	req := e.EnrollRequest
	req.EnrollmentID, req.WorkerID = "other-enrollment", "other-worker"
	if _, err := s.Enroll(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	other := template
	other.WorkerID, other.SessionInstance = req.WorkerID, "other-instance"
	binding := *template.Fleet
	binding.EnrollmentID = req.EnrollmentID
	other.Fleet = &binding
	seedFleetWorker(t, s, other, "open")
	enqueueFleetTestRun(t, s, "other-run", other.Engines[0])
	return other, mustOffer(t, s, other, "other-poll")
}

func TestFleetRevokeLeavesNoLeaseAuthority(t *testing.T) {
	s, e, live := fleetEnrollmentFixture(t)
	idle := live
	idle.SessionInstance = "idle-instance"
	seedFleetWorker(t, s, live, "open")
	seedFleetWorker(t, s, idle, "open")
	enqueueFleetTestRun(t, s, "revoked-run", live.Engines[0])
	offer := mustOffer(t, s, live, "live-poll")
	other, otherOffer := otherFleetWorker(t, s, e, live)

	receipt, err := s.Revoke(t.Context(), revokeRequest(e))
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	want := RevokeReceipt{
		EnrollmentID: e.EnrollmentID, WorkerID: e.WorkerID, Revision: e.Revision + 1,
		AuthorizedKeyFingerprints: []string{e.IdentityFingerprint},
		FencedSessions:            []string{idle.SessionInstance, live.SessionInstance},
		RevokedAt:                 timefmt.Format(testTime),
	}
	if !reflect.DeepEqual(receipt, want) {
		t.Errorf("revoke receipt = %+v, want %+v", receipt, want)
	}
	reopened := openPool(t, s.root, s.now)
	record := enrollmentFromStore(t, reopened, e.WorkerID)
	if record.State != "revoked" || record.Revision != e.Revision+1 || record.RevokedAt == nil ||
		*record.RevokedAt != want.RevokedAt || record.UpdatedBy != "operator-2" {
		t.Errorf("revoked record = %+v", record)
	}
	for _, reg := range []Registration{live, idle} {
		columns, _, _ := readFleetWorker(t, reopened, reg.WorkerSession)
		if columns.admission.String != "fenced" || columns.revision.V != e.Revision {
			t.Errorf("session %s after revoke = %+v, want fenced with its immutable revision", reg.SessionInstance, columns)
		}
	}

	// Acquire, renew and settle all refuse the revoked enrollment's sessions.
	enqueueFleetTestRun(t, reopened, "after-revoke", live.Engines[0])
	_, err = reopened.AcquireNext(t.Context(), offerRequest(live, "after-revoke-poll"))
	requireFleetRefusal(t, err, "FLEET_ENROLLMENT_REVOKED")
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("acquire after revoke = %v, want ErrUnavailable", err)
	}
	ref := offer.ExecutionRef(s.root)
	_, err = reopened.RenewExecution(t.Context(), ref, "after-revoke-renew", 2*time.Minute)
	requireFleetRefusal(t, err, "FLEET_ENROLLMENT_REVOKED")
	if !errors.Is(err, ErrStaleGrant) {
		t.Errorf("renew after revoke = %v, want ErrStaleGrant", err)
	}
	assertFleetGrantUnchanged(t, reopened, offer.Grant)
	// The approved design (AC2') keeps settlement rules for existing grants:
	// the revoked session still acknowledges and settles the grant it holds.
	if err := reopened.AckExecution(t.Context(), ref); err != nil {
		t.Errorf("acknowledgement of an existing grant after revoke: %v", err)
	}
	if got, err := reopened.SettleTerminal(t.Context(), TerminalRequest{ExecutionRef: ref, Kind: TerminalComplete, OperationKey: "after-revoke-finish"}); err != nil ||
		got.Status != "completed" || got.Generation != offer.Grant.Generation {
		t.Errorf("terminal settlement of an existing grant after revoke = %+v, %v", got, err)
	}
	fresh := live
	fresh.SessionInstance = "fresh-instance"
	requireFleetRefusal(t, reopened.Register(t.Context(), fresh), "FLEET_ENROLLMENT_REVOKED")

	// The second worker keeps full lease authority.
	if columns, _, _ := readFleetWorker(t, reopened, other.WorkerSession); columns.admission.String != "open" {
		t.Errorf("unrelated session after revoke = %+v, want open", columns)
	}
	otherRef := otherOffer.ExecutionRef(s.root)
	if _, err := reopened.RenewExecution(t.Context(), otherRef, "other-renew", 2*time.Minute); err != nil {
		t.Errorf("unrelated renewal after revoke: %v", err)
	}
	if got, err := reopened.SettleTerminal(t.Context(), TerminalRequest{ExecutionRef: otherRef, Kind: TerminalComplete, OperationKey: "other-finish"}); err != nil || got.Status != "completed" {
		t.Errorf("unrelated settlement after revoke: %+v, %v", got, err)
	}
	// The run the revoked session could not take is still offered to others.
	if got, err := reopened.AcquireNext(t.Context(), offerRequest(other, "other-next-poll")); err != nil || got.Run.RunID != "after-revoke" {
		t.Errorf("unrelated acquire after revoke: %+v, %v", got.Run, err)
	}
}

func TestFleetRevokeReceiptAndReplay(t *testing.T) {
	s, e, live := fleetEnrollmentFixture(t)
	seedFleetWorker(t, s, live, "draining")
	receipt, err := s.Revoke(t.Context(), revokeRequest(e))
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := json.Marshal([2]string{e.ProjectRoot, e.EnrollmentID})
	if err != nil {
		t.Fatal(err)
	}
	var row, key, status string
	var raw []byte
	err = s.db.QueryRowContext(t.Context(), `SELECT o.run_row,o.op_key,o.receipt,r.status
		FROM pool_operations o JOIN pool_runs r ON r.row_key=o.run_row WHERE o.kind='fleet-revoke'`).Scan(&row, &key, &raw, &status)
	wantRow := fmt.Sprintf("pool-worker-session/fleet-enrollment/%x", sha256.Sum256(anchor))
	var stored RevokeReceipt
	if err != nil || row != wantRow || key != fmt.Sprint(e.Revision) || status != "archived_identity_required" ||
		json.Unmarshal(raw, &stored) != nil || !reflect.DeepEqual(stored, receipt) {
		t.Fatalf("stored revoke receipt row=%q key=%q status=%q receipt=%s err=%v", row, key, status, raw, err)
	}
	reopened := openPool(t, s.root, func() time.Time { return testTime.Add(time.Hour) })
	replay, err := reopened.Revoke(t.Context(), revokeRequest(e))
	if err != nil || !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("revoke replay = %+v, %v, want %+v", replay, err, receipt)
	}
	if record := enrollmentFromStore(t, reopened, e.WorkerID); record.Revision != e.Revision+1 {
		t.Errorf("replay advanced the revision to %d", record.Revision)
	}
	changed := revokeRequest(e)
	changed.UpdatedBy = "someone-else"
	_, err = reopened.Revoke(t.Context(), changed)
	if !errors.Is(err, ErrConflict) {
		t.Errorf("revoke replay with a different request = %v, want ErrConflict", err)
	}
}

func TestFleetRevokeChecksExpectedRevision(t *testing.T) {
	s, e, live := fleetEnrollmentFixture(t)
	seedFleetWorker(t, s, live, "open")
	for _, req := range []RevokeRequest{
		{ProjectRoot: e.ProjectRoot, WorkerID: e.WorkerID, ExpectedRevision: e.Revision + 1, UpdatedBy: "operator"},
		{ProjectRoot: e.ProjectRoot, WorkerID: "unknown-worker", ExpectedRevision: e.Revision, UpdatedBy: "operator"},
	} {
		_, err := s.Revoke(t.Context(), req)
		requireFleetRefusal(t, err, "FLEET_ENROLLMENT_MISMATCH")
	}
	_, err := s.Revoke(t.Context(), RevokeRequest{ProjectRoot: e.ProjectRoot, WorkerID: e.WorkerID, ExpectedRevision: e.Revision})
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("revoke without operator = %v, want ErrInvalid", err)
	}
	if record := enrollmentFromStore(t, s, e.WorkerID); record.State != "active" || record.Revision != e.Revision {
		t.Errorf("refused revoke changed the record: %+v", record)
	}
	if columns, _, _ := readFleetWorker(t, s, live.WorkerSession); columns.admission.String != "open" {
		t.Errorf("refused revoke fenced a session: %+v", columns)
	}
	if _, err := s.Revoke(t.Context(), revokeRequest(e)); err != nil {
		t.Fatal(err)
	}
	revoked := enrollmentFromStore(t, s, e.WorkerID)
	_, err = s.Revoke(t.Context(), revokeRequest(revoked))
	requireFleetRefusal(t, err, "FLEET_ENROLLMENT_REVOKED")
}

func TestFleetRevokeClearsRotationCandidate(t *testing.T) {
	s, e, _ := fleetEnrollmentFixture(t)
	next := successorEnrollment(e, e.NativeScopeID)
	pending := mustStageEnrollment(t, s, e, next)
	receipt, err := s.Revoke(t.Context(), revokeRequest(e))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{e.IdentityFingerprint, next.IdentityFingerprint}; !reflect.DeepEqual(receipt.AuthorizedKeyFingerprints, want) {
		t.Errorf("revoke of a rotating enrollment reports keys %v, want %v", receipt.AuthorizedKeyFingerprints, want)
	}
	var candidates int
	if err := s.db.QueryRowContext(t.Context(), `SELECT count(*) FROM pool_fleet_enrollments
		WHERE candidate_identity_file IS NOT NULL`).Scan(&candidates); err != nil || candidates != 0 {
		t.Errorf("revoke left %d rotation candidates: %v", candidates, err)
	}
	proof := fleetssh.ReadinessResult{ScopeID: next.NativeScopeID, Build: next.ExpectedBuild}
	_, err = s.CompleteEnrollmentProof(t.Context(), pending, proof, nil)
	requireFleetRefusal(t, err, "FLEET_ENROLLMENT_MISMATCH")
	if record := enrollmentFromStore(t, s, e.WorkerID); record.State != "revoked" {
		t.Errorf("late rotation proof after revoke changed state to %q", record.State)
	}
}

func TestFleetPendingRotationResumesStagedCandidate(t *testing.T) {
	s, e, _ := fleetEnrollmentFixture(t)
	fence := EnrollmentFence{e.ProjectRoot, e.EnrollmentID, e.Revision, 1}
	_, err := s.PendingRotation(t.Context(), fence)
	requireFleetRefusal(t, err, "FLEET_ENROLLMENT_MISMATCH")
	next := successorEnrollment(e, e.NativeScopeID)
	staged := mustStageEnrollment(t, s, e, next)
	pending, err := openPool(t, s.root, s.now).PendingRotation(t.Context(), fence)
	if err != nil || !reflect.DeepEqual(pending, staged) {
		t.Fatalf("pending rotation = %+v, %v, want %+v", pending, err, staged)
	}
	if err := s.AbortEnrollmentProof(t.Context(), pending); err != nil {
		t.Fatalf("abort resumed candidate: %v", err)
	}
	assertActiveSelector(t, s, e.EnrollRequest, e.Revision)
}

func TestFleetActivationRequiresMatchingProof(t *testing.T) {
	s := openPool(t, projectRoot(t), func() time.Time { return testTime })
	req := enrollmentInput(t, s.root)
	epoch, err := s.AuthorityEpoch(t.Context())
	if err != nil || epoch != 1 {
		t.Fatalf("authority epoch = %d, %v, want 1", epoch, err)
	}
	for _, proof := range []fleetssh.ReadinessResult{
		{},
		{ScopeID: req.NativeScopeID, Build: "other-build"},
		{ScopeID: strings.Repeat("c", 64), Build: req.ExpectedBuild},
	} {
		_, err := s.Activate(t.Context(), req, proof)
		requireFleetRefusal(t, err, "FLEET_ENROLLMENT_MISMATCH")
	}
	if records, err := s.List(t.Context(), s.root); err != nil || len(records) != 0 {
		t.Fatalf("refused activation committed %d records: %v", len(records), err)
	}
	record, err := s.Activate(t.Context(), req, fleetssh.ReadinessResult{ScopeID: req.NativeScopeID, Build: req.ExpectedBuild})
	if err != nil || record.State != "active" || record.Revision != 1 {
		t.Fatalf("activation with matching proof = %+v, %v", record, err)
	}
	var raw []byte
	var status string
	if err := s.db.QueryRowContext(t.Context(), `SELECT o.receipt,r.status FROM pool_operations o
		JOIN pool_runs r ON r.row_key=o.run_row WHERE o.kind='fleet-activate' AND o.op_key='1'`).Scan(&raw, &status); err != nil {
		t.Fatalf("activation wrote no receipt: %v", err)
	}
	var receipt ActivationReceipt
	want := ActivationReceipt{
		EnrollmentID: req.EnrollmentID, WorkerID: req.WorkerID, Revision: 1, ProvenScope: req.NativeScopeID,
		ProvenBuild: req.ExpectedBuild, HostKeyFingerprints: req.HostKeyFingerprints,
		IdentityFingerprint: req.IdentityFingerprint, ActivatedAt: record.CreatedAt,
	}
	if json.Unmarshal(raw, &receipt) != nil || !reflect.DeepEqual(receipt, want) || status != "archived_identity_required" {
		t.Errorf("activation receipt = %s (%s), want %+v", raw, status, want)
	}
	_, err = s.Activate(t.Context(), req, fleetssh.ReadinessResult{ScopeID: req.NativeScopeID, Build: req.ExpectedBuild})
	if !errors.Is(err, ErrConflict) {
		t.Errorf("second activation = %v, want ErrConflict", err)
	}
}
