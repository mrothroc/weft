package sqlite

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDispatchSchemaReplayRefusesMissingEvidence(t *testing.T) {
	for _, stamp := range []string{"23", "33", "61", "62", "63", "67", "68"} {
		// Every declared table, index and trigger is retained protocol evidence.
		statements := strings.Split(schedulerCancelTablesDDL, ";")
		statements = append(statements, dispatchExecutionDeleteTriggerDDL)
		for _, statement := range statements {
			fields := strings.Fields(statement)
			if len(fields) == 0 {
				continue
			}
			kind, name := fields[1], fields[2]
			if kind == "UNIQUE" {
				kind, name = "INDEX", fields[3]
			}
			t.Run(stamp+"/"+name, func(t *testing.T) {
				s := newTestStore(t)
				task := sessionTask(t, s)
				now := time.Now().UTC()
				clock := func() time.Time { return now }
				a, _ := schedulerGrant(t, s, task.ID, clock)
				if _, err := s.ApplySchedulerLifecycle(t.Context(), schedulerParams(t, a, "progress"), clock, schedulerProgress(t.Context(), task.ID)); err != nil {
					t.Fatal(err)
				}
				other := sessionTask(t, s)
				if _, err := s.ReserveDispatchSession(t.Context(), reservationParams(t, s, other.ID)); err != nil {
					t.Fatal(err)
				}
				counts := map[string]int{}
				for _, table := range []string{"dispatch_session_reservations", "dispatch_lifecycle_handles", "dispatch_lifecycle_receipts"} {
					var n int
					if err := s.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
						t.Fatal(err)
					}
					if n == 0 {
						t.Fatalf("unpopulated evidence fixture: %s", table)
					}
					counts[table] = n
				}
				if _, err := s.db.Exec("DROP " + kind + " " + name); err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.Exec("UPDATE _weft_meta SET value=? WHERE key='schema_version'", stamp); err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				opened, err := New(s.dbPath, s.projectRoot, false)
				if opened != nil {
					if closeErr := opened.Close(); closeErr != nil {
						t.Error(closeErr)
					}
				}
				var incompatible *IncompatibleDatabaseError
				if !errors.As(err, &incompatible) || !strings.Contains(err.Error(), name) {
					t.Errorf("missing retained evidence must have typed refusal naming %s: %v", name, err)
				}
				raw, err := sql.Open("sqlite", s.dbPath)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := raw.Close(); err != nil {
						t.Error(err)
					}
				}()
				var n int
				if err := raw.QueryRow("SELECT count(*) FROM sqlite_master WHERE name=?", name).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if n != 0 {
					t.Errorf("lost evidence %s was silently recreated", name)
				}
				var actual string
				if err := raw.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&actual); err != nil {
					t.Fatal(err)
				}
				if actual != stamp {
					t.Errorf("refusal advanced schema marker: %s", actual)
				}
				for table, count := range counts {
					if table == name {
						continue
					}
					if err := raw.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
						t.Fatal(err)
					}
					if n != count {
						t.Errorf("surviving %s evidence changed: %d want %d", table, n, count)
					}
				}
			})
		}
	}
}
