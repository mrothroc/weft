package adhoclease

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// InspectEngineFailure reads the newest confirmed ad hoc terminal operation for
// this run. A nonzero attempt means the operation exists, even when it has no
// engine exit diagnostic.
func InspectEngineFailure(ctx context.Context, dbPath, runID string) (attempt uint64, diagnostic *executor.FailureDiagnostic, err error) {
	inspection, err := InspectTerminal(ctx, dbPath, runID)
	if err != nil {
		return 0, nil, err
	}
	return inspection.Attempt, inspection.Diagnostic, nil
}

// InspectTerminal reads the newest confirmed ad hoc terminal operation for this
// run: its attempt and kind and, for a fail operation, the recorded reason and
// any engine-exit diagnostic parsed from it. A zero attempt means no confirmed
// terminal operation exists.
func InspectTerminal(ctx context.Context, dbPath, runID string) (executor.TerminalInspection, error) {
	var none executor.TerminalInspection
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		return none, nil
	} else if err != nil {
		return none, err
	}
	db, err := sql.Open("sqlite", sqliteuri.File(dbPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		return none, err
	}
	defer func() { _ = db.Close() }()

	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='adhoc_operations')").Scan(&exists); err != nil || !exists {
		return none, err
	}
	var inspection executor.TerminalInspection
	var payload []byte
	var terminalID string
	err = db.QueryRowContext(ctx, `SELECT attempt, kind, payload, operation_id FROM adhoc_operations
WHERE run_id=? AND state='confirmed' AND kind IN ('complete','fail','escalate')
ORDER BY CAST(attempt AS INTEGER) DESC, operation_id LIMIT 1`, runID).Scan(&inspection.Attempt, &inspection.Kind, &payload, &terminalID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return none, err
	}
	if inspection.Kind == "complete" {
		ok, e := confirmedComplete(ctx, db, terminalID, payload)
		if e != nil {
			return none, e
		}
		if !ok {
			return inspectWorkspaceSnapshot(ctx, db, runID, "", none)
		}
	}
	if inspection.Kind == "fail" {
		reason, err := failOperationReason(payload)
		if err != nil {
			return none, err
		}
		if snapshotReason, _, parseErr := executor.ParseArtifactRecovery(reason); parseErr == nil && snapshotReason == executor.ExecutionTimeoutReason {
			reason = snapshotReason
		}
		inspection.Reason, _ = executor.NormalizeFailureMessage(reason)
		inspection.Diagnostic = executor.EngineExitDiagnosticFromReason(reason)
	}
	return inspectWorkspaceSnapshot(ctx, db, runID, terminalID, inspection)
}

// failOperationReason reads the reason from either journalled fail shape: the
// local Reporter's failReport, or an issued effect operation whose command
// carries it. Both go through the closed decoder, so a payload that matches
// neither declaration is an error, never a confirmed failure with no reason.
func failOperationReason(payload json.RawMessage) (string, error) {
	var fields map[string]json.RawMessage
	if err := decodeOperationValue(payload, &fields); err != nil {
		return "", err
	}
	if _, issued := fields["command"]; !issued {
		var report failReport
		err := decodeOperationValue(payload, &report)
		return report.Reason, err
	}
	var effect daemonproto.AdhocEffectOperation
	if err := decodeOperationValue(payload, &effect); err != nil {
		return "", err
	}
	command, err := daemonproto.DecodeTaskAdhocCommand(effect.Command)
	return command.Message, err
}

// A confirmed journal operation acknowledges even a provider refusal.
// Local and range reports have no issued task command.
func confirmedComplete(ctx context.Context, db *sql.DB, id string, payload []byte) (bool, error) {
	var issuer bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='adhoc_issued_references')").Scan(&issuer); err != nil || !issuer {
		return !issuer, err
	}
	var fields map[string]json.RawMessage
	if err := decodeOperationValue(payload, &fields); err != nil {
		return false, err
	}
	if _, issued := fields["command"]; !issued {
		return true, nil
	}
	var request, out []byte
	if err := db.QueryRowContext(ctx, "SELECT request,outcome FROM adhoc_issued_references WHERE operation_id=? AND outcome_kind='receipt'", id).Scan(&request, &out); err != nil {
		return false, err
	}
	p, err := daemonproto.DecodeAdhocEffectParams(request)
	if err != nil {
		return false, err
	}
	op, err := EffectJournalOperation(p)
	if err != nil || op.ID != id || op.Kind != "complete" || string(op.Payload) != string(payload) {
		return false, ErrConflict
	}
	receipt, err := archivedEffectReceipt(p, out)
	return receipt.Phase == "closing", err
}
