package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"os"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// InspectGateEvaluations reads the confirmed gate-evaluation audits a host
// recorded for this run, in operation order. Ad hoc runs journal these in
// daemon.db's adhoc_operations. A task-backed run records gate evaluations in
// the plugin's SDLC store, so it is intentionally not visible here: this reader
// reports host-recorded (ad hoc) evaluations only.
func InspectGateEvaluations(ctx context.Context, dbPath, runID string) ([]executor.GateEvaluationRecord, error) {
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", sqliteuri.File(dbPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='adhoc_operations')").Scan(&exists); err != nil || !exists {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT payload FROM adhoc_operations
WHERE run_id=? AND kind='gate_evaluation' AND state='confirmed'
ORDER BY CAST(attempt AS INTEGER), rowid`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var records []executor.GateEvaluationRecord
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var record executor.GateEvaluationRecord
		if err := decodeOperationValue(payload, &record); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return records, nil
}

// InspectStepTimings reads the confirmed host-observed step timings recorded
// for this run, in operation order. Like gate evaluations, task-backed runs
// keep their provider audit elsewhere and are intentionally not visible here.
func InspectStepTimings(ctx context.Context, dbPath, runID string) ([]executor.StepTimingRecord, error) {
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", sqliteuri.File(dbPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='adhoc_operations')").Scan(&exists); err != nil || !exists {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT payload FROM adhoc_operations
WHERE run_id=? AND kind='step_timing' AND state='confirmed'
ORDER BY CAST(attempt AS INTEGER), rowid`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var records []executor.StepTimingRecord
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var record executor.StepTimingRecord
		if err := decodeOperationValue(payload, &record); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return records, nil
}
