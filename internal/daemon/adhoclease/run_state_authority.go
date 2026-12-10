package adhoclease

import (
	"context"
	"errors"
	"wefthq.dev/weft/core/executor"
)

// RecheckActiveGrant is read-only and does not acquire the native gate. Its
// caller must already hold WithGrantEffect across the physical commit. It is
// safe after another connection acquired the WAL writer and never nests writes.
func (s *Store) RecheckActiveGrant(ctx context.Context, g Grant, b *TaskBinding) error {
	if err := s.check(ctx, g, Active); err != nil {
		return err
	}
	if g.TaskRef == "" {
		if b != nil {
			return executor.ErrContinuityBindingMismatch
		}
		return nil
	}
	if b == nil {
		return executor.ErrContinuityBindingMismatch
	}
	if err := s.requireTaskBinding(ctx, g, *b); err != nil {
		if errors.Is(err, ErrConflict) {
			return executor.ErrContinuityBindingMismatch
		}
		return err
	}
	var phase string
	if err := s.db.QueryRowContext(ctx, `SELECT phase FROM adhoc_task_bindings WHERE binding_id=?`, b.ID).Scan(&phase); err != nil {
		return err
	}
	if phase != "active" {
		return executor.ErrContinuityBindingMismatch
	}
	return nil
}
