package adhoclease

import (
	"context"
	"database/sql"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

const workspaceSnapshotKind = "workspace_snapshot"

type workspaceSnapshotGuard struct {
	guard  *workspaceGuard
	writer executor.WorkspaceSnapshotWriter
}

func (p workspaceSnapshotGuard) SnapshotUncommitted(ctx context.Context, ws *executor.Workspace, permit executor.UncommittedSnapshotPermit) (observation executor.SnapshotObservation, err error) {
	g := p.guard
	err = g.effect(ctx, false, func(bool) error {
		var publishErr error
		observation, publishErr = p.publish(ctx, ws, permit)
		if observation.Ref == nil {
			return publishErr
		}
		if err := g.store.recordWorkspaceSnapshot(ctx, g.grant, observation); err != nil {
			observation.Status = executor.SnapshotInspectionRecordUnavailable
			return errors.Join(publishErr, err)
		}
		return publishErr
	})
	if err != nil && ctx.Err() != nil {
		return observation, ctx.Err()
	}
	return observation, err
}

func (p workspaceSnapshotGuard) publish(ctx context.Context, ws *executor.Workspace, permit executor.UncommittedSnapshotPermit) (out executor.SnapshotObservation, err error) {
	s, grant := p.guard.store, p.guard.grant
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, closeIssuerWriter(conn)) }()
	ctx = context.WithValue(ctx, sourceConnectionKey{}, sourceWriter{db: s.db, conn: conn})
	err = sourceFilesystemEffect(ctx, s.db, func() error {
		deadline, err := s.checkGrant(ctx, conn, grant, Active)
		if err != nil {
			return err
		}
		bounded, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		permit = permit.WithAuthorityCheck(func(ctx context.Context) error {
			_, err := s.checkGrant(ctx, conn, grant, Active)
			return err
		})
		out, err = p.writer.SnapshotUncommitted(bounded, ws, permit)
		return err
	})
	return out, err
}

func (s *Store) recordWorkspaceSnapshot(ctx context.Context, g Grant, observation executor.SnapshotObservation) error {
	op, err := NewOperation(workspaceSnapshotKind, observation)
	if err != nil {
		return err
	}
	op.ID = bindingOperationID(s.authorityID, g.OwnerID, workspaceSnapshotKind)
	return s.write(ctx, func(conn *sql.Conn) error {
		var existing string
		err := conn.QueryRowContext(ctx, "SELECT request_digest FROM adhoc_operations WHERE operation_id=?", op.ID).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			return s.insertConfirmedBindingOperation(ctx, conn, g, op)
		}
		if err != nil || existing != op.Digest {
			return errors.Join(ErrConflict, err)
		}
		return verifyOperation(ctx, conn, g, op)
	})
}

// Read snapshot evidence independently of terminal confirmation. The initial
// existence check also leaves old journal shapes readable.
func inspectWorkspaceSnapshot(ctx context.Context, db *sql.DB, runID, terminalID string, terminal executor.TerminalInspection) (executor.TerminalInspection, error) {
	var exists bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM adhoc_operations WHERE run_id=? AND kind=? AND state='confirmed')`,
		runID, workspaceSnapshotKind).Scan(&exists)
	if err != nil || !exists {
		return terminal, err
	}
	rows, err := db.QueryContext(ctx, `SELECT operation_id, request_digest, payload, receipt, attempt, generation, lease_token
FROM adhoc_operations WHERE run_id=? AND kind=? AND state='confirmed' AND CAST(attempt AS INTEGER)>=?
ORDER BY CAST(attempt AS INTEGER) DESC, operation_id LIMIT 2`, runID, workspaceSnapshotKind, terminal.Attempt)
	if err != nil {
		return terminal, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return terminal, rows.Err()
	}
	op := Operation{Kind: workspaceSnapshotKind}
	var attempt uint64
	var rawReceipt []byte
	var generation, token string
	if err := rows.Scan(&op.ID, &op.Digest, &op.Payload, &rawReceipt, &attempt, &generation, &token); err != nil {
		return terminal, err
	}
	if rows.Next() {
		var secondID, digest, secondGeneration, secondToken string
		var secondPayload, secondReceipt []byte
		var secondAttempt uint64
		err := rows.Scan(&secondID, &digest, &secondPayload, &secondReceipt, &secondAttempt, &secondGeneration, &secondToken)
		if err != nil || attempt == secondAttempt {
			return terminal, errors.Join(ErrConflict, err)
		}
	}
	if err := rows.Err(); err != nil {
		return terminal, err
	}
	if err := rows.Close(); err != nil {
		return terminal, err
	}
	var observation executor.SnapshotObservation
	var receipt Receipt
	if err := decodeBindingOperation(op, &observation); err != nil {
		return terminal, err
	}
	if err := daemonproto.DecodeClosed(rawReceipt, &receipt); err != nil {
		return terminal, err
	}
	if observation.Ref == nil || observation.Status != "" || receipt.Version != 1 || receipt.Kind != op.Kind ||
		receipt.OperationID != op.ID || receipt.Digest != op.Digest || receipt.RunID != runID ||
		receipt.Generation != generation || receipt.Attempt != attempt || token == "" || generation == "" || attempt == 0 {
		return terminal, ErrConflict
	}
	if terminalID != "" && attempt == terminal.Attempt {
		var matches bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM adhoc_operations WHERE operation_id=? AND lease_token=? AND generation=?)`,
			terminalID, token, generation).Scan(&matches)
		if err != nil || !matches || terminal.Kind != "fail" || terminal.Reason != executor.ExecutionTimeoutReason {
			return terminal, errors.Join(ErrConflict, err)
		}
	} else {
		terminal = executor.TerminalInspection{Attempt: attempt}
	}
	terminal.Snapshot = &observation
	return terminal, nil
}
