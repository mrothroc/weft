package adhoclease

import (
	"context"
	"fmt"
	"slices"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

// interruptedLaunch is evidence for one binding release only. The missing
// join means we cannot reconstruct the last in-memory descendant roster.
type interruptedLaunch struct {
	Runner execproc.ProcessIdentity `json:"runner"`
	Leader execproc.ProcessIdentity `json:"leader"`
}

func (r *BindingRecovery) matchLaunches(fresh RecoveryObservation) error {
	if !slices.Equal(r.intent.BindingOnly, fresh.BindingOnly) {
		return ErrBindingRecoveryConflict
	}
	if len(fresh.BindingOnly) == 0 {
		return nil
	}
	var admitted RecoveryObservation
	if r.Audited() || r.observation.Kind != recoveryObservationKind ||
		decodeBindingOperation(r.observation, &admitted) != nil || admitted.AuditID != r.audit.ID ||
		admitted.Proof != proofDispatcherIdentity || admitted.CensusHost != fresh.CensusHost ||
		!slices.Equal(admitted.BindingOnly, fresh.BindingOnly) {
		return ErrBindingRecoveryConflict
	}
	return nil
}

func (l *interruptedLaunch) validate(owner dispatcherIdentity, nonce string, owned []byte) error {
	var ids []execproc.ProcessIdentity
	start, e := timefmt.Parse(l.Runner.Birth)
	birth, err := timefmt.Parse(owner.Birth)
	if e != nil || err != nil || start.IsZero() || !start.Equal(birth) || l.Runner.PID <= 1 || l.Runner.PID != owner.PID ||
		nonce == "" || daemonproto.DecodeClosed(owned, &ids) != nil || len(ids) != 1 {
		return ErrBindingDrainUnproven
	}
	id := ids[0]
	born, err := timefmt.Parse(id.Birth)
	if err != nil || born.IsZero() || id.Nonce != nonce || id.PID <= 1 || id.PID == owner.PID || id.Group != id.PID || id.ParentPID != owner.PID {
		return ErrBindingDrainUnproven
	}
	l.Leader = id
	return nil
}

type launchScope struct {
	pids, groups map[int]bool
}

func (s launchScope) add(id execproc.ProcessIdentity) {
	if id.PID > 0 {
		s.pids[id.PID] = true
	}
	if id.Group > 0 {
		s.groups[id.Group] = true
	}
}

// A present PID (even with a later birth), a visible child, or any group
// member vetoes release. Group membership never establishes signal authority.
func (s launchScope) check(census recoveryCensus) error {
	seen := make(map[int]bool)
	var refusal error
	for _, row := range census.table.Processes {
		p := row.Process
		if s.groups[p.Group] {
			return fmt.Errorf("%w: PID %d is present in recorded process group %d. Inspect its owner and wait for exit, then run weft workspace recovery-list and retry", ErrBindingDrainUnproven, p.PID, p.Group)
		}
		if s.pids[p.PID] || s.pids[p.ParentPID] {
			refusal = fmt.Errorf("%w: PID %d overlaps a recorded process or parent. Inspect it and wait for exit, then run weft workspace recovery-list and retry", ErrBindingDrainUnproven, p.PID)
		}
		// The independent table retains optional executable read errors. Only
		// complete native topology can rule out a match, including for other UIDs.
		birth, e := timefmt.Parse(p.Birth)
		if p.PID <= 0 || seen[p.PID] || p.ParentPID < 0 || p.Group < 0 || e != nil || birth.IsZero() || row.ReadError != nil && (row.UID < 0 || p.Group == 0) {
			refusal = fmt.Errorf("%w: incomplete process topology for PID %d. Retry with full process visibility", ErrBindingDrainUnproven, p.PID)
		}
		seen[p.PID] = true
	}
	return refusal
}

// Listing and admission must bind the same launch evidence. Only SQL NULL
// represents a missing receipt. An empty or malformed blob still refuses.
const bindingDrainQuery = `SELECT execution_id,phase,drain_receipt,runner_pid,runner_start_identity,
 owned_processes,drain_receipt IS NULL FROM adhoc_execution_drains WHERE lease_token=? ORDER BY execution_id`

func inspectBindingDrains(ctx context.Context, q bindingRecoveryReader, g Grant, census recoveryCensus, obs *RecoveryObservation) error {
	rows, err := q.QueryContext(ctx, bindingDrainQuery, g.Run.Lease.Token)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	scope := launchScope{map[int]bool{}, map[int]bool{}}
	var refused error
	for rows.Next() {
		var id, phase string
		var raw, owned []byte
		var missing bool
		var launch interruptedLaunch
		if err := rows.Scan(&id, &phase, &raw, &launch.Runner.PID, &launch.Runner.Birth, &owned, &missing); err != nil {
			return err
		}
		scope.add(launch.Runner)
		switch {
		case phase == "launch_pending":
			refused = fmt.Errorf("%w: launch_pending may have started without a recorded engine group. Preserve the journal and escalate this binding to the operator", ErrBindingDrainUnproven)
		case phase == "running" && missing && obs.Proof == proofDispatcherIdentity:
			if err := launch.validate(obs.dispatcher, id, owned); err != nil {
				return fmt.Errorf("%w: invalid launch identity. Preserve the journal and escalate to the operator", err)
			}
			obs.BindingOnly = append(obs.BindingOnly, launch)
			scope.add(launch.Leader)
		default:
			var proof execproc.ProcessEvidence
			if daemonproto.DecodeClosed(raw, &proof) != nil {
				return ErrBindingDrainUnproven
			}
			scope.add(proof.Leader)
			for _, p := range proof.Owned {
				scope.add(p)
			}
			recovered, err := recoverDecodedDrain(id, phase, proof, census, obs.Rebooted)
			if err != nil {
				refused = err
			}
			if recovered {
				obs.Recovered = append(obs.Recovered, id)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(obs.BindingOnly) > 0 {
		if err := scope.check(census); err != nil {
			return err
		}
	}
	return refused
}
