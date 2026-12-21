package admissionstore

import (
	"context"
	"database/sql"
	"errors"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

// ParkedAdmission reads the immutable admission by its unique run identity.
// A frozen request alone does not grant a successor.
func (s *Store) ParkedAdmission(ctx context.Context, id string, submitted bool) (r Record, err error) {
	db, err := s.open(ctx, false)
	if err != nil {
		return r, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	err = db.QueryRowContext(ctx, `SELECT run_id,placement, coalesce(predecessor_run_id,''),provider_admission_key,input_digest,frozen_request FROM dispatch_admissions WHERE run_id=? AND (?=0 OR dispatched_at IS NOT NULL)`, id, submitted).Scan(&r.Run.RunID, &r.Run.Placement, &r.Run.PredecessorRunID, &r.ProviderAdmissionKey, &r.Digest, &r.FrozenRequest)
	return r, err
}

// InspectRun reads an existing admission. Only an absent key in a recognized
// journal is authoritative absence. An unstamped admission is inconclusive.
func InspectRun(ctx context.Context, tx *sql.Tx, id string) (r Record, found bool, err error) {
	var version string
	if err = tx.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'").Scan(&version); err != nil {
		return
	}
	if version != schemaVersion && version != adhoclease.IssuerSchemaVersion {
		return r, false, ErrConflict
	}
	var submitted bool
	err = tx.QueryRowContext(ctx, `SELECT run_id,placement,frozen_request,dispatched_at IS NOT NULL FROM dispatch_admissions WHERE run_id=?`, id).Scan(&r.Run.RunID, &r.Run.Placement, &r.FrozenRequest, &submitted)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	if !submitted {
		return r, false, ErrConflict
	}
	return r, true, nil
}
