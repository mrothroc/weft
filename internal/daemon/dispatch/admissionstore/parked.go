package admissionstore

import (
	"context"
	"errors"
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
