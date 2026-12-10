package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// ProviderEvidenceView contains immutable facts, never private handle tokens.
type ProviderEvidenceView struct {
	EffectID, Kind, CommandDigest, Generation, ClaimID string
	Evidence                                           json.RawMessage
}
type ProviderFenceView struct {
	Generation                               int64
	ClaimID, RunID, Namespace, BindingDigest string
}

func providerInspection(ctx context.Context, c *sql.Conn, r Record) (*ProviderFenceView, []ProviderEvidenceView, error) {
	fence := &ProviderFenceView{}
	err := c.QueryRowContext(ctx, `SELECT generation,claim_id,run_id,namespace,binding_digest FROM dispatch_provider_handles WHERE authority_scope=? AND operation_key=?`, r.Scope, r.Key).Scan(&fence.Generation, &fence.ClaimID, &fence.RunID, &fence.Namespace, &fence.BindingDigest)
	if errors.Is(err, sql.ErrNoRows) {
		fence = nil
	} else if err != nil {
		return nil, nil, err
	}
	var exists int
	if err = c.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='dispatch_provider_evidence'").Scan(&exists); err != nil {
		return nil, nil, err
	}
	views := []ProviderEvidenceView{}
	if exists == 0 {
		return fence, views, nil
	}
	rows, err := c.QueryContext(ctx, `SELECT effect_id,kind,command_digest,evidence,host_generation,host_claim_id FROM dispatch_provider_evidence WHERE run_id=? ORDER BY effect_id`, r.Run.RunID)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var e ProviderEvidenceView
		if err = rows.Scan(&e.EffectID, &e.Kind, &e.CommandDigest, &e.Evidence, &e.Generation, &e.ClaimID); err != nil {
			break
		}
		views = append(views, e)
	}
	return fence, views, errors.Join(err, rows.Err(), rows.Close())
}
