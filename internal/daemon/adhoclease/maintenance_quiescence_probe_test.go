package adhoclease

import (
	"context"
	"database/sql"
	"errors"
)

// ObserveMaintenanceForTest instruments real reads and the real lock wait.
func ObserveMaintenanceForTest(ctx context.Context, cfg Config, accept func(MaintenanceQuiescence) error, opened func(*sql.DB), snapshot func(*sql.Tx), waiting func()) error {
	return withMaintenanceQuiescence(ctx, cfg, accept, maintenanceReadHooks{open: opened, snapshot: snapshot, lockWait: waiting})
}

// MaintenanceWriterForTest retains the real continuity scope before entering
// the ordinary native writer. No lock, SQLite handle or mutation is simulated.
func MaintenanceWriterForTest(ctx context.Context, s *Store, acquired func()) error {
	_, err := withContinuityValidation(ctx, continuityRequest{mode: continuityInspect, store: s, witness: s.continuity, existing: true, action: func(scoped context.Context, _ continuityHead) error {
		acquired()
		return s.write(scoped, func(c *sql.Conn) error {
			_, err := c.ExecContext(scoped, `UPDATE adhoc_run_epochs SET generation_counter=generation_counter+1`)
			return err
		})
	}})
	return err
}

// MaintenanceWaitContextForTest observes only actual native lock contention.
func MaintenanceWaitContextForTest(ctx context.Context, waiting func()) context.Context {
	return context.WithValue(ctx, continuityWaitObserverKey{}, waiting)
}

// LeaveMaintenancePreparedForTest interrupts the real native writer after its
// prepared witness is durable and before the database transaction commits.
func LeaveMaintenancePreparedForTest(ctx context.Context, s *Store) error {
	interrupted := errors.New("interrupted after prepared witness")
	before := s.continuity.checkpoint
	s.continuity.checkpoint = func(at string) error {
		if at == "prepared" {
			return interrupted
		}
		return nil
	}
	defer func() { s.continuity.checkpoint = before }()
	err := s.write(ctx, func(c *sql.Conn) error {
		_, err := c.ExecContext(ctx, `UPDATE adhoc_run_epochs SET generation_counter=generation_counter+1`)
		return err
	})
	if errors.Is(err, interrupted) {
		return nil
	}
	return errors.Join(err, ErrConflict)
}
