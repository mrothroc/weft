package poolstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

type EnqueueRequest struct {
	RunID            string
	AdmissionKey     string
	AdmissionDigest  string
	DispatchedAt     time.Time
	Target           string
	RequiredEngine   string
	PredecessorRunID string
	TaskRef          string
	Request          []byte
	Priority         int
}

type Run struct {
	EnqueueRequest
	RowKey     string
	LegacyKey  string
	Placement  string
	Status     string
	CreatedAt  string
	TerminalAt string
}

const runColumns = `row_key, COALESCE(legacy_key,''), COALESCE(run_id,''),
	COALESCE(admission_key,''), COALESCE(admission_digest,''), dispatched_at,
	COALESCE(placement,''), COALESCE(target,''), COALESCE(predecessor_run_id,''),
	COALESCE(task_ref,''), request, priority, created_at, COALESCE(terminal_at,''), status`

const requiredEngine = `COALESCE((SELECT CASE WHEN route.envelope_version=1
	THEN json_extract(route.receipt,'$') END FROM pool_operations route
	WHERE route.run_row=pool_runs.row_key AND route.kind='routing' AND route.op_key='engine'),'')`

func (s *Store) Enqueue(ctx context.Context, req EnqueueRequest) (Run, error) {
	if req.RequiredEngine != "" {
		return Run{}, fmt.Errorf("%w: routed runs require provisional admission and publication", ErrInvalid)
	}
	return s.insertRun(ctx, req, "pending")
}

func (s *Store) BeginAdmission(ctx context.Context, req EnqueueRequest) (Run, error) {
	if !validText(req.RequiredEngine) {
		return Run{}, fmt.Errorf("%w: admission requires a frozen engine", ErrInvalid)
	}
	return s.insertRun(ctx, req, "provisional")
}

func (s *Store) insertRun(ctx context.Context, req EnqueueRequest, status string) (Run, error) {
	if req.RunID == "" || req.AdmissionKey == "" || req.AdmissionDigest == "" ||
		strings.HasPrefix(req.RunID, workerSessionPrefix) || req.DispatchedAt.IsZero() || req.Target == "" || req.Request == nil {
		return Run{}, fmt.Errorf("%w: enqueue requires run ID, admission key and digest, dispatch time, target, and request", ErrInvalid)
	}
	var run Run
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		existing, err := scanRun(conn.QueryRowContext(ctx, `SELECT `+runColumns+`, `+requiredEngine+` FROM pool_runs WHERE admission_key=?`, req.AdmissionKey))
		if err == nil {
			if existing.AdmissionDigest != req.AdmissionDigest || existing.RequiredEngine != req.RequiredEngine {
				return fmt.Errorf("%w: admission digest changed for occurrence", ErrConflict)
			}
			if status == "provisional" && (existing.Target != req.Target || existing.TaskRef != req.TaskRef ||
				existing.Priority != req.Priority || existing.PredecessorRunID != req.PredecessorRunID ||
				!bytes.Equal(existing.Request, req.Request)) {
				return fmt.Errorf("%w: frozen admission request changed", ErrConflict)
			}
			run = existing
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		rowKey := req.RunID
		if req.RequiredEngine != "" {
			// Runner events expose RunID and redact the private worker queue token.
			rowKey = rand.Text()
		}
		run, err = scanRun(conn.QueryRowContext(ctx, `INSERT INTO pool_runs(
			row_key,run_id,admission_key,admission_digest,dispatched_at,placement,target,
			predecessor_run_id,task_ref,request,priority,created_at,status
		) VALUES (?,?,?,?,?,'pool',?,NULLIF(?,''),NULLIF(?,''),?,?,?,?)
		ON CONFLICT DO NOTHING RETURNING `+runColumns+`, ''`,
			rowKey, req.RunID, req.AdmissionKey, req.AdmissionDigest, timefmt.Format(req.DispatchedAt),
			req.Target, req.PredecessorRunID, req.TaskRef, req.Request, req.Priority, timefmt.Format(s.now()), status))
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("%w: run ID already stored for another occurrence", ErrConflict)
		}
		if err != nil || req.RequiredEngine == "" {
			return err
		}
		run.RequiredEngine = req.RequiredEngine
		op, err := newOperation(run.RowKey, "routing", "engine", req.RequiredEngine)
		if err != nil {
			return err
		}
		return op.settle(ctx, conn, 0, run.CreatedAt, req.RequiredEngine)
	})
	if err != nil {
		return Run{}, err
	}
	return run, nil
}

func (s *Store) GetRun(ctx context.Context, rowKey string) (Run, error) {
	return readRun(ctx, s.db, "row_key", rowKey)
}

type runReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readRun(ctx context.Context, reader runReader, column, value string) (Run, error) {
	return scanRun(reader.QueryRowContext(ctx, `SELECT `+runColumns+`, `+requiredEngine+` FROM pool_runs WHERE `+column+`=?`, value))
}

func scanRun(row interface{ Scan(...any) error }) (Run, error) {
	var run Run
	var dispatched sql.NullString
	err := row.Scan(&run.RowKey, &run.LegacyKey, &run.RunID, &run.AdmissionKey, &run.AdmissionDigest,
		&dispatched, &run.Placement, &run.Target, &run.PredecessorRunID, &run.TaskRef,
		&run.Request, &run.Priority, &run.CreatedAt, &run.TerminalAt, &run.Status, &run.RequiredEngine)
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	if err == nil && dispatched.Valid {
		run.DispatchedAt, err = timefmt.Parse(dispatched.String)
	}
	if err != nil {
		return Run{}, err
	}
	return run, nil
}

func (s *Store) PublishAdmission(ctx context.Context, ref AdmissionRef) (Run, error) {
	if !ref.valid() {
		return Run{}, ErrInvalid
	}
	var run Run
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		var err error
		run, err = readRun(ctx, conn, "row_key", ref.RowKey)
		if err != nil {
			return err
		}
		if run.AdmissionRef() != ref {
			return ErrConflict
		}
		if run.Status != "provisional" {
			return nil
		}
		result, err := conn.ExecContext(ctx, `UPDATE pool_runs SET status='pending' WHERE row_key=? AND status='provisional' AND NOT `+taskEffectPending, ref.RowKey)
		if err := requireChanged(result, err, ErrUnavailable); err != nil {
			return err
		}
		run.Status = "pending"
		return nil
	})
	if err != nil {
		return Run{}, err
	}
	return run, nil
}

type AdmissionRef struct {
	RowKey string
	Key    string
	Digest string
}

func (r Run) AdmissionRef() AdmissionRef {
	return AdmissionRef{RowKey: r.RowKey, Key: r.AdmissionKey, Digest: r.AdmissionDigest}
}

func (ref AdmissionRef) valid() bool {
	return validText(ref.RowKey, ref.Key, ref.Digest)
}

func (s *Store) InspectOccurrence(ctx context.Context, key string) (Run, error) {
	return readRun(ctx, s.db, "admission_key", key)
}

func (s *Store) InspectToken(ctx context.Context, token string) (Run, error) {
	if strings.HasPrefix(token, workerSessionPrefix) {
		return Run{}, ErrNotFound
	}
	return s.GetRun(ctx, token)
}

func (s *Store) InspectTask(ctx context.Context, task string) ([]Run, error) {
	if !validText(task) {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+`, `+requiredEngine+` FROM pool_runs
		WHERE task_ref=? ORDER BY created_at,row_key`, task)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	runs := make([]Run, 0)
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}
