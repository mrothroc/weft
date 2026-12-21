package adhoclease

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

func (r *BindingRecovery) Audited() bool { return r.request.AcceptUnprovenDrain }

func (s *Store) reserveVersion(ctx context.Context, binding, token string) (string, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT r.request FROM adhoc_issued_references r JOIN adhoc_operations o USING(operation_id)
WHERE r.binding_id=? AND r.lease_token=? AND o.kind='reserve' AND o.state='confirmed'
AND r.outcome_kind='receipt' AND json_extract(CAST(r.outcome AS TEXT),'$.phase')='reserved'`, binding, token).Scan(&raw)
	if err != nil {
		return "", errors.Join(ErrBindingRecoveryConflict, err)
	}
	p, err := daemonproto.DecodeAdhocEffectParams(raw)
	if err != nil {
		return "", err
	}
	return p.Reference.Claims.RequestDigest, nil
}

// auditedDrains never supplies positive proof to shared recovery readers.
// Inspect every launch, including other executions beside the conflicted one.
func (s *Store) auditedDrains(ctx context.Context, g Grant, census recoveryCensus) ([]string, error) {
	drains, err := s.legacyDrains(ctx, g)
	if err != nil {
		return nil, err
	}
	var waived []string
	for _, d := range drains {
		if !d.hasProof || d.runner.PID <= 1 || d.phase == "unknown" && (d.evidence.DrainKnown || d.evidence.NotStarted) {
			return nil, ErrBindingDrainUnproven
		}
		if birth, e := timefmt.Parse(d.runner.Birth); e != nil || birth.IsZero() {
			return nil, ErrBindingOwnerUnproven
		}
		_, err := recoverFencedDrain(d.execution, d.phase, d.raw, census, false)
		conflict := errors.Is(err, execproc.ErrRecoveryBirthConflict)
		if err != nil && !conflict {
			return nil, err
		}
		if conflict {
			waived = append(waived, d.execution)
		}
		groups := map[int]bool{d.evidence.Leader.Group: true}
		roster := map[int]execproc.ProcessIdentity{}
		for _, id := range d.evidence.Owned {
			if birth, e := timefmt.Parse(id.Birth); e != nil || birth.IsZero() {
				return nil, ErrBindingDrainUnproven
			}
			groups[id.Group] = true
			roster[id.PID] = id
		}
		for _, row := range census.table.Processes {
			p := row.Process
			if p.PID == d.runner.PID || !p.Zombie && p.Group > 0 && groups[p.Group] {
				return nil, ErrBindingDrainUnproven
			}
			old, ok := roster[p.PID]
			if !ok {
				continue
			}
			before, e1 := timefmt.Parse(old.Birth)
			after, e2 := timefmt.Parse(p.Birth)
			if row.ReadError != nil || e1 != nil || e2 != nil || before.IsZero() || !after.After(before) || (procidentity.Identity{StartedAt: before}).Matches(procidentity.Identity{StartedAt: after}) || groups[p.Group] {
				return nil, ErrBindingDrainUnproven
			}
		}
	}

	return waived, nil
}
