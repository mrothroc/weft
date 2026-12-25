package adhoclease

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/timefmt"
)

// Operation is an immutable versioned request. ID and digest permit readback of
// uncertain acceptance; they never permit automatic replay of a physical effect.
type Operation struct {
	ID      string
	Kind    string
	Digest  string
	Payload json.RawMessage
}

type operationPayload struct {
	Version int             `json:"version"`
	Kind    string          `json:"kind"`
	Value   json.RawMessage `json:"value"`
}

// failReport is the value a local fail report journals. An issued fail effect
// journals a daemonproto.AdhocEffectOperation instead, whose command carries
// the reason as its message.
type failReport struct {
	Reason string `json:"reason"`
}

// decodeOperationValue reads a journalled operation through the owner's closed
// decoder: the envelope, then its value into dst. A shape that has drifted from
// the declaration is refused rather than read as zero values.
func decodeOperationValue(payload json.RawMessage, dst any) error {
	var body operationPayload
	if err := daemonproto.DecodeClosed(payload, &body); err != nil {
		return err
	}
	return daemonproto.DecodeClosed(body.Value, dst)
}

// localTerminalCommand reads a terminal operation journalled by the local
// Reporter, which has no issued reference, as the command an issued effect
// would have carried.
func localTerminalCommand(op Operation) (daemonproto.TaskAdhocCommand, error) {
	var command daemonproto.TaskAdhocCommand
	switch op.Kind {
	case "escalate":
		var event executor.EscalationEvent
		err := decodeOperationValue(op.Payload, &event)
		command.Event = &event
		return command, err
	case "complete":
		var result executor.RunResult
		err := decodeOperationValue(op.Payload, &result)
		command.Result = &result
		return command, err
	case "fail":
		var report failReport
		err := decodeOperationValue(op.Payload, &report)
		command.Message = report.Reason
		return command, err
	default:
		return command, ErrConflict
	}
}

func NewOperation(kind string, value any) (Operation, error) {
	if kind == "" {
		return Operation{}, ErrConflict
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return Operation{}, err
	}
	payload, err = json.Marshal(operationPayload{1, kind, payload})
	if err != nil {
		return Operation{}, err
	}
	sum := sha256.Sum256(payload)
	return Operation{ID: uuid.NewString(), Kind: kind, Digest: hex.EncodeToString(sum[:]), Payload: payload}, nil
}
func (op Operation) validate() error {
	if op.ID == "" || op.Kind == "" {
		return ErrConflict
	}
	var payload operationPayload
	if err := jsonstrict.Decode(op.Payload, &payload, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return err
	}

	if payload.Version != 1 || payload.Kind != op.Kind || !json.Valid(payload.Value) {
		return ErrConflict
	}
	sum := sha256.Sum256(op.Payload)
	if op.Digest != hex.EncodeToString(sum[:]) {
		return ErrConflict
	}
	return nil
}

// Receipt is public-safe committed acknowledgement data, not a bearer capability.
type Receipt struct {
	Version     int    `json:"version"`
	OperationID string `json:"operation_id"`
	RunID       string `json:"run_id"`
	Attempt     uint64 `json:"attempt"`
	Generation  string `json:"generation"`
	Kind        string `json:"kind"`
	Digest      string `json:"digest"`
}

func terminal(kind string) bool { return kind == "complete" || kind == "fail" || kind == "escalate" }

func admissible(mode Mode, kind string) bool {
	if kind == daemonproto.AdhocAuditedRelease || kind == completeHandoffKind || kind == dispatcherIdentityKind || kind == recoveryObservationKind || kind == workspaceSnapshotKind {
		return false
	}
	switch mode {
	case Active:
		return !terminal(kind) && kind != "reserve" && kind != "release" && kind != "reconcile"
	case Acquiring:
		return kind == "reserve"
	case Settling:
		return terminal(kind)
	case Recovery:
		return kind == "release" || kind == "reconcile"
	default:
		return false
	}
}

// RecordIntent persists before RPC/effect execution in its own short transaction.
// Host-local effects use WithGrantEffect. Remote policy rights instead use
// IssueTaskEffect and never transfer this gate or open host storage.
func (s *Store) RecordIntent(ctx context.Context, g Grant, op Operation, mode Mode) error {
	if err := op.validate(); err != nil {
		return err
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.unresolvedReferences(ctx, s.db, g.Run.Lease.Token); err != nil {
			return err
		}
		if err := s.check(ctx, g, mode); err != nil {
			return err
		}
		if !admissible(mode, op.Kind) {
			return ErrConflict
		}
		if mode == Recovery {
			if err := s.recoveryReady(ctx, g, op); err != nil {
				return err
			}
		}
		return s.write(ctx, func(conn *sql.Conn) error {
			_, err := conn.ExecContext(ctx, `INSERT INTO adhoc_operations(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,created_at) VALUES(?,?,?,?,?,?,?,?,'pending',?) ON CONFLICT(operation_id) DO NOTHING`, op.ID, g.Run.Lease.Token, g.Run.RunID, strconv.FormatUint(g.Run.Attempt, 10), g.Run.Lease.Generation, op.Kind, op.Digest, []byte(op.Payload), timefmt.Format(s.now().UTC()))
			if err != nil {
				return err
			}
			return verifyOperation(ctx, conn, g, op)
		})
	})
}

type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func verifyOperation(ctx context.Context, db rowReader, g Grant, op Operation) error {
	var count int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_operations WHERE operation_id=? AND lease_token=? AND run_id=? AND attempt=? AND generation=? AND kind=? AND request_digest=? AND payload=?`, op.ID, g.Run.Lease.Token, g.Run.RunID, strconv.FormatUint(g.Run.Attempt, 10), g.Run.Lease.Generation, op.Kind, op.Digest, []byte(op.Payload)).Scan(&count)
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrConflict
	}
	return nil
}

// WithGrantEffect rechecks CURRENT authority and the exact immutable intent
// under the native gate, retaining it through the caller's physical transaction.
// No host writer is held over fn. Confirmation is a separate short transaction.
func (s *Store) WithGrantEffect(ctx context.Context, g Grant, op Operation, mode Mode, fn func() error) error {
	if fn == nil || !admissible(mode, op.Kind) {
		return ErrConflict
	}
	if err := op.validate(); err != nil {
		return err
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.check(ctx, g, mode); err != nil {
			return err
		}
		if err := verifyOperation(ctx, s.db, g, op); err != nil {
			return err
		}
		if mode == Recovery {
			if err := s.recoveryReady(ctx, g, op); err != nil {
				return err
			}
		}
		var state string
		if err := s.db.QueryRowContext(ctx, "SELECT state FROM adhoc_operations WHERE operation_id=?", op.ID).Scan(&state); err != nil {
			return err
		}
		if state != "pending" {
			return ErrConflict
		}
		if terminal(op.Kind) {
			var selected sql.NullString
			if mode != Settling {
				return ErrConflict
			}
			if err := s.db.QueryRowContext(ctx, "SELECT terminal_operation_id FROM adhoc_grants WHERE lease_token=?", g.Run.Lease.Token).Scan(&selected); err != nil {
				return err
			}
			if !selected.Valid || selected.String != op.ID {
				return ErrConflict
			}
		}
		// Claim the intent durably before crossing the physical boundary. A crash
		// or missing acknowledgement leaves uncertainty, never replay permission.
		if err := s.write(ctx, func(q *sql.Conn) error { return claimOperation(ctx, q, op.ID) }); err != nil {
			return err
		}
		return fn()
	})
}

func claimOperation(ctx context.Context, q *sql.Conn, operationID string) error {
	result, err := q.ExecContext(ctx, "UPDATE adhoc_operations SET state='uncertain' WHERE operation_id=? AND state='pending'", operationID)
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

// Confirm records the receiver's exact receipt. It does not re-admit execution;
// a previously admitted effect can be acknowledged after revoking intent.
func (s *Store) Confirm(ctx context.Context, g Grant, op Operation, receipt Receipt) error {
	if err := op.validate(); err != nil {
		return err
	}
	expected := s.Receipt(g, op)
	if receipt != expected {
		return ErrConflict
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		predicate, args, err := s.identity(g)
		if err != nil {
			return err
		}
		var count int
		if err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM adhoc_grants WHERE "+predicate, args...).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			return ErrConflict
		}
		if err = verifyOperation(ctx, s.db, g, op); err != nil {
			return err
		}
		raw, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		result, err := s.exec(ctx, `UPDATE adhoc_operations SET state='confirmed',receipt=?,confirmed_at=COALESCE(confirmed_at,?) WHERE operation_id=? AND (state='uncertain' OR (state='confirmed' AND receipt=?))`, raw, timefmt.Format(s.now().UTC()), op.ID, raw)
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
	})
}
func (*Store) Receipt(g Grant, op Operation) Receipt {
	return Receipt{Version: 1, OperationID: op.ID, RunID: g.Run.RunID, Attempt: g.Run.Attempt, Generation: g.Run.Lease.Generation, Kind: op.Kind, Digest: op.Digest}
}

// ReadReceipt is exact read-only reconciliation, even after expiry. It cannot
// retry an effect, restore a stream or choose a replacement terminal outcome.
func (s *Store) ReadReceipt(ctx context.Context, g Grant, op Operation) (Receipt, error) {
	return s.readReceipt(ctx, s.db, g, op)
}

func (s *Store) readReceipt(ctx context.Context, q rowReader, g Grant, op Operation) (Receipt, error) {
	predicate, args, err := s.identity(g)
	if err != nil {
		return Receipt{}, err
	}
	if err := op.validate(); err != nil {
		return Receipt{}, err
	}
	var exists int
	if err = q.QueryRowContext(ctx, "SELECT count(*) FROM adhoc_grants WHERE "+predicate, args...).Scan(&exists); err != nil {
		return Receipt{}, err
	}
	if exists != 1 {
		return Receipt{}, ErrConflict
	}
	if err := verifyOperation(ctx, q, g, op); err != nil {
		return Receipt{}, err
	}
	var raw []byte
	if err := q.QueryRowContext(ctx, "SELECT receipt FROM adhoc_operations WHERE operation_id=? AND state='confirmed'", op.ID).Scan(&raw); err != nil {
		return Receipt{}, err
	}
	var receipt Receipt
	if err := jsonstrict.Decode(raw, &receipt); err != nil {
		return Receipt{}, err
	}

	if receipt != s.Receipt(g, op) {
		return Receipt{}, ErrConflict
	}
	return receipt, nil
}

// SubmitTerminal reserves one final physical report, never another outcome.
// Core's prepared LegacyEventSink is the sole caller in execution composition.
func (s *Store) SubmitTerminal(ctx context.Context, g Grant, op Operation) error {
	return s.submitTerminal(ctx, g, op, nil)
}
func (s *Store) submitTerminal(ctx context.Context, g Grant, op Operation, seal func(*sql.Conn) error) error {
	if !terminal(op.Kind) {
		return ErrConflict
	}
	if err := op.validate(); err != nil {
		return err
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		if err := s.unresolvedReferences(ctx, s.db, g.Run.Lease.Token); err != nil {
			return err
		}
		if err := s.check(ctx, g, Active); err != nil {
			return err
		}
		return s.write(ctx, func(conn *sql.Conn) error {
			predicate, args, err := s.identity(g)
			if err != nil {
				return err
			}
			args = append([]any{op.ID}, args...)
			result, err := conn.ExecContext(ctx, "UPDATE adhoc_grants SET state='settling',terminal_operation_id=? WHERE "+predicate+" AND state='active' AND terminal_operation_id IS NULL", args...)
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
			if seal != nil {
				if err := seal(conn); err != nil {
					return err
				}
			}
			raw, err := json.Marshal(s.Receipt(g, op))
			if err != nil {
				return err
			}
			_, err = conn.ExecContext(ctx, `INSERT INTO adhoc_operations(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,receipt,created_at,confirmed_at) VALUES(?,?,?,?,?,?,?,?,'confirmed',?,?,?)`, op.ID, g.Run.Lease.Token, g.Run.RunID, strconv.FormatUint(g.Run.Attempt, 10), g.Run.Lease.Generation, op.Kind, op.Digest, []byte(op.Payload), raw, timefmt.Format(s.now().UTC()), timefmt.Format(s.now().UTC()))
			return err
		})
	})
}

// ApplyLocal physically acknowledges a neutral report. The SQL receipt is the
// local committed effect; no synthetic task lifecycle or full event log exists.
func (s *Store) ApplyLocal(ctx context.Context, g Grant, op Operation) error {
	if terminal(op.Kind) {
		return s.SubmitTerminal(ctx, g, op)
	}
	if err := s.RecordIntent(ctx, g, op, Active); err != nil {
		return err
	}
	// Confirmation itself is the local effect and must remain inside admission's
	// native gate, rather than release/recheck permission between the two writes.
	return s.WithGrantEffect(ctx, g, op, Active, func() error {
		receipt := s.Receipt(g, op)
		raw, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		_, err = s.exec(ctx, "UPDATE adhoc_operations SET state='confirmed',receipt=?,confirmed_at=? WHERE operation_id=? AND state='uncertain'", raw, timefmt.Format(s.now().UTC()), op.ID)
		return err
	})
}

// Recovery never treats an expired lease as proof of process or operation drain.
// No execution row means this grant never entered the launch-record boundary.
func (s *Store) recoveryReady(ctx context.Context, g Grant, op Operation) error {
	return recoveryReadyExcept(ctx, s.db, g, op, nil)
}

func recoveryReadyExcept(ctx context.Context, q rowReader, g Grant, op Operation, recovery *BindingRecovery) error {
	var auditID string
	var allowedIDs []string
	if recovery != nil {
		auditID = recovery.audit.ID
		// Only the recovery issuer calls with a handle, after matching the
		// fresh census to this attempt. Never publish these IDs as recovered.
		if len(recovery.intent.BindingOnly) > 0 {
			for _, l := range recovery.intent.BindingOnly {
				allowedIDs = append(allowedIDs, l.Leader.Nonce)
			}
			if _, err := recovery.store.readReceipt(ctx, q, g, recovery.observation); err != nil {
				return err
			}
		}
	}
	allowed, err := json.Marshal(allowedIDs)
	if err != nil {
		return err
	}
	var holds int
	err = q.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM adhoc_execution_drains d WHERE d.lease_token=? AND `+unresolvedDrainWhere(false)+`
 AND NOT EXISTS (SELECT 1 FROM json_each(?) j WHERE d.phase='running' AND d.drain_receipt IS NULL AND j.value=d.execution_id)) +
 (SELECT count(*) FROM adhoc_operations WHERE lease_token=? AND state IN ('pending','uncertain') AND operation_id<>? AND (?='' OR operation_id<>?))`, g.Run.Lease.Token, string(allowed), g.Run.Lease.Token, op.ID, auditID, auditID).Scan(&holds)
	if err != nil {
		return err
	}
	if holds != 0 {
		return ErrConflict
	}
	return nil
}
