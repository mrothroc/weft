package admissionstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
	"wefthq.dev/weft/internal/daemon/placement"
)

var (
	ErrLegacy        = errors.New("legacy admission requires operator inspection; automatic replay refused")
	ErrRejected      = errors.New("admission rejected terminally")
	ErrAccepted      = errors.New("admission already accepted")
	ErrRecovery      = errors.New("occurrence needs operator recovery; use weft dispatch-recovery")
	ErrDedupRequired = errors.New("submission retry requires provider dedup attestation")
)

const DedupContract = "same-key-same-digest-retained-v1"

type Effect struct {
	ID, Digest, State, Origin string
	Generation                int64
	Command                   json.RawMessage
	AcknowledgedAt            string
}
type submissionControl struct {
	RefusalDigest string `json:",omitempty"`
	Outcome       string
	Sealed        bool
	Effects       map[string]Effect
	Generation    int64
	RecoveryID    string
	Provider      *providerCandidate   `json:",omitempty"`
	Named         *NamedPlacementState `json:",omitempty"`
}

type providerCandidate struct {
	Settlement         *SettlementControl `json:",omitempty"`
	Version            int
	Binding            daemonproto.DispatchLifecycleBinding
	Namespace          string
	AcceptanceEffectID string                                `json:",omitempty"`
	RequestDigest      string                                `json:",omitempty"`
	AcceptanceDigest   string                                `json:",omitempty"`
	AcceptedReceipt    *daemonproto.DispatchLifecycleReceipt `json:",omitempty"`
}
type Submission struct {
	submissionControl
	Contract, Namespace, Mode string
	Request                   json.RawMessage
}
type Invocation struct {
	Token, Namespace string
	Request          json.RawMessage
	Run              executor.RunAdmission
}

func (s Submission) Compensated() bool {
	if s.Provider != nil && (s.Effects["seal_rejected"].State != "ack" || s.Effects["reopen"].State == "intent") {
		return false
	}
	return s.Sealed && s.Effects["abandon"].State == "ack" && (s.Effects["reopen"].State != "ack" || s.Effects["restore"].State == "ack")
}
func digest(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }
func enroll(ctx context.Context, c *sql.Conn, r Record) error {
	state, _ := json.Marshal(submissionControl{Effects: map[string]Effect{}})
	_, err := c.ExecContext(ctx, `INSERT INTO dispatch_enqueue_submissions(run_id,authority_scope,operation_key,operation_kind,input_digest,session_ref,provider_admission_key,state) VALUES(?,?,?,?,?,?,?,?)`, r.Run.RunID, r.Scope, r.Key, r.Kind, r.Digest, r.SessionRef, r.ProviderAdmissionKey, state)
	return err
}
func loadSubmission(ctx context.Context, c journalTransaction, r Record) (Submission, error) {
	var v Submission
	var raw, request []byte
	var version string
	if err := c.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='submission_schema_version'").Scan(&version); errors.Is(err, sql.ErrNoRows) {
		return v, ErrLegacy
	} else if err != nil {
		return v, err
	}
	if version != "1" {
		return v, ErrConflict
	}
	err := c.QueryRowContext(ctx, `SELECT contract,namespace,namespace_mode,request,state FROM dispatch_enqueue_submissions WHERE run_id=? AND authority_scope=? AND operation_key=? AND operation_kind=? AND input_digest=? AND session_ref=? AND provider_admission_key=?`, r.Run.RunID, r.Scope, r.Key, r.Kind, r.Digest, r.SessionRef, r.ProviderAdmissionKey).Scan(&v.Contract, &v.Namespace, &v.Mode, &request, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrLegacy
	}
	if err != nil {
		return v, err
	}
	v.Request = request
	if err = json.Unmarshal(raw, &v.submissionControl); err != nil {
		return v, err
	}
	if v.RefusalDigest != "" && (!daemonproto.ValidLifecycleDigest(v.RefusalDigest) || v.Outcome != "rejected" || !v.Sealed || len(v.Effects) != 0 || v.RecoveryID != "" || v.Named != nil || v.Provider != nil && v.Provider.AcceptedReceipt != nil) {
		return v, ErrConflict
	}
	if v.Effects == nil {
		v.Effects = map[string]Effect{}
	}
	return v, nil
}
func saveSubmission(ctx context.Context, c journalTransaction, r Record, v Submission) error {
	raw, err := json.Marshal(v.submissionControl)
	if err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, "UPDATE dispatch_enqueue_submissions SET contract=?,namespace=?,namespace_mode=?,request=?,state=? WHERE run_id=?", v.Contract, v.Namespace, v.Mode, []byte(v.Request), raw, r.Run.RunID)
	return err
}
func current(ctx context.Context, c journalTransaction, r Record) error {
	return currentPlacement(ctx, c, r, "pool")
}

func currentSubmission(ctx context.Context, c journalTransaction, r Record) error {
	if r.Run.Placement != "" && placement.Named(r.Run.Placement) {
		return currentPlacement(ctx, c, r, r.Run.Placement)
	}
	return current(ctx, c, r)
}

func currentPlacement(ctx context.Context, c journalTransaction, r Record, placement string) error {
	got, err := readRecord(ctx, c, r.Scope, r.Key, r.Digest)
	if err != nil {
		return err
	}
	if got.Run.RunID != r.Run.RunID || got.SessionRef != r.SessionRef || got.ProviderAdmissionKey != r.ProviderAdmissionKey || got.Kind != r.Kind || got.Run.Placement != placement {
		return ErrConflict
	}
	return nil
}
func (s *Store) ReadSubmission(ctx context.Context, r Record) (v Submission, err error) {
	db, err := s.open(ctx, false)
	if err != nil {
		return v, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	c, err := db.Conn(ctx)
	if err != nil {
		return v, err
	}
	defer func() { err = errors.Join(err, c.Close()) }()
	return loadSubmission(ctx, c, r)
}
func aggregate(ctx context.Context, c *sql.Conn, r Record, v *Submission) error {
	if v.RefusalDigest != "" {
		return ErrRejected
	}
	if v.Provider != nil && v.Provider.AcceptedReceipt != nil {
		v.Outcome = "accepted"
		v.Sealed = false
		return nil
	}
	rows, err := c.QueryContext(ctx, "SELECT outcome FROM dispatch_enqueue_attempts WHERE run_id=?", r.Run.RunID)
	if err != nil {
		return err
	}
	accepted, uncertain, total := false, false, 0
	for rows.Next() {
		var result string
		if err = rows.Scan(&result); err != nil {
			break
		}
		total++
		accepted = accepted || result == "accepted"
		uncertain = uncertain || result == "pending" || result == "unknown"
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	switch {
	case accepted:
		v.Outcome = "accepted"
	case uncertain:
		v.Outcome = "unknown"
	case total > 0:
		v.Outcome = "rejected"
		v.Sealed = true
	}
	return nil
}
func (s *Store) BeginSubmission(ctx context.Context, r Record, contract, namespace string, now time.Time, build func(executor.RunAdmission) ([]byte, error)) (a Invocation, err error) {
	return s.beginSubmission(ctx, r, contract, namespace, now, build, nil, nil)
}
func (s *Store) beginSubmission(ctx context.Context, r Record, contract, namespace string, now time.Time, build func(executor.RunAdmission) ([]byte, error), epoch *daemonproto.DispatchLifecycleReadParams, envelope *hostproto.EnqueueParams) (a Invocation, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		if err := currentSubmission(ctx, c, r); err != nil {
			return err
		}
		v, err := loadSubmission(ctx, c, r)
		if err != nil {
			return err
		}
		if v.Provider != nil && epoch == nil {
			return ErrRecovery
		}
		if epoch != nil {
			v, err = s.checkProviderEpoch(ctx, c, r, *epoch)
			if err != nil {
				return err
			}
			if contract != DedupContract {
				return ErrDedupRequired
			}
			if namespace != v.Provider.Namespace {
				return dispatcherrors.ErrNamespace
			}
		}
		if v.RecoveryID != "" || v.Generation != r.ObservedRecoveryGeneration {
			return ErrRecovery
		}
		if v.Sealed {
			return ErrRejected
		}
		if v.Outcome == "accepted" {
			return ErrAccepted
		}
		if err = checkSession(ctx, c, r.Key, r.SessionRef, r.Run.RunID); err != nil {
			return err
		}
		if r.Kind == "redispatch" && v.Effects["reopen"].State != "ack" {
			return ErrRecovery
		}
		if v.Mode != "" {
			if contract != DedupContract || namespace == "" || v.Mode != "attested" {
				return ErrDedupRequired
			}
			if contract != v.Contract || namespace != v.Namespace {
				return dispatcherrors.ErrNamespace
			}
		} else {
			v.Mode = "unattested"
			if contract == DedupContract {
				if namespace == "" {
					return dispatcherrors.ErrNamespace
				}
				v.Mode = "attested"
				v.Contract = contract
				v.Namespace = namespace
			}
		}
		run := r.Run
		var stamp string
		if now.IsZero() {
			return errors.New("dispatch time required")
		}
		if err = c.QueryRowContext(ctx, "UPDATE dispatch_admissions SET dispatched_at=COALESCE(dispatched_at,?) WHERE run_id=? RETURNING dispatched_at", timefmt.Format(now), r.Run.RunID).Scan(&stamp); err != nil {
			return err
		}
		run.DispatchedAt, err = timefmt.Parse(stamp)
		if err != nil {
			return err
		}
		if len(v.Request) == 0 {
			if build == nil {
				return ErrConflict
			}
			v.Request, err = build(run)
			if err != nil {
				return err
			}
		}
		if epoch != nil {
			if v.Provider.AcceptanceEffectID == "" {
				v.Provider.AcceptanceEffectID = uuid.NewString()
				v.Provider.RequestDigest, err = daemonproto.DispatchRequestDigest(v.Request)
				if err != nil {
					return err
				}
				v.Provider.AcceptanceDigest, err = daemonproto.DispatchAcceptanceDigest(v.Provider.Binding, v.Provider.RequestDigest)
				if err != nil {
					return err
				}
			}
			p, err := readPreparation(ctx, c, v.Provider.Binding.PreparationID)
			if err != nil {
				return err
			}
			binding, handle := v.Provider.Binding, epoch.Handle
			*envelope = hostproto.EnqueueParams{RunContractVersion: 1, AvailableExecutors: []string{}, Request: append([]byte(nil), v.Request...), ExpectedDedupNamespaceID: v.Namespace, LifecycleBinding: &binding, LifecycleHandle: &handle, AcceptanceEffectID: v.Provider.AcceptanceEffectID, RequestDigest: v.Provider.RequestDigest, SessionOwnershipToken: p.token}
			raw, err := json.Marshal(envelope)
			if err != nil {
				return ErrConflict
			}
			if _, err = hostproto.DecodeGuardedEnqueueParams(raw); err != nil {
				return err
			}
		}
		a = Invocation{Token: uuid.NewString(), Namespace: v.Namespace, Request: append([]byte(nil), v.Request...), Run: run}
		if _, err = c.ExecContext(ctx, "INSERT INTO dispatch_enqueue_attempts VALUES(?,?,?,'pending')", a.Token, r.Run.RunID, digest(append([]byte(v.Namespace), v.Request...))); err != nil {
			return err
		}
		return saveSubmission(ctx, c, r, v)
	})
	return a, err
}
func (s *Store) FinishSubmission(ctx context.Context, r Record, token, result string) (v Submission, err error) {
	return s.finishSubmission(ctx, r, token, result, nil, nil)
}
func (s *Store) finishSubmission(ctx context.Context, r Record, token, result string, epoch *daemonproto.DispatchLifecycleReadParams, namedAcceptance json.RawMessage) (v Submission, err error) {
	if result != "accepted" && result != "rejected" && result != "unknown" {
		return v, ErrConflict
	}
	named := placement.Named(r.Run.Placement)
	if (len(namedAcceptance) != 0) != (named && result == "accepted") {
		return v, ErrConflict
	}

	err = s.immediate(ctx, func(c *sql.Conn) error {
		if err := currentSubmission(ctx, c, r); err != nil {
			return err
		}
		var err error
		v, err = loadSubmission(ctx, c, r)
		if err != nil {
			return err
		}
		if v.Provider != nil && epoch == nil || v.Generation != r.ObservedRecoveryGeneration {
			return ErrRecovery
		}
		if epoch != nil {
			v, err = s.checkProviderEpoch(ctx, c, r, *epoch)
			if err != nil {
				return err
			}
			if result == "accepted" && v.Provider.AcceptedReceipt == nil {
				return ErrConflict
			}
		}
		var old string
		if err := c.QueryRowContext(ctx, "SELECT outcome FROM dispatch_enqueue_attempts WHERE token=? AND run_id=?", token, r.Run.RunID).Scan(&old); err != nil {
			return err
		}
		if old != "pending" && old != result {
			return ErrConflict
		}
		if v.RecoveryID != "" {
			return ErrRecovery
		}
		if _, err = c.ExecContext(ctx, "UPDATE dispatch_enqueue_attempts SET outcome=? WHERE token=? AND run_id=?", result, token, r.Run.RunID); err != nil {
			return err
		}
		if err = aggregate(ctx, c, r, &v); err != nil {
			return err
		}
		if named && result == "accepted" && v.Named == nil {
			v.Named = &NamedPlacementState{AcceptedResult: namedAcceptance}
		}
		return saveSubmission(ctx, c, r, v)
	})
	return v, err
}
func (s *Store) SealUnused(ctx context.Context, r Record) (sealed bool, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		if err := current(ctx, c, r); err != nil {
			return err
		}
		v, err := loadSubmission(ctx, c, r)
		if err != nil {
			return err
		}
		if v.Provider != nil {
			return ErrRecovery
		}
		if v.RecoveryID != "" || v.Generation != r.ObservedRecoveryGeneration {
			return ErrRecovery
		}
		if err = aggregate(ctx, c, r, &v); err != nil {
			return err
		}
		if v.Outcome == "accepted" || v.Outcome == "unknown" {
			return nil
		}
		if v.Outcome == "" && len(v.Effects) > 0 {
			return nil
		}
		v.Sealed = true
		v.Outcome = "rejected"
		sealed = true
		return saveSubmission(ctx, c, r, v)
	})
	return sealed, err
}
