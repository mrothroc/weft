package adhoclease

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
)

const (
	BindingRecoveryGuidance   = "retained task binding: use weft adhoc recover-binding"
	BindingRecoveryIncomplete = "binding recovery incomplete: inspect or retry the recorded intent"
	bindingRecoveryAction     = "recover_task_binding"
)

type BindingRecoveryEntry struct {
	ID         string   `json:"binding_id"`
	Run        string   `json:"run_id"`
	Task       string   `json:"task_ref"`
	Attempt    uint64   `json:"attempt"`
	Generation string   `json:"generation"`
	Epoch      string   `json:"issuer_epoch"`
	Revision   uint64   `json:"binding_revision"`
	Phase      string   `json:"binding_phase"`
	GrantState string   `json:"grant_state"`
	Unresolved []string `json:"unresolved_operation_ids"`
	AuditID    *string  `json:"audit_operation_id"`
	AuditState *string  `json:"audit_state"`
	Digest     string   `json:"record_digest"`
	Reason     string   `json:"reason"`
	Command    []string `json:"command"`
}

type bindingRecoverySnapshot struct {
	BindingRecoveryEntry
	Token, Source, KeyID, HoldIntent         string
	HasHold, CloseIntent, GuardAbsent, Newer bool
	Owner, StoreID, ReservationID, Actor     string
	CurrentGeneration                        string
}

type bindingRecoveryReader interface {
	rowReader
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (r *ExistingIssuer) RetainedBindings(ctx context.Context, source string) (result []BindingRecoveryEntry, err error) {
	_, err = withContinuityValidation(ctx, continuityRequest{mode: continuityInspect, store: r.store, witness: r.store.continuity, existing: true, action: func(ctx context.Context, _ continuityHead) error {
		tx, err := r.store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		result, err = r.store.retainedBindings(ctx, tx, source)
		if err != nil {
			return err
		}
		return tx.Commit()
	}})
	return result, err
}

func (s *Store) retainedBindings(ctx context.Context, q bindingRecoveryReader, source string) ([]BindingRecoveryEntry, error) {
	rows, err := q.QueryContext(ctx, `SELECT b.binding_id FROM adhoc_task_bindings b JOIN adhoc_binding_epochs x USING(binding_id)
JOIN adhoc_grants g USING(lease_token) WHERE g.source_root=?
AND (b.phase<>'closed' OR x.guard_absent<>1 OR EXISTS(
SELECT 1 FROM adhoc_operations o WHERE o.lease_token=g.lease_token AND o.kind='reconcile' AND o.state IN ('pending','uncertain')))
ORDER BY g.run_id,b.binding_id`, source)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []BindingRecoveryEntry{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		row, err := s.retainedBinding(ctx, q, source, id)
		if err != nil {
			return nil, err
		}
		if row != nil {
			result = append(result, *row)
		}
	}
	return result, rows.Err()
}

// RetainedBinding inspects the exact binding after dispatch cleanup.
func (s *Store) RetainedBinding(ctx context.Context, source, id string) (row *BindingRecoveryEntry, err error) {
	_, err = withContinuityValidation(ctx, continuityRequest{mode: continuityInspect, store: s, witness: s.continuity, existing: true, action: func(ctx context.Context, _ continuityHead) error {
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		row, err = s.retainedBinding(ctx, tx, source, id)
		if err != nil {
			return err
		}
		return tx.Commit()
	}})
	return row, err
}

func (s *Store) retainedBinding(ctx context.Context, q bindingRecoveryReader, source, id string) (*BindingRecoveryEntry, error) {
	row, err := s.bindingSnapshot(ctx, q, id, source)
	if err != nil {
		return nil, err
	}
	audit, intent, state, err := s.bindingAudit(ctx, q, row)
	if err != nil {
		return nil, err
	}
	row.Reason = BindingRecoveryGuidance
	digest, reason := row.Digest, "<reason>"
	if state != "" {
		row.AuditID, row.AuditState = &audit.ID, &state
		if state != "confirmed" {
			row.Reason = BindingRecoveryIncomplete
			digest, reason = intent.ExpectedRecord, "<original reason>"
		}
	}
	if row.Phase == "closed" && row.GuardAbsent && (state == "" || state == "confirmed") {
		return nil, nil
	}
	row.Command = []string{"weft", "adhoc", "recover-binding", id, "--root", source, "--expected-record", digest, "--reason", reason}
	if intent.AcceptUnprovenDrain {
		row.Command = append(row.Command, "--accept-unproven-drain", "--expected-revision", strconv.FormatUint(intent.ExpectedRevision, 10))
	}
	return &row.BindingRecoveryEntry, nil
}

func (s *Store) bindingSnapshot(ctx context.Context, q bindingRecoveryReader, id, source string) (row bindingRecoverySnapshot, err error) {
	row.ID, row.Source = id, source
	row.Unresolved = []string{}
	err = q.QueryRowContext(ctx, `SELECT g.run_id,b.task_ref,g.attempt,g.generation,x.epoch,x.revision,b.phase,g.state,b.lease_token,
e.key_id,x.hold_intent IS NOT NULL,COALESCE(x.hold_intent,''),x.close_intent,x.guard_absent,
EXISTS(SELECT 1 FROM adhoc_grants newer WHERE newer.run_id=g.run_id AND newer.attempt>g.attempt),
b.plugin_owner,b.plugin_store_id,b.reservation_id,b.actor_id,n.generation_counter
FROM adhoc_task_bindings b JOIN adhoc_binding_epochs x USING(binding_id)
JOIN adhoc_grants g USING(lease_token) JOIN adhoc_run_epochs n USING(run_id) JOIN adhoc_issuer_epochs e ON e.epoch=x.epoch
WHERE b.binding_id=? AND g.source_root=?`, id, source).
		Scan(&row.Run, &row.Task, &row.Attempt, &row.Generation, &row.Epoch, &row.Revision, &row.Phase, &row.GrantState, &row.Token,
			&row.KeyID, &row.HasHold, &row.HoldIntent, &row.CloseIntent, &row.GuardAbsent, &row.Newer,
			&row.Owner, &row.StoreID, &row.ReservationID, &row.Actor, &row.CurrentGeneration)
	if errors.Is(err, sql.ErrNoRows) {
		return row, ErrBindingNotFound
	}
	if err != nil {
		return row, err
	}
	row.Digest, err = bindingSnapshotDigest(ctx, q, &row)
	return row, err
}

func bindingSnapshotDigest(ctx context.Context, q bindingRecoveryReader, record *bindingRecoverySnapshot) (string, error) {
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	if err := encoder.Encode(record); err != nil {
		return "", err
	}
	rows, err := q.QueryContext(ctx, `SELECT o.operation_id,o.kind,o.state,o.request_digest,COALESCE(r.outcome_kind,''),r.outcome
FROM adhoc_operations o LEFT JOIN adhoc_issued_references r ON r.operation_id=o.operation_id
WHERE o.lease_token=? ORDER BY o.operation_id`, record.Token)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var fields [5]string
		var outcome []byte
		if err := rows.Scan(&fields[0], &fields[1], &fields[2], &fields[3], &fields[4], &outcome); err != nil {
			return "", err
		}
		if err := encoder.Encode(fields); err != nil {
			return "", err
		}
		if err := encoder.Encode(outcome); err != nil {
			return "", err
		}
		if fields[2] == "pending" || fields[2] == "uncertain" {
			record.Unresolved = append(record.Unresolved, fields[0])
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	drains, err := q.QueryContext(ctx, bindingDrainQuery, record.Token)
	if err != nil {
		return "", err
	}
	defer func() { _ = drains.Close() }()
	for drains.Next() {
		var id, phase string
		var proof []byte
		var runner int
		var birth string
		var owned []byte
		var missing bool
		if err := drains.Scan(&id, &phase, &proof, &runner, &birth, &owned, &missing); err != nil {
			return "", err
		}
		fields := []any{id, phase, proof}
		if phase == "running" && missing {
			fields = append(fields, runner, birth, owned, missing)
		}
		if err := encoder.Encode(fields); err != nil {
			return "", err
		}
	}
	if err := drains.Err(); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
