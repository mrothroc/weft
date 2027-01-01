package adhoclease

import (
	"context"
	"database/sql"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// LandResultEvidence identifies the settled finalizer receipt and its exact
// retained delivery. OwnerScope is opaque outside the policy provider.
type LandResultEvidence struct {
	ReviewGate  string
	RunID       string
	Attempt     uint64
	OperationID string
	OwnerScope  *daemonproto.AdhocEffectScope
	Actor       string
	Binding     executor.LeaseBinding
	Ref         executor.WorkspaceResultRef
	GateResults []gate.GateResult
}

// ReadLandResult resolves an exact run attempt in a single read-only snapshot.
// It uses the same receipt checks as result-branch inspection and removal.
func ReadLandResult(ctx context.Context, dbPath, source, runID string, attempt int) (LandResultEvidence, error) {
	return readLandResult(ctx, dbPath, source, runID, attempt, nil)
}

// ReadReviewStop corroborates an independently frozen delivery. This result
// never grants the completion-only authority used for branch removal.
func ReadReviewStop(ctx context.Context, dbPath, source, runID string, attempt int, ref executor.WorkspaceResultRef) (LandResultEvidence, error) {
	return readLandResult(ctx, dbPath, source, runID, attempt, &ref)
}

// ReadCompletedResult verifies the latest grant for an exact run using a read-only snapshot.
func ReadCompletedResult(ctx context.Context, dbPath, source, runID string) (LandResultEvidence, error) {
	return readResultSnapshot(ctx, dbPath, source, runID, 0, nil)
}
func readLandResult(ctx context.Context, dbPath, source, runID string, attempt int, stop *executor.WorkspaceResultRef) (LandResultEvidence, error) {
	if attempt < 1 {
		return LandResultEvidence{}, errors.New("a positive ad hoc run attempt is required")
	}
	return readResultSnapshot(ctx, dbPath, source, runID, attempt, stop)
}
func readResultSnapshot(ctx context.Context, dbPath, source, runID string, attempt int, stop *executor.WorkspaceResultRef) (LandResultEvidence, error) {
	db, err := sql.Open("sqlite", sqliteuri.File(dbPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		return LandResultEvidence{}, err
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return LandResultEvidence{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var reader Store
	if err := tx.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'").Scan(&reader.authorityID); err != nil {
		return LandResultEvidence{}, err
	}
	evidence, _, err := reader.settledWorkspaceResult(ctx, tx, source, runID, attempt, nil, stop)
	return evidence, err
}
