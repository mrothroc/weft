package admissionstore

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
)

var ErrPreparationBusy = errors.New("unfinished dispatch preparation exists; reconcile its original identity")

// preparation is private control state. Tokens never enter public journal views.
type preparation struct {
	id, scope, key, kind, input, task, root, namespace, session, token, phase, run string
	begin                                                                          json.RawMessage
	beginDigest                                                                    string
}

func (preparation) String() string     { return "private dispatch preparation" }
func (p preparation) GoString() string { return p.String() }

func readPreparation(ctx context.Context, c journalTransaction, id string) (p preparation, err error) {
	err = c.QueryRowContext(ctx, `SELECT preparation_id,authority_scope,operation_key,operation_kind,input_digest,
 task_id,repo_root,namespace,session_ref,ownership_token,phase,bound_run_id,begin_request,begin_digest
 FROM dispatch_preparations WHERE preparation_id=?`, id).Scan(&p.id, &p.scope, &p.key, &p.kind, &p.input, &p.task, &p.root, &p.namespace, &p.session, &p.token, &p.phase, &p.run, &p.begin, &p.beginDigest)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return p, err
}

// PrepareSession commits intent before any reservation RPC. Same-ID replay is
// exact; a different unfinished intent cannot replace its uncertain predecessor.
func (s *Store) PrepareSession(ctx context.Context, scope, kind, key, input string, raw json.RawMessage, now time.Time) error {
	if err := validateKey(scope, kind, key, input); err != nil {
		return err
	}
	var request daemonproto.SchedulerDispatchPreparation
	var err error
	if kind == "scheduler" {
		request, err = daemonproto.DecodeSchedulerDispatchPreparation(raw)
	} else {
		var ordinary daemonproto.WorkSessionReserveParams
		ordinary, err = daemonproto.DecodeWorkSessionReserveParams(raw)
		request = daemonproto.SchedulerDispatchPreparation{Version: ordinary.Version, PreparationID: ordinary.PreparationID, ExpectedProviderNamespace: ordinary.ExpectedProviderNamespace, Begin: ordinary.Begin}
	}
	if err != nil {
		return err
	}
	if now.IsZero() || (kind != "scheduler" && request.Begin.ExecutionSource != kind) {
		return ErrConflict
	}
	decoded, digestErr := hex.DecodeString(input)
	if digestErr != nil || len(decoded) != 32 || strings.ToLower(input) != input {
		return ErrConflict
	}
	begin, err := json.Marshal(request.Begin)
	if err != nil {
		return ErrConflict
	}
	if kind == "scheduler" {
		// Preserve the complete typed capture for same-ID reservation recovery.
		// Ordinary historical rows retain their original begin-only encoding.
		begin = raw
	}
	return s.immediate(ctx, func(c *sql.Conn) error {
		if err := initialize(ctx, c, s.path); err != nil {
			return err
		}
		authority, err := readAuthority(ctx, c)
		if err != nil {
			return err
		}
		scoped := scopedAuthority(authority, scope, kind)
		if kind == "scheduler" {
			if _, err := schedulerCapacityForSelection(ctx, c, scoped, key, request.Scheduler); err != nil {
				return err
			}
		}
		p, err := readPreparation(ctx, c, request.PreparationID)
		if err == nil {
			if p.scope != scoped || p.key != key || p.kind != kind || p.input != input || p.namespace != request.ExpectedProviderNamespace || p.beginDigest != digest(begin) || string(p.begin) != string(begin) {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		var busy int
		if err = c.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_preparations WHERE authority_scope=? AND operation_key=? AND phase IN ('intent','reserved','release_pending')`, scoped, key).Scan(&busy); err != nil {
			return err
		}
		if busy != 0 {
			return ErrPreparationBusy
		}
		_, err = c.ExecContext(ctx, `INSERT INTO dispatch_preparations(preparation_id,authority_scope,operation_key,operation_kind,input_digest,task_id,repo_root,begin_request,begin_digest,namespace,phase,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,'intent',?,?)`, request.PreparationID, scoped, key, kind, input, request.Begin.TaskID, request.Begin.RepoRoot, begin, digest(begin), request.ExpectedProviderNamespace, timefmt.Format(now), timefmt.Format(now))
		return err
	})
}

func (s *Store) preparationUpdate(ctx context.Context, id string, now time.Time, fn func(*sql.Conn, preparation) error) error {
	if id == "" || now.IsZero() {
		return ErrConflict
	}
	// Updating an unknown preparation must not create a database or schema.
	db, err := s.open(ctx, false)
	if err != nil {
		return err
	}
	if err = db.Close(); err != nil {
		return err
	}
	return s.immediate(ctx, func(c *sql.Conn) error {
		p, err := readPreparation(ctx, c, id)
		if err != nil {
			return err
		}
		return fn(c, p)
	})
}

// RecordReservation saves only an exactly correlated grant. Replayed grants do
// not regress durable release intent, released tombstones or publication.
func (s *Store) RecordReservation(ctx context.Context, id string, raw json.RawMessage, now time.Time) error {
	r, err := daemonproto.DecodeWorkSessionReserveResult(raw)
	if err != nil {
		return err
	}
	if r.PreparationID != id {
		return ErrConflict
	}
	return s.preparationUpdate(ctx, id, now, func(c *sql.Conn, p preparation) error {
		if r.ProviderNamespace != p.namespace {
			return dispatcherrors.ErrNamespace
		}
		if p.session != "" {
			if p.session != r.SessionID || p.token != r.OwnershipToken {
				return ErrConflict
			}
		}
		if p.phase == "published" {
			if r.State == "released" || (r.State != "reserved" && (r.RunID == nil || *r.RunID != p.run)) {
				return ErrConflict
			}
			return nil
		}
		if r.State == "bound" || r.State == "transferred" || r.State == "abandoned" {
			return ErrRecovery
		}
		if p.phase == "released" {
			return nil
		}
		phase := p.phase
		if r.State == "released" {
			phase = "released"
		} else if phase == "intent" {
			phase = "reserved"
		}
		_, err := c.ExecContext(ctx, `UPDATE dispatch_preparations SET session_ref=?,ownership_token=?,phase=?,updated_at=? WHERE preparation_id=?`, r.SessionID, r.OwnershipToken, phase, timefmt.Format(now), id)
		return err
	})
}

func (s *Store) RequestPreparationRelease(ctx context.Context, id string, now time.Time) error {
	return s.preparationUpdate(ctx, id, now, func(c *sql.Conn, p preparation) error {
		if p.phase == "published" {
			return ErrConflict
		}
		if p.phase == "released" || p.phase == "release_pending" {
			return nil
		}
		_, err := c.ExecContext(ctx, `UPDATE dispatch_preparations SET phase='release_pending',updated_at=? WHERE preparation_id=?`, timefmt.Format(now), id)
		return err
	})
}

func (s *Store) RecordPreparationRelease(ctx context.Context, id string, raw json.RawMessage, now time.Time) error {
	r, err := daemonproto.DecodeWorkSessionReleaseResult(raw)
	if err != nil {
		return err
	}
	if r.PreparationID != id {
		return ErrConflict
	}
	return s.preparationUpdate(ctx, id, now, func(c *sql.Conn, p preparation) error {
		if p.namespace != r.ProviderNamespace {
			return dispatcherrors.ErrNamespace
		}
		if p.session == "" || p.token == "" || p.session != r.SessionID || (p.phase != "release_pending" && p.phase != "released") {
			return ErrConflict
		}
		if p.phase == "released" {
			return nil
		}
		_, err := c.ExecContext(ctx, `UPDATE dispatch_preparations SET phase='released',updated_at=? WHERE preparation_id=?`, timefmt.Format(now), id)
		return err
	})
}

// PublishPreparation shares Resolve's writer: neither run nor attachment can
// survive alone. This is the only publication route for receipt-managed runs.
func (s *Store) PublishPreparation(ctx context.Context, c Candidate, id, escalationID string, mint func() string) (Record, bool, error) {
	if id == "" || (c.Placement != "" && c.Placement != "pool") || ((c.Kind == "enqueue" || c.Kind == "scheduler") && escalationID != "") || (c.Kind == "redispatch" && escalationID == "") {
		return Record{}, false, ErrConflict
	}
	return s.resolve(ctx, c, id, escalationID, mint)
}

func publishPreparation(ctx context.Context, c *sql.Conn, r Record, id, escalationID string) error {
	p, err := readPreparation(ctx, c, id)
	if err != nil {
		return err
	}
	if p.phase != "reserved" || p.session != r.SessionRef || p.scope != r.Scope || p.key != r.Key || p.kind != r.Kind || p.input != r.Digest {
		return ErrConflict
	}
	authority, err := readAuthority(ctx, c)
	if err != nil {
		return err
	}
	binding := daemonproto.DispatchLifecycleBinding{AuthorityID: authority, Scope: r.Scope, AdmissionKey: r.Key, ProviderAdmissionKey: r.ProviderAdmissionKey, RunID: r.Run.RunID, InputDigest: r.Digest, TaskID: p.task, EscalationID: escalationID, SessionID: p.session, PreparationID: p.id, RepoRoot: p.root}
	// Reuse the wire validator even for a locally constructed binding.
	raw, err := json.Marshal(daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: binding, Generation: "1", ClaimID: "validation", OwnershipToken: p.token, ExpectedProviderNamespace: p.namespace})
	if err != nil {
		return ErrConflict
	}
	if _, err = daemonproto.DecodeDispatchLifecycleOpenParams(raw); err != nil {
		return ErrConflict
	}
	v, err := loadSubmission(ctx, c, r)
	if err != nil {
		return err
	}
	v.Provider = &providerCandidate{Version: 1, Binding: binding, Namespace: p.namespace}
	request, err := decodePreparationRequest(p.id, p.namespace, p.begin)
	if err != nil {
		return err
	}
	begin := request.Begin
	if marker := begin.Metadata["settlement_contract"]; marker != "" {
		if r.Kind != "redispatch" || marker != daemonproto.DispatchSettlementContract || begin.Metadata["escalation_id"] != escalationID || !daemonproto.ValidLifecycleID(begin.Metadata["escalation_revision"]) {
			return ErrConflict
		}
		v.Provider.Settlement = &SettlementControl{Version: 1, Mode: ProviderSettlementOrigin, Namespace: p.namespace, Revision: begin.Metadata["escalation_revision"]}
	}
	v.Namespace = p.namespace
	if err = saveSubmission(ctx, c, r, v); err != nil {
		return err
	}
	result, err := c.ExecContext(ctx, `UPDATE dispatch_preparations SET phase='published',bound_run_id=?,updated_at=? WHERE preparation_id=? AND phase='reserved'`, r.Run.RunID, timefmt.Format(time.Now()), id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}

func verifyPublishedPreparation(ctx context.Context, c *sql.Conn, r Record, id, escalationID string) error {
	p, err := readPreparation(ctx, c, id)
	if err != nil {
		return err
	}
	v, err := loadSubmission(ctx, c, r)
	if err != nil {
		return err
	}
	if p.phase != "published" || p.run != r.Run.RunID || p.scope != r.Scope || p.key != r.Key || p.kind != r.Kind || p.input != r.Digest || p.session != r.SessionRef || v.Provider == nil || v.Provider.Binding.PreparationID != id || v.Provider.Binding.EscalationID != escalationID {
		return ErrConflict
	}
	return nil
}
