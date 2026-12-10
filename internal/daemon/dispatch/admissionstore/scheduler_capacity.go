package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

var (
	ErrSchedulerCapacity        = errors.New("scheduler outstanding capacity exhausted")
	ErrSchedulerCapacityRetired = errors.New("scheduler reservation is permanently retired")
	ErrSchedulerCapacityFence   = errors.New("scheduler capacity binding or revision changed")
)

const schedulerCapacitySchemaVersion = "1"

const schedulerCapacitySchema = `
CREATE TABLE IF NOT EXISTS dispatch_scheduler_capacity (
 reservation_id TEXT PRIMARY KEY,
 provider_namespace TEXT NOT NULL, repo_root TEXT NOT NULL, producer_id TEXT NOT NULL,
 request_digest TEXT NOT NULL, frozen_request BLOB NOT NULL,
 occurrence_id TEXT, authority_scope TEXT, operation_key TEXT,
 provider_admission_key TEXT, run_id TEXT,
 lease_receipt BLOB, state TEXT NOT NULL,
 revision INTEGER NOT NULL CHECK(revision>0),
 settlement BLOB, settlement_digest TEXT, retired_at TEXT,
 CHECK(state IN ('reserved','lease_send_intent','selected','candidate','submitted','recovery','retired')),
 CHECK((state='retired')=(retired_at IS NOT NULL)),
 CHECK((retired_at IS NOT NULL)=(settlement IS NOT NULL AND settlement_digest IS NOT NULL)),
 CHECK((authority_scope IS NULL)=(operation_key IS NULL)),
 CHECK((run_id IS NULL)=(provider_admission_key IS NULL)),
 CHECK(occurrence_id IS NULL OR lease_receipt IS NOT NULL)
);
CREATE UNIQUE INDEX IF NOT EXISTS dispatch_scheduler_capacity_active_occurrence
 ON dispatch_scheduler_capacity(provider_namespace,repo_root,occurrence_id)
 WHERE occurrence_id IS NOT NULL AND retired_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS dispatch_scheduler_capacity_active_admission
 ON dispatch_scheduler_capacity(authority_scope,operation_key)
 WHERE authority_scope IS NOT NULL AND retired_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS dispatch_scheduler_capacity_run
 ON dispatch_scheduler_capacity(run_id) WHERE run_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS dispatch_scheduler_capacity_outstanding
 ON dispatch_scheduler_capacity(repo_root,reservation_id) WHERE retired_at IS NULL;
CREATE TRIGGER IF NOT EXISTS dispatch_scheduler_capacity_retired_immutable
 BEFORE UPDATE ON dispatch_scheduler_capacity WHEN OLD.retired_at IS NOT NULL
 BEGIN SELECT RAISE(ABORT,'retired scheduler capacity is immutable'); END;
CREATE TRIGGER IF NOT EXISTS dispatch_scheduler_capacity_retain_history
 BEFORE DELETE ON dispatch_scheduler_capacity
 BEGIN SELECT RAISE(ABORT,'scheduler capacity history is retained'); END;
`

// SchedulerCapacityRecord is journal evidence, not a quota ticket reusable
// after retirement. Every transition is fenced by reservation and revision.
type SchedulerCapacityRecord struct {
	Request              daemonproto.SchedulerLeaseParams
	Revision             int64
	State                string
	OccurrenceID         string
	Scope                string
	Key                  string
	ProviderAdmissionKey string
	RunID                string
	LeaseReceipt         *daemonproto.SchedulerLeaseResult
	Settlement           *SchedulerCapacitySettlement
	SettlementDigest     string
	RetiredAt            *time.Time
}

// SchedulerCapacitySettlement carries correlated provider evidence. Nil fields,
// transport failure, elapsed time and absent records never prove retirement.
type SchedulerCapacitySettlement struct {
	Resolved *daemonproto.SchedulerLeaseResult          `json:"resolved,omitempty"`
	Negative *daemonproto.SchedulerLeaseResult          `json:"negative,omitempty"`
	Released *daemonproto.SchedulerAcquisitionAckResult `json:"released,omitempty"`
	Terminal *daemonproto.SchedulerDispatchObservation  `json:"terminal,omitempty"`
	Rejected *SchedulerRejectionProof                   `json:"rejected,omitempty"`
}

const capacityColumns = `frozen_request,revision,state,COALESCE(occurrence_id,''),COALESCE(authority_scope,''),COALESCE(operation_key,''),COALESCE(provider_admission_key,''),COALESCE(run_id,''),lease_receipt,settlement,COALESCE(settlement_digest,''),retired_at`

func readSchedulerCapacity(ctx context.Context, c journalTransaction, id string) (r SchedulerCapacityRecord, err error) {
	var request, lease, settlement []byte
	var retired sql.NullString
	err = c.QueryRowContext(ctx, "SELECT "+capacityColumns+" FROM dispatch_scheduler_capacity WHERE reservation_id=?", id).Scan(&request, &r.Revision, &r.State, &r.OccurrenceID, &r.Scope, &r.Key, &r.ProviderAdmissionKey, &r.RunID, &lease, &settlement, &r.SettlementDigest, &retired)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	r.Request, err = daemonproto.DecodeSchedulerLeaseParams(request)
	if err != nil || r.Request.Version != 2 || r.Request.ReservationID != id {
		return r, ErrSchedulerCapacityFence
	}
	if len(lease) > 0 {
		value, e := daemonproto.DecodeSchedulerLeaseResult(lease)
		if e != nil {
			return r, e
		}
		r.LeaseReceipt = &value
	}
	if len(settlement) > 0 {
		var value SchedulerCapacitySettlement
		if err = json.Unmarshal(settlement, &value); err != nil {
			return r, err
		}
		r.Settlement = &value
	}
	if retired.Valid {
		at, e := timefmt.Parse(retired.String)
		if e != nil {
			return r, e
		}
		r.RetiredAt = &at
	}
	return r, nil
}
func initializeSchedulerCapacity(ctx context.Context, c *sql.Conn) error {
	var version string
	err := c.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='scheduler_capacity_schema_version'").Scan(&version)
	fresh := errors.Is(err, sql.ErrNoRows)
	if !fresh && err != nil {
		return err
	}
	if !fresh && version != schedulerCapacitySchemaVersion {
		return ErrConflict
	}
	if fresh {
		if _, err = c.ExecContext(ctx, schedulerCapacitySchema); err != nil {
			return err
		}
	}
	if err = validateSchedulerCapacitySchema(ctx, c, schedulerCapacitySchema); err != nil {
		return err
	}
	if fresh {
		_, err = c.ExecContext(ctx, "INSERT INTO _dispatch_admission_meta(key,value) VALUES('scheduler_capacity_schema_version',?)", schedulerCapacitySchemaVersion)
	}
	return err
}
func validateSchedulerCapacitySchema(ctx context.Context, c *sql.Conn, definition string) error {
	var err error
	// A marker is not permission to recreate a lost capacity table as empty.
	// Validate retained objects before any reader can count or admit new work.
	prefix, _, _ := strings.Cut(definition, "CREATE TRIGGER")
	var statements []string
	for _, statement := range strings.Split(prefix, ";") {
		if strings.TrimSpace(statement) != "" {
			statements = append(statements, statement)
		}
	}
	for _, trigger := range strings.Split(definition, "CREATE TRIGGER IF NOT EXISTS ")[1:] {
		statements = append(statements, "CREATE TRIGGER "+trigger)
	}
	for _, statement := range statements {
		normalized := strings.ReplaceAll(strings.TrimSpace(statement), " IF NOT EXISTS ", " ")
		normalized = strings.TrimSuffix(normalized, ";")
		fields := strings.Fields(normalized)
		kind, name := strings.ToLower(fields[1]), fields[2]
		if fields[1] == "UNIQUE" {
			kind, name = "index", fields[3]
		}
		var actual string
		err = c.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type=? AND name=?", kind, name).Scan(&actual)
		if errors.Is(err, sql.ErrNoRows) {
			// A missing retained object is a schema conflict. Any other read
			// failure, including the caller's deadline, keeps its own meaning.
			return errors.Join(ErrConflict, err)
		}
		if err != nil {
			return err
		}
		if strings.Join(strings.Fields(strings.TrimSuffix(actual, ";")), " ") != strings.Join(strings.Fields(normalized), " ") {
			return ErrConflict
		}
	}
	return err
}

// ReserveSchedulerCapacity counts every unretired root reservation, including
// unknown sends and recovery holds, under the same serialized journal writer.
func (s *Store) ReserveSchedulerCapacity(ctx context.Context, p daemonproto.SchedulerLeaseParams, limit int) (r SchedulerCapacityRecord, created bool, err error) {
	raw, e := json.Marshal(p)
	if e != nil {
		return r, false, e
	}
	p, e = daemonproto.DecodeSchedulerLeaseParams(raw)
	if e != nil || p.Version != 2 || p.Action != "acquire" || limit <= 0 {
		return r, false, ErrConflict
	}
	err = s.immediate(ctx, func(c *sql.Conn) error {
		if e := initialize(ctx, c, s.path); e != nil {
			return e
		}
		var e error
		r, e = readSchedulerCapacity(ctx, c, p.ReservationID)
		if e == nil {
			if !reflect.DeepEqual(r.Request, p) {
				return ErrSchedulerCapacityFence
			}
			if r.RetiredAt != nil {
				return ErrSchedulerCapacityRetired
			}
			return nil
		}
		if !errors.Is(e, ErrNotFound) {
			return e
		}
		var count int
		if e = c.QueryRowContext(ctx, "SELECT count(*) FROM dispatch_scheduler_capacity INDEXED BY dispatch_scheduler_capacity_outstanding WHERE repo_root=? AND retired_at IS NULL", p.RepoRoot).Scan(&count); e != nil {
			return e
		}
		if count >= limit {
			return ErrSchedulerCapacity
		}
		if _, e = c.ExecContext(ctx, `INSERT INTO dispatch_scheduler_capacity(reservation_id,provider_namespace,repo_root,producer_id,request_digest,frozen_request,state,revision) VALUES(?,?,?,?,?,?,'reserved',1)`, p.ReservationID, p.ProviderNamespace, p.RepoRoot, p.ProducerID, p.RequestDigest, raw); e != nil {
			return e
		}
		r, e = readSchedulerCapacity(ctx, c, p.ReservationID)
		created = e == nil
		return e
	})
	return r, created, err
}
func (s *Store) ReadSchedulerCapacity(ctx context.Context, id string) (r SchedulerCapacityRecord, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		if e := initialize(ctx, c, s.path); e != nil {
			return e
		}
		var e error
		r, e = readSchedulerCapacity(ctx, c, id)
		return e
	})
	return r, err
}
func (s *Store) CountSchedulerCapacity(ctx context.Context, root string) (count int, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		if e := initialize(ctx, c, s.path); e != nil {
			return e
		}
		return c.QueryRowContext(ctx, "SELECT count(*) FROM dispatch_scheduler_capacity INDEXED BY dispatch_scheduler_capacity_outstanding WHERE repo_root=? AND retired_at IS NULL", root).Scan(&count)
	})
	return count, err
}
func (s *Store) OutstandingSchedulerCapacity(ctx context.Context, root string) (records []SchedulerCapacityRecord, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		if e := initialize(ctx, c, s.path); e != nil {
			return e
		}
		rows, e := c.QueryContext(ctx, "SELECT reservation_id FROM dispatch_scheduler_capacity INDEXED BY dispatch_scheduler_capacity_outstanding WHERE repo_root=? AND retired_at IS NULL ORDER BY reservation_id", root)
		if e != nil {
			return e
		}
		var ids []string
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				break
			}
			ids = append(ids, id)
		}
		e = errors.Join(e, rows.Err(), rows.Close())
		if e != nil {
			return e
		}
		for _, id := range ids {
			r, e := readSchedulerCapacity(ctx, c, id)
			if e != nil {
				return e
			}
			records = append(records, r)
		}
		return nil
	})
	return records, err
}
func capacityExpected(current, expected SchedulerCapacityRecord) bool {
	return reflect.DeepEqual(current, expected) && current.RetiredAt == nil
}
func (s *Store) MarkSchedulerLeaseIntent(ctx context.Context, expected SchedulerCapacityRecord) (r SchedulerCapacityRecord, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		var e error
		r, e = readSchedulerCapacity(ctx, c, expected.Request.ReservationID)
		if e != nil {
			return e
		}
		if !capacityExpected(r, expected) {
			return ErrSchedulerCapacityFence
		}
		if r.State == "lease_send_intent" {
			return nil
		}
		if r.State != "reserved" {
			return ErrSchedulerCapacityFence
		}
		_, e = c.ExecContext(ctx, "UPDATE dispatch_scheduler_capacity SET state='lease_send_intent',revision=revision+1 WHERE reservation_id=? AND revision=? AND retired_at IS NULL", r.Request.ReservationID, r.Revision)
		if e != nil {
			return e
		}
		r, e = readSchedulerCapacity(ctx, c, r.Request.ReservationID)
		return e
	})
	return r, err
}
func matchingLeaseReceipt(p daemonproto.SchedulerLeaseParams, value daemonproto.SchedulerLeaseResult) bool {
	raw, err := json.Marshal(value)
	if err != nil {
		return false
	}
	_, err = daemonproto.DecodeSchedulerLifecycleResponse(daemonproto.MethodSchedulerLease, p, raw)
	return err == nil
}

// AttachSchedulerOccurrence attaches only the still-counted R which received
// this grant. Active-only uniqueness retains every retired predecessor row.
func (s *Store) AttachSchedulerOccurrence(ctx context.Context, expected SchedulerCapacityRecord, scope string, receipt daemonproto.SchedulerLeaseResult) (r SchedulerCapacityRecord, err error) {
	if scope == "" || receipt.State != "granted" || !matchingLeaseReceipt(expected.Request, receipt) {
		return r, ErrSchedulerCapacityFence
	}
	raw, e := json.Marshal(receipt)
	if e != nil {
		return r, e
	}
	err = s.immediate(ctx, func(c *sql.Conn) error {
		var e error
		r, e = readSchedulerCapacity(ctx, c, expected.Request.ReservationID)
		if e != nil {
			return e
		}
		authority, e := readAuthority(ctx, c)
		if e != nil {
			return e
		}
		boundScope := scopedAuthority(authority, scope, "scheduler")
		if r.RetiredAt == nil && r.Scope == boundScope && r.Key == receipt.AdmissionKey && r.LeaseReceipt != nil && reflect.DeepEqual(*r.LeaseReceipt, receipt) {
			return nil
		}
		if !capacityExpected(r, expected) || (r.State != "reserved" && r.State != "lease_send_intent") {
			return ErrSchedulerCapacityFence
		}
		_, e = c.ExecContext(ctx, `UPDATE dispatch_scheduler_capacity SET occurrence_id=?,authority_scope=?,operation_key=?,lease_receipt=?,state='selected',revision=revision+1 WHERE reservation_id=? AND revision=? AND retired_at IS NULL`, receipt.OccurrenceID, boundScope, receipt.AdmissionKey, raw, r.Request.ReservationID, r.Revision)
		if e != nil {
			return e
		}
		r, e = readSchedulerCapacity(ctx, c, r.Request.ReservationID)
		return e
	})
	return r, err
}
func validCapacitySettlement(ctx context.Context, c *sql.Conn, r SchedulerCapacityRecord, proof SchedulerCapacitySettlement) bool {
	count := 0
	for _, yes := range []bool{proof.Negative != nil, proof.Released != nil, proof.Terminal != nil, proof.Rejected != nil, proof.Resolved != nil} {
		if yes {
			count++
		}
	}
	if count != 1 {
		return false
	}
	if negative := proof.Negative; negative != nil {
		return r.LeaseReceipt == nil && r.RunID == "" && negative.State == "sealed_no_grant" && matchingLeaseReceipt(r.Request, *negative)
	}
	if rejected := proof.Rejected; rejected != nil {
		return validSchedulerRejectedCapacity(ctx, c, r, *rejected)
	}
	if resolved := proof.Resolved; resolved != nil {
		if resolved.State != "granted" || resolved.GrantState != "released" || !matchingLeaseReceipt(r.Request, *resolved) || r.LeaseReceipt == nil || !reflect.DeepEqual(resolved.Grant, r.LeaseReceipt.Grant) {
			return false
		}
		return safeReleasedSchedulerCapacity(ctx, c, r)
	}
	if release := proof.Released; release != nil {
		raw, e := json.Marshal(release)
		if e != nil {
			return false
		}
		if _, e = daemonproto.DecodeSchedulerAcquisitionAckResult(raw); e != nil || release.Operation != daemonproto.MethodSchedulerNack || release.Result != "revoked" || r.LeaseReceipt == nil || r.LeaseReceipt.Grant == nil || release.Acquisition != r.LeaseReceipt.Grant.Acquisition {
			return false
		}
		return safeReleasedSchedulerCapacity(ctx, c, r)
	}
	o := proof.Terminal
	expectedState := ""
	switch o.Outcome {
	case "complete":
		expectedState = "complete"
	case "fail":
		expectedState = "failed"
	case "escalate":
		expectedState = "escalated"
	case "cancel":
		expectedState = "cancelled"
	default:
		return false
	}
	if o.RecoveryHold != "" || o.Identity.Run.RunID != r.RunID || o.Identity.ProviderAdmissionKey != r.ProviderAdmissionKey || o.Identity.AdmissionKey != r.Key || o.Identity.OccurrenceID != r.OccurrenceID || o.Identity.ProviderNamespace != r.Request.ProviderNamespace || o.Identity.RepoRoot != r.Request.RepoRoot || !o.Identity.Accepted || o.Identity.State != expectedState {
		return false
	}

	envelope := daemonproto.SchedulerDispatchReconcileResult{Version: 1, ProviderNamespace: r.Request.ProviderNamespace, RepoRoot: r.Request.RepoRoot, Observations: []daemonproto.SchedulerDispatchObservation{*o}, Complete: true}
	raw, e := json.Marshal(envelope)
	if e != nil {
		return false
	}
	_, e = daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
	return e == nil
}

// RetireSchedulerCapacity never locates a successor by occurrence/key. Exact
// retired replay returns immutable history with no SQL writes or decrements.
func (s *Store) RetireSchedulerCapacity(ctx context.Context, expected SchedulerCapacityRecord, proof SchedulerCapacitySettlement) (r SchedulerCapacityRecord, err error) {
	raw, e := json.Marshal(proof)
	if e != nil {
		return r, e
	}
	digest, e := daemonproto.DispatchRequestDigest(raw)
	if e != nil {
		return r, e
	}
	err = s.immediate(ctx, func(c *sql.Conn) error {
		var e error
		r, e = readSchedulerCapacity(ctx, c, expected.Request.ReservationID)
		if e != nil {
			return e
		}
		if r.RetiredAt != nil {
			if !reflect.DeepEqual(r.Request, expected.Request) || r.OccurrenceID != expected.OccurrenceID || r.Scope != expected.Scope || r.Key != expected.Key || r.RunID != expected.RunID || r.ProviderAdmissionKey != expected.ProviderAdmissionKey || !reflect.DeepEqual(r.LeaseReceipt, expected.LeaseReceipt) || r.SettlementDigest != digest || (r.Revision != expected.Revision && r.Revision != expected.Revision+1) {
				return ErrSchedulerCapacityFence
			}
			return nil
		}
		if !capacityExpected(r, expected) || !validCapacitySettlement(ctx, c, r, proof) {
			return ErrSchedulerCapacityFence
		}
		result, e := c.ExecContext(ctx, `UPDATE dispatch_scheduler_capacity SET state='retired',revision=revision+1,settlement=?,settlement_digest=?,retired_at=? WHERE reservation_id=? AND revision=? AND retired_at IS NULL`, raw, digest, timefmt.Format(time.Now().UTC()), r.Request.ReservationID, r.Revision)
		if e != nil {
			return e
		}
		affected, e := result.RowsAffected()
		if e != nil {
			return e
		}
		if affected != 1 {
			return ErrSchedulerCapacityFence
		}
		r, e = readSchedulerCapacity(ctx, c, r.Request.ReservationID)
		return e
	})
	return r, err
}

// SchedulerRejectionProof is retained journal evidence from a correlated scheduler projection.
type SchedulerRejectionProof struct {
	Snapshot daemonproto.DispatchLifecycleReadResult      `json:"snapshot"`
	Transfer daemonproto.SchedulerDispatchTransferReceipt `json:"transfer"`
}
