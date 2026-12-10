package poolstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

func fleetEnrollmentFixture(t *testing.T) (*Store, Enrollment, Registration) {
	t.Helper()
	s := openPool(t, projectRoot(t), func() time.Time { return testTime })
	e, err := s.Enroll(t.Context(), enrollmentInput(t, s.root))
	if err != nil {
		t.Fatal(err)
	}
	reg := testRegistration(s.root, e.WorkerID, e.Capacity)
	reg.Engines = e.Engines
	reg.Fleet = &FleetRegistration{
		EnrollmentID: e.EnrollmentID, Revision: e.Revision, AuthorityEpoch: 1, NativeScopeID: e.NativeScopeID,
	}
	return s, e, reg
}

func requireFleetRefusal(t *testing.T, err error, code string) {
	t.Helper()
	var refusal *FleetRefusal
	if !errors.As(err, &refusal) || refusal.ErrorCode() != code {
		t.Errorf("got %v, want typed fleet refusal %s", err, code)
	}
}

func TestFleetRegisterPersistsBinding(t *testing.T) {
	s, _, reg := fleetEnrollmentFixture(t)
	registerPoolWorker(t, s, reg)
	columns, raw, version := readFleetWorker(t, s, reg.WorkerSession)
	want := storedFleetColumns{
		id:        sql.NullString{String: reg.Fleet.EnrollmentID, Valid: true},
		revision:  sql.Null[uint64]{V: reg.Fleet.Revision, Valid: true},
		epoch:     sql.Null[uint64]{V: reg.Fleet.AuthorityEpoch, Valid: true},
		scope:     sql.NullString{String: reg.Fleet.NativeScopeID, Valid: true},
		admission: sql.NullString{String: "open", Valid: true},
	}
	if columns != want {
		t.Errorf("fleet columns = %+v, want all five fields %+v", columns, want)
	}
	var receipt Registration
	if err := json.Unmarshal(raw, &receipt); err != nil || receipt.Fleet == nil || *receipt.Fleet != *reg.Fleet {
		t.Errorf("v%d worker-session receipt %s, want immutable binding %+v: %v", version, raw, *reg.Fleet, err)
	}
	if version < 1 || !json.Valid(raw) {
		t.Fatalf("invalid fleet receipt envelope v%d: %s", version, raw)
	}
	registerPoolWorker(t, s, reg)
	_, replay, replayVersion := readFleetWorker(t, s, reg.WorkerSession)
	if string(replay) != string(raw) || replayVersion != version {
		t.Errorf("fleet Register replay changed receipt from v%d %s to v%d %s", version, raw, replayVersion, replay)
	}
}

func TestFleetRegisterRejectsUnmatchedEnrollment(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		change     func(*testing.T, *Store, *Registration)
	}{
		{"unknown enrollment", "FLEET_ENROLLMENT_MISMATCH", func(_ *testing.T, _ *Store, reg *Registration) {
			reg.Fleet.EnrollmentID = "unknown"
		}},
		{"wrong worker", "FLEET_ENROLLMENT_MISMATCH", func(_ *testing.T, _ *Store, reg *Registration) {
			reg.WorkerID = "another-worker"
		}},
		{"stale revision", "FLEET_ENROLLMENT_MISMATCH", func(t *testing.T, s *Store, _ *Registration) {
			updateFleetFixture(t, s, `UPDATE pool_fleet_enrollments SET revision=revision+1`)
		}},
		{"wrong scope", "FLEET_ENROLLMENT_MISMATCH", func(_ *testing.T, _ *Store, reg *Registration) {
			reg.Fleet.NativeScopeID = strings.Repeat("b", 64)
		}},
		{"stale authority", "FLEET_ENROLLMENT_MISMATCH", func(t *testing.T, s *Store, _ *Registration) {
			updateFleetFixture(t, s, `UPDATE _pool_meta SET value='2' WHERE key='authority_epoch'`)
		}},
		{"revoked", "FLEET_ENROLLMENT_REVOKED", func(t *testing.T, s *Store, _ *Registration) {
			updateFleetFixture(t, s, `UPDATE pool_fleet_enrollments SET state='revoked',revoked_at=?`, timefmt.Format(testTime))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, reg := fleetEnrollmentFixture(t)
			tc.change(t, s, &reg)
			requireFleetRefusal(t, s.Register(t.Context(), reg), tc.code)
			var workers, anchors, receipts int
			err := s.db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM pool_workers),
				(SELECT count(*) FROM pool_runs),(SELECT count(*) FROM pool_operations)`).Scan(&workers, &anchors, &receipts)
			if err != nil || workers != 0 || anchors != 0 || receipts != 0 {
				t.Errorf("refused registration left %d workers, %d anchors, %d receipts: %v", workers, anchors, receipts, err)
			}
		})
	}
}

func TestFleetRegisterReplayRechecksAuthority(t *testing.T) {
	s, _, reg := fleetEnrollmentFixture(t)
	registerPoolWorker(t, s, reg)
	updateFleetFixture(t, s, `UPDATE _pool_meta SET value='2' WHERE key='authority_epoch'`)
	requireFleetRefusal(t, s.Register(t.Context(), reg), "FLEET_ENROLLMENT_MISMATCH")
}

func updateFleetFixture(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	result, err := s.db.ExecContext(t.Context(), query, args...)
	if err := requireChanged(result, err, ErrConflict); err != nil {
		t.Fatalf("seed committed fixture state: %v", err)
	}
}

// Seed an exact worker row and registration receipt so admission and renewal
// reds do not depend on the fleet Register implementation.
func seedFleetWorker(t *testing.T, s *Store, reg Registration, admission string) {
	t.Helper()
	legacy := reg
	legacy.Fleet = nil
	registerPoolWorker(t, s, legacy)
	updateFleetFixture(t, s, `UPDATE pool_workers SET enrollment_id=?,enrollment_revision=?,
		authority_epoch=?,native_scope_id=?,admission=? WHERE row_key=?`,
		reg.Fleet.EnrollmentID, reg.Fleet.Revision, reg.Fleet.AuthorityEpoch, reg.Fleet.NativeScopeID, admission, reg.rowKey())
	op, err := newOperation(reg.rowKey(), "worker-session", reg.SessionInstance, reg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	updateFleetFixture(t, s, `UPDATE pool_operations SET receipt=?,request_digest=?
		WHERE run_row=? AND kind='worker-session' AND op_key=?`, raw, op.digest, reg.rowKey(), reg.SessionInstance)
}

func TestFleetAdmissionCAS(t *testing.T) {
	for _, tc := range []struct {
		name, stored, from, to string
		revision               uint64
		want                   string
		refused                bool
	}{
		{"stale revision", "open", "open", "draining", 2, "open", true},
		{"stale state", "draining", "open", "draining", 1, "draining", true},
		{"backwards", "draining", "draining", "open", 1, "draining", true},
		{"reopen fenced", "fenced", "fenced", "open", 1, "fenced", true},
		{"skip draining", "open", "open", "fenced", 1, "open", true},
		{"start draining", "open", "open", "draining", 1, "draining", false},
		{"finish fencing", "draining", "draining", "fenced", 1, "fenced", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, reg := fleetEnrollmentFixture(t)
			seedFleetWorker(t, s, reg, tc.stored)
			err := s.TransitionAdmission(t.Context(), reg.WorkerSession, tc.revision, tc.from, tc.to)
			if tc.refused {
				requireFleetRefusal(t, err, "FLEET_ADMISSION_CONFLICT")
			} else if err != nil {
				t.Errorf("transition %s → %s: %v", tc.from, tc.to, err)
			}
			var got string
			if err := s.db.QueryRowContext(t.Context(), `SELECT admission FROM pool_workers WHERE row_key=?`,
				reg.rowKey()).Scan(&got); err != nil || got != tc.want {
				t.Errorf("stored admission = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestFleetAcquireNextRefusesNonOpenSession(t *testing.T) {
	for _, admission := range []string{"draining", "fenced"} {
		t.Run(admission, func(t *testing.T) {
			s, _, reg := fleetEnrollmentFixture(t)
			seedFleetWorker(t, s, reg, "open")
			enqueueFleetTestRun(t, s, "offered", reg.Engines[0])
			existing := mustOffer(t, s, reg, "original-poll")
			pending := enqueueFleetTestRun(t, s, "pending", reg.Engines[0])
			updateFleetFixture(t, s, `UPDATE pool_workers SET admission=? WHERE row_key=?`, admission, reg.rowKey())
			for _, key := range []string{"fresh-poll", "original-poll"} {
				offer, err := s.AcquireNext(t.Context(), offerRequest(reg, key))
				if !errors.Is(err, ErrUnavailable) || offer.Grant != (Grant{}) || offer.Run.RunID != "" || offer.ExecutionID != "" {
					t.Errorf("%s %s returned run %q, grant generation %d and error %v, want unavailable with zero offer",
						admission, key, offer.Run.RunID, offer.Grant.Generation, err)
				}
			}
			var status string
			var grants, receipts int
			err := s.db.QueryRowContext(t.Context(), `SELECT status,
				(SELECT count(*) FROM pool_grants WHERE run_id=?),
				(SELECT count(*) FROM pool_operations WHERE run_row=? AND kind='worker-offer' AND op_key='fresh-poll')
				FROM pool_runs WHERE row_key=?`, pending.RunID, reg.rowKey(), pending.RowKey).Scan(&status, &grants, &receipts)
			if err != nil || status != "pending" || grants != 0 || receipts != 0 {
				t.Errorf("refused poll left status=%q, grants=%d, receipts=%d: %v", status, grants, receipts, err)
			}
			assertFleetGrantUnchanged(t, s, existing.Grant)
		})
	}
}

func assertFleetGrantUnchanged(t *testing.T, s *Store, want Grant) {
	t.Helper()
	if got, err := s.GetGrant(t.Context(), want.RunID, want.Generation); err != nil || got != want {
		t.Errorf("grant changed: got generation %d with expiry %q and retirement %q, want generation %d with expiry %q and retirement %q, err=%v",
			got.Generation, got.ExpiresAt, got.RetiredAt, want.Generation, want.ExpiresAt, want.RetiredAt, err)
	}
}

func TestFleetDrainingRenewUsesExactGrant(t *testing.T) {
	s, _, draining := fleetEnrollmentFixture(t)
	open := draining
	open.SessionInstance = "other-instance"
	seedFleetWorker(t, s, draining, "draining")
	seedFleetWorker(t, s, open, "open")
	makeGrant := func(reg Registration, id string) Grant {
		run := enqueueRun(t, s, id)
		return acquireGrant(t, s, AcquireRequest{
			RunID: run.RunID, WorkerID: reg.WorkerID, SessionInstance: reg.SessionInstance,
			OperationKey: "existing", TTL: time.Minute,
		})
	}
	own, foreign := makeGrant(draining, "owned"), makeGrant(open, "foreign")
	req := RenewRequest{GrantIdentity: own.GrantIdentity, Session: &draining.WorkerSession, OperationKey: "renew", TTL: 2 * time.Minute}
	renewal, err := s.Renew(t.Context(), req)
	if err != nil || renewal.GrantIdentity != own.GrantIdentity || renewal.ExpiresAt != timefmt.Format(testTime.Add(req.TTL)) {
		t.Fatalf("draining owner's renewal expiry=%q err=%v", renewal.ExpiresAt, err)
	}
	own.ExpiresAt = renewal.ExpiresAt
	for _, tc := range []struct {
		name   string
		mutate func(*GrantIdentity)
	}{
		{"run", func(id *GrantIdentity) { id.RunID = foreign.RunID }},
		{"attempt", func(id *GrantIdentity) { id.Attempt++ }},
		{"generation", func(id *GrantIdentity) { id.Generation++ }},
		{"acquisition token", func(id *GrantIdentity) { id.LeaseToken = "other-token" }},
		{"claimed instance", func(id *GrantIdentity) { id.SessionInstance = open.SessionInstance }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := RenewRequest{GrantIdentity: own.GrantIdentity, Session: &draining.WorkerSession, OperationKey: tc.name, TTL: 3 * time.Minute}
			tc.mutate(&req.GrantIdentity)
			if _, err := s.Renew(t.Context(), req); !errors.Is(err, ErrStaleGrant) {
				t.Errorf("inexact grant fence: %v, want ErrStaleGrant", err)
			}
			assertFleetGrantUnchanged(t, s, own)
			assertFleetGrantUnchanged(t, s, foreign)
		})
	}
	t.Run("foreign instance", func(t *testing.T) {
		req.GrantIdentity = foreign.GrantIdentity
		if _, err := s.Renew(t.Context(), req); !errors.Is(err, ErrStaleGrant) {
			t.Errorf("draining caller with foreign grant credentials: %v, want ErrStaleGrant", err)
		}
		assertFleetGrantUnchanged(t, s, foreign)
	})
}

func TestFleetFencedRenewRefusesFreshAndReplay(t *testing.T) {
	for _, entry := range []string{"Renew", "RenewExecution"} {
		t.Run(entry, func(t *testing.T) {
			s, _, reg := fleetEnrollmentFixture(t)
			seedFleetWorker(t, s, reg, "open")
			var grant Grant
			var renew func(string, time.Duration) (Renewal, error)
			if entry == "Renew" {
				run := enqueueRun(t, s, "legacy")
				grant = acquireGrant(t, s, AcquireRequest{RunID: run.RunID, WorkerID: reg.WorkerID,
					SessionInstance: reg.SessionInstance, OperationKey: "existing", TTL: time.Minute})
				renew = func(key string, ttl time.Duration) (Renewal, error) {
					return s.Renew(t.Context(), RenewRequest{GrantIdentity: grant.GrantIdentity, Session: &reg.WorkerSession, OperationKey: key, TTL: ttl})
				}
			} else {
				enqueueFleetTestRun(t, s, "routed", reg.Engines[0])
				offer := mustOffer(t, s, reg, "existing")
				grant = offer.Grant
				ref := offer.ExecutionRef(s.root)
				renew = func(key string, ttl time.Duration) (Renewal, error) {
					return s.RenewExecution(t.Context(), ref, key, ttl)
				}
			}
			initial, err := renew("original-renew", 2*time.Minute)
			if err != nil {
				t.Fatalf("open session positive control: %v", err)
			}
			grant.ExpiresAt = initial.ExpiresAt
			updateFleetFixture(t, s, `UPDATE pool_workers SET admission='fenced' WHERE row_key=?`, reg.rowKey())
			for _, attempt := range []struct {
				key string
				ttl time.Duration
			}{{"original-renew", 2 * time.Minute}, {"fresh-renew", 3 * time.Minute}} {
				got, err := renew(attempt.key, attempt.ttl)
				if !errors.Is(err, ErrStaleGrant) || got != (Renewal{}) {
					t.Errorf("fenced session %s returned expiry %q, %v, want ErrStaleGrant and zero renewal", attempt.key, got.ExpiresAt, err)
				}
				assertFleetGrantUnchanged(t, s, grant)
			}
		})
	}
}
