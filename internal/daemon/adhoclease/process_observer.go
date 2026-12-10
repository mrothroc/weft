package adhoclease

import (
	"context"
	"encoding/json"
	"os"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

type processObserver struct {
	store *Store
	grant Grant
}

// NewProcessObserver records launch gaps and owned-process evidence. It is
// supplied explicitly to engine context in composition, not renewal callbacks.
// It owns its authority checks: never call observed Start under WithGrantEffect
// (that would recursively acquire the same interprocess effect gate).
func (s *Store) NewProcessObserver(g Grant) execproc.ProcessObserver { return &processObserver{s, g} }
func (o *processObserver) bound(ctx context.Context) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || !binding.Equal(o.grant.Binding()) {
		return executor.ErrInvalidRunBinding
	}
	return nil
}
func (o *processObserver) BeforeStart(ctx context.Context, nonce string) error {
	if nonce == "" {
		return ErrConflict
	}
	if err := o.bound(ctx); err != nil {
		return err
	}
	runner, err := procidentity.Probe(os.Getpid())
	if err != nil {
		return err
	}
	return o.store.withGate(ctx, o.grant.Run.RunID, false, func() error {
		if err := o.store.check(ctx, o.grant, Active); err != nil {
			return err
		}
		_, err := o.store.exec(ctx, `INSERT INTO adhoc_execution_drains(execution_id,lease_token,runner_pid,runner_start_identity,phase,updated_at) VALUES(?,?,?,?,'launch_pending',?)`, nonce, o.grant.Run.Lease.Token, os.Getpid(), timefmt.Format(runner.StartedAt), timefmt.Format(o.store.now().UTC()))
		return err
	})
}
func (o *processObserver) Started(ctx context.Context, id execproc.ProcessIdentity) error {
	if err := o.bound(ctx); err != nil {
		return err
	}
	if id.PID <= 0 || id.Birth == "" || id.Nonce == "" || id.Group != id.PID {
		return ErrConflict
	}
	raw, err := json.Marshal([]execproc.ProcessIdentity{id})
	if err != nil {
		return err
	}
	return o.store.withGate(ctx, o.grant.Run.RunID, false, func() error {
		if err := o.store.check(ctx, o.grant, Active); err != nil {
			return err
		}
		result, err := o.store.exec(ctx, "UPDATE adhoc_execution_drains SET phase='running',owned_processes=?,updated_at=? WHERE execution_id=? AND lease_token=? AND phase='launch_pending'", raw, timefmt.Format(o.store.now().UTC()), id.Nonce, o.grant.Run.Lease.Token)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrConflict
		}
		return nil
	})
}
func (o *processObserver) Finished(ctx context.Context, evidence execproc.ProcessEvidence) error {
	if err := o.bound(ctx); err != nil {
		return err
	}
	if evidence.Nonce == "" {
		return ErrConflict
	}
	phase := "unknown"
	if processDrainConfirmed(evidence) {
		phase = "drained"
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	owned, err := json.Marshal(evidence.Owned)
	if err != nil {
		return err
	}
	// This is loss/recovery bookkeeping only: exact original reference, no task
	// mutation, result lookup, cleanup or new execution permission.
	return o.store.withGate(ctx, o.grant.Run.RunID, false, func() error {
		result, err := o.store.exec(ctx, "UPDATE adhoc_execution_drains SET phase=?,owned_processes=?,drain_receipt=?,updated_at=? WHERE execution_id=? AND lease_token=? AND phase IN ('launch_pending','running','unknown')", phase, owned, raw, timefmt.Format(o.store.now().UTC()), evidence.Nonce, o.grant.Run.Lease.Token)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrConflict
		}
		return nil
	})
}

// ProcessContext attaches the host probe and its durable observer at engine
// composition. Neither capability is a core default or a renewal subscriber.
func (s *Store) ProcessContext(ctx context.Context, g Grant) context.Context {
	return procidentity.WithExecutionProbe(execproc.WithProcessObserver(ctx, s.NewProcessObserver(g)))
}

// processDrainConfirmed is shared by durable observation and legacy cutover.
func processDrainConfirmed(evidence execproc.ProcessEvidence) bool {
	return evidence.NotStarted || (evidence.Joined && evidence.DrainKnown)
}
