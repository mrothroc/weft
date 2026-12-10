package admissionstore

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// Bootstrap and capacity readers share the same refusal boundary, including
// when an unrelated missing object sends initialization down the slow path.
func TestSchedulerProducer_CapacityJournalBootstrapRefusesLostEvidence(t *testing.T) {
	for _, slow := range []bool{false, true} {
		path := "warm"
		if slow {
			path = "slow"
		}
		t.Run(path, func(t *testing.T) {
			for _, tamper := range []string{"future_marker", "missing_index", "missing_outstanding_index", "missing_trigger"} {
				t.Run(tamper, func(t *testing.T) {
					s := New(filepath.Join(t.TempDir(), "daemon.db"))
					request := capacityRequest(t, filepath.Dir(s.path), "retained")
					if _, _, err := s.ReserveSchedulerCapacity(t.Context(), request, 1); err != nil {
						t.Fatal(err)
					}
					if err := s.immediate(t.Context(), func(c *sql.Conn) error {
						if slow {
							if _, err := c.ExecContext(t.Context(), "DROP INDEX dispatch_enqueue_attempts_run"); err != nil {
								return err
							}
						}
						statement := "UPDATE _dispatch_admission_meta SET value='future' WHERE key='scheduler_capacity_schema_version'"
						if tamper == "missing_index" {
							statement = "DROP INDEX dispatch_scheduler_capacity_active_occurrence"
						}
						if tamper == "missing_outstanding_index" {
							statement = "DROP INDEX dispatch_scheduler_capacity_outstanding"
						}
						if tamper == "missing_trigger" {
							statement = "DROP TRIGGER dispatch_scheduler_capacity_retired_immutable"
						}
						_, err := c.ExecContext(t.Context(), statement)
						return err
					}); err != nil {
						t.Fatal(err)
					}
					if err := New(s.path).Initialize(t.Context()); !errors.Is(err, ErrConflict) {
						t.Fatalf("bootstrap did not refuse uninterpretable capacity evidence: %v", err)
					}
					if err := s.immediate(t.Context(), func(c *sql.Conn) error {
						var count int
						if err := c.QueryRowContext(t.Context(), "SELECT count(*) FROM dispatch_scheduler_capacity WHERE reservation_id=? AND retired_at IS NULL", request.ReservationID).Scan(&count); err != nil {
							return err
						}
						if count != 1 {
							t.Fatalf("refusal lost retained reservation: %d", count)
						}
						if tamper == "future_marker" {
							var marker string
							if err := c.QueryRowContext(t.Context(), "SELECT value FROM _dispatch_admission_meta WHERE key='scheduler_capacity_schema_version'").Scan(&marker); err != nil {
								return err
							}
							if marker != "future" {
								t.Fatalf("refusal rewrote future marker: %q", marker)
							}
						} else {
							name := "dispatch_scheduler_capacity_active_occurrence"
							if tamper == "missing_outstanding_index" {
								name = "dispatch_scheduler_capacity_outstanding"
							}
							if tamper == "missing_trigger" {
								name = "dispatch_scheduler_capacity_retired_immutable"
							}
							if err := c.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_master WHERE name=?", name).Scan(&count); err != nil {
								return err
							}
							if count != 0 {
								t.Fatalf("refusal silently recreated lost object %s", name)
							}
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}
}
