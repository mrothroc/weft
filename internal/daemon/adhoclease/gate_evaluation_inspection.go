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
	payloads, err := inspectConfirmedOperationPayloads(ctx, dbPath, runID, "gate_evaluation")
	if err != nil {
		return nil, err
	}
	var records []executor.GateEvaluationRecord
	for _, payload := range payloads {
		var record executor.GateEvaluationRecord
		if err := decodeOperationValue(payload, &record); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, nil
}

// InspectStepTimings reads the confirmed host-observed step timings recorded
// for this run, in operation order. Like gate evaluations, task-backed runs
// keep their provider audit elsewhere and are intentionally not visible here.
func InspectStepTimings(ctx context.Context, dbPath, runID string) ([]executor.StepTimingRecord, error) {
	payloads, err := inspectConfirmedOperationPayloads(ctx, dbPath, runID, "step_timing")
	if err != nil {
		return nil, err
	}
	var records []executor.StepTimingRecord
	for _, payload := range payloads {
		var record executor.StepTimingRecord
		if err := decodeOperationValue(payload, &record); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, nil
}

// inspectConfirmedOperationPayloads reads the payloads of confirmed operations
// of one kind for a run, ordered by attempt and insertion order.
func inspectConfirmedOperationPayloads(ctx context.Context, dbPath, runID, kind string) ([][]byte, error) {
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
WHERE run_id=? AND kind=? AND state='confirmed'
ORDER BY CAST(attempt AS INTEGER), rowid`, runID, kind)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var payloads [][]byte
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		payloads = append(payloads, payload)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return payloads, nil
}
