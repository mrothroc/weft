package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/escalation"
)

const atomicResolutionOrigin = "atomic_local_v1"

func atomicResolutionCommand(id, answer, actor string) ([]byte, error) {
	return json.Marshal(struct {
		Version                     int
		EscalationID, Answer, Actor string
	}{1, id, answer, actor})
}

// AtomicResolutionAcknowledged verifies immutable local evidence without
// requiring a current mutation collaborator. Operator acknowledgements remain
// authoritative after explicit recovery completes; active recovery still blocks.
func (s *Store) AtomicResolutionAcknowledged(ctx context.Context, r Record, id, answer, actor string) (acknowledged bool, err error) {
	db, err := s.open(ctx, false)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, err
	}
	defer func() {
		rollback := tx.Rollback()
		if rollback != nil && !errors.Is(rollback, sql.ErrTxDone) {
			err = errors.Join(err, rollback)
		}
	}()
	v, _, err := providerControl(ctx, tx, r)
	if err != nil {
		return false, err
	}
	if r.Kind != "redispatch" || v.Outcome != "accepted" || v.Sealed || id != v.Provider.Binding.EscalationID {
		return false, ErrConflict
	}
	e, ok := v.Effects["resolve"]
	if !ok || e.State != "ack" {
		return false, nil
	}
	command, err := atomicResolutionCommand(id, answer, actor)
	if err != nil {
		return false, ErrConflict
	}
	if e.ID == "" || e.Digest != digest(command) || string(e.Command) != string(command) {
		return false, ErrConflict
	}
	if (e.Origin != atomicResolutionOrigin && e.Origin != "operator") || e.Generation > r.ObservedRecoveryGeneration {
		return false, ErrRecovery
	}
	return true, nil
}

// CheckDatabasePath checks the collaborator before opening its settlement
// transaction. The borrowed transaction is independently checked by AckEffectInTx.
func (s *Store) CheckDatabasePath(path string) error {
	if !filepath.IsAbs(path) || !filepath.IsAbs(s.path) {
		return ErrConflict
	}
	one, err := os.Stat(s.path)
	if err != nil {
		return ErrConflict
	}
	two, err := os.Stat(path)
	if err != nil || !os.SameFile(one, two) {
		return ErrConflict
	}
	return nil
}

func (s *Store) checkProviderEpoch(ctx context.Context, c journalTransaction, r Record, epoch daemonproto.DispatchLifecycleReadParams) (Submission, error) {
	raw, err := json.Marshal(epoch)
	if err != nil {
		return Submission{}, ErrConflict
	}
	if _, err = daemonproto.DecodeDispatchLifecycleReadParams(raw); err != nil {
		return Submission{}, ErrConflict
	}
	v, p, err := providerControl(ctx, c, r)
	if err != nil {
		return v, err
	}
	if epoch.Binding != v.Provider.Binding || epoch.ExpectedProviderNamespace != p.namespace {
		return v, ErrConflict
	}
	generation, err := strconv.ParseInt(epoch.Handle.Generation, 10, 64)
	if err != nil {
		return v, ErrConflict
	}
	binding, err := json.Marshal(epoch.Binding)
	if err != nil {
		return v, ErrConflict
	}
	var count int
	err = c.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_provider_handles WHERE authority_scope=? AND operation_key=? AND generation=? AND claim_id=? AND run_id=? AND token=? AND namespace=? AND binding_digest=?`, r.Scope, r.Key, generation, epoch.Handle.ClaimID, r.Run.RunID, epoch.Handle.Token, p.namespace, digest(binding)).Scan(&count)
	if err != nil {
		return v, err
	}
	if count != 1 {
		return v, ErrConflict
	}
	return v, nil
}

// GrantAtomicResolution freezes a local effect before resolution. Only intents
// issued for this atomic protocol are retryable: a legacy uncertain resolve
// cannot be reinterpreted as a rolled-back transaction.
func (s *Store) GrantAtomicResolution(ctx context.Context, r Record, epoch daemonproto.DispatchLifecycleReadParams, id, answer, actor string) (effect Effect, own bool, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		v, err := s.checkProviderEpoch(ctx, c, r, epoch)
		if err != nil {
			return err
		}
		if r.Kind != "redispatch" || v.Outcome != "accepted" || v.Sealed || id == "" || id != v.Provider.Binding.EscalationID {
			return ErrConflict
		}
		command, err := atomicResolutionCommand(id, answer, actor)
		if err != nil {
			return ErrConflict
		}
		if old, ok := v.Effects["resolve"]; ok {
			if old.Origin != atomicResolutionOrigin || old.Generation != r.ObservedRecoveryGeneration {
				return ErrRecovery
			}
			if old.Digest != digest(command) || string(old.Command) != string(command) {
				return ErrConflict
			}
			if old.State != "intent" && old.State != "ack" {
				return ErrConflict
			}
			effect = old
			own = old.State == "intent"
			return nil
		}
		effect = Effect{ID: uuid.NewString(), Digest: digest(command), Command: command, State: "intent", Origin: atomicResolutionOrigin, Generation: r.ObservedRecoveryGeneration}
		own = true
		v.Effects["resolve"] = effect
		return saveSubmission(ctx, c, r, v)
	})
	if err != nil {
		return Effect{}, false, err
	}
	return effect, own, nil
}

// AckEffectInTx owns only journal SQL. The escalation owner commits or rolls back
// this acknowledgement with its own write; opening a journal connection here
// would break atomicity and deadlock the single-writer database.
func (s *Store) AckEffectInTx(ctx context.Context, tx *sql.Tx, r Record, epoch daemonproto.DispatchLifecycleReadParams, id, commandDigest string) error {
	if tx == nil {
		return ErrConflict
	}
	var path string
	if err := tx.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		return err
	}
	if err := s.CheckDatabasePath(path); err != nil {
		return err
	}
	// Upgrade the borrowed transaction before reading its fence. A stale
	// snapshot fails closed; never retry its acknowledgment on another handle.
	if _, err := tx.ExecContext(ctx, "UPDATE _dispatch_admission_meta SET value=value WHERE 0"); err != nil {
		return err
	}
	if err := escalation.CheckMaintenanceWriter(ctx, tx); err != nil {
		return err
	}
	v, err := s.checkProviderEpoch(ctx, tx, r, epoch)
	if err != nil {
		return err
	}
	if r.Kind != "redispatch" || v.Outcome != "accepted" || v.Sealed {
		return ErrConflict
	}
	e, ok := v.Effects["resolve"]
	if !ok || e.ID != id || e.Digest != commandDigest || digest(e.Command) != commandDigest {
		return ErrConflict
	}
	if e.Origin != atomicResolutionOrigin || e.Generation != r.ObservedRecoveryGeneration {
		return ErrRecovery
	}
	if e.State == "ack" {
		return nil
	}
	if e.State != "intent" {
		return ErrConflict
	}
	e.State = "ack"
	e.AcknowledgedAt = timefmt.Format(time.Now())
	v.Effects["resolve"] = e
	return saveSubmission(ctx, tx, r, v)
}
