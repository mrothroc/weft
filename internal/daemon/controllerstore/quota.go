package controllerstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/timefmt"
)

// Limits apply to one watched entity. Zero fields select the defaults.
type Limits struct {
	Concurrent int
	EngineTime time.Duration
}

type Decision string

const (
	Reserved        Decision = "reserved"
	AlreadyReserved Decision = "already_reserved"
	AlreadySettled  Decision = "already_settled"
	WaitForSlot     Decision = "wait_for_slot"
	WaitForBudget   Decision = "wait_for_budget"
)

// Reserve holds the whole-run timeout across all stages and retries. Only
// Reserved grants a new admission. A replay cannot enlarge the original hold.
func (s *Store) Reserve(ctx context.Context, ref entity.Ref, key string, timeout time.Duration, at time.Time, limits Limits) (Decision, error) {
	if strings.TrimSpace(string(ref.Kind)) == "" || strings.TrimSpace(ref.ID) == "" || strings.TrimSpace(key) == "" || timeout <= 0 || at.IsZero() || limits.Concurrent < 0 || limits.EngineTime < 0 {
		return "", errors.New("invalid controller quota request")
	}
	if limits.Concurrent == 0 {
		limits.Concurrent = 1
	}
	if limits.EngineTime == 0 {
		limits.EngineTime = 480 * time.Minute
	}
	var decision Decision
	err := s.write(ctx, func(tx *sql.Tx) error {
		var settled bool
		err := tx.QueryRowContext(ctx, `SELECT settled_at IS NOT NULL FROM controller_admissions
 WHERE kind=? AND entity_id=? AND admission_key=?`, ref.Kind, ref.ID, key).Scan(&settled)
		if err == nil {
			decision = AlreadyReserved
			if settled {
				decision = AlreadySettled
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		// Unsettled holds have no expiry. Charge final usage to the instant of
		// settlement, even when a later recovery pass supplies the evidence.
		var active int
		var charged time.Duration
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*)-COUNT(settled_at),
 COALESCE(SUM(COALESCE(used_ns,timeout_ns)),0) FROM controller_admissions
 WHERE kind=? AND entity_id=? AND (settled_at IS NULL OR settled_at>?)`,
			ref.Kind, ref.ID, timefmt.Format(at.Add(-24*time.Hour))).Scan(&active, &charged)
		if err != nil {
			return err
		}
		if active >= limits.Concurrent {
			decision = WaitForSlot
			return nil
		}
		if timeout > limits.EngineTime-charged {
			decision = WaitForBudget
			return nil
		}

		_, err = tx.ExecContext(ctx, `INSERT INTO controller_admissions(kind,entity_id,admission_key,timeout_ns)
 VALUES(?,?,?,?)`, ref.Kind, ref.ID, key, timeout)
		decision = Reserved
		return err
	})
	if err != nil {
		return "", err
	}
	return decision, nil
}

// Pending lists the keys a recovery pass must check for settlement and drain.
func (s *Store) Pending(ctx context.Context, ref entity.Ref) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT admission_key FROM controller_admissions
 WHERE kind=? AND entity_id=? AND settled_at IS NULL ORDER BY admission_key`, ref.Kind, ref.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// Observation carries confirmed settlement time (zero if unknown), process
// drain evidence and total engine time across the run.
type Observation struct {
	SettledAt time.Time
	Drained   bool
	Used      time.Duration
}

// Observe returns true only for the pass that replaces a hold with usage.
func (s *Store) Observe(ctx context.Context, ref entity.Ref, key string, o Observation) (bool, error) {
	if o.SettledAt.IsZero() || !o.Drained {
		return false, nil
	}
	if o.Used < 0 {
		return false, errors.New("negative engine usage")
	}
	var changed int64
	err := s.write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE controller_admissions SET settled_at=?,used_ns=?
 WHERE kind=? AND entity_id=? AND admission_key=? AND settled_at IS NULL`, timefmt.Format(o.SettledAt), o.Used, ref.Kind, ref.ID, key)
		if err != nil {
			return err
		}
		changed, err = result.RowsAffected()
		return err
	})
	return err == nil && changed == 1, err
}
