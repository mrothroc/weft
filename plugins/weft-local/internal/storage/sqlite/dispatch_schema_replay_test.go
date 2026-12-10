package sqlite

import (
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestDispatchSchemaReplayPreservesCurrentLedger(t *testing.T) {
	for _, stamp := range []string{"57", "61", "62", "63"} {
		t.Run(stamp, func(t *testing.T) {
			s := newTestStore(t)
			task := sessionTask(t, s)
			now := time.Now().UTC()
			clock := func() time.Time { return now }
			a, _ := schedulerGrant(t, s, task.ID, clock)
			p := schedulerParams(t, a, "progress")
			first, err := s.ApplySchedulerLifecycle(t.Context(), p, clock, schedulerProgress(t.Context(), task.ID))
			if err != nil {
				t.Fatal(err)
			}
			columns := map[string][]columnTuple{}
			values := map[string]map[string]string{}
			for _, table := range []string{"dispatch_lifecycle_handles", "dispatch_lifecycle_receipts"} {
				columns[table] = pragmaTableColumns(t, s.db, table)
				values[table] = selectColumnValues(t, s.db, table, columns[table])
			}
			if _, err = s.db.Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, stamp); err != nil {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := New(s.dbPath, s.projectRoot, false)
			if err != nil {
				t.Fatal("legitimate current ledger with older stamp refused", err)
			}
			t.Cleanup(func() {
				if err := reopened.Close(); err != nil {
					t.Error(err)
				}
			})
			for table, cols := range columns {
				assertEveryColumnPreserved(t, "restamped current ledger", reopened.db, table, cols, values[table])
			}
			replayed, err := reopened.ApplySchedulerLifecycle(t.Context(), p, clock, func(storage.Store, *daemonproto.SchedulerLifecycleReceipt) error {
				t.Error("schema replay repeated an acknowledged effect")
				return nil
			})
			if err != nil || replayed.Receipt != first.Receipt {
				t.Fatal("schema replay lost current authority or immutable receipt", err)
			}
			if _, err = reopened.db.Exec(`DELETE FROM tasks WHERE id=?`, task.ID); err == nil || !strings.Contains(err.Error(), "dispatch_lifecycle_busy") {
				t.Fatal("schema replay weakened current scheduler delete guard", err)
			}
		})
	}
}

func TestDispatchSchemaReplayRefusesIncompatibleObjects(t *testing.T) {
	for _, stamp := range []string{"61", "62", "63"} {
		for _, object := range []string{"handles", "receipts", "index", "trigger"} {
			t.Run(stamp+"/"+object, func(t *testing.T) {
				s := newTestStore(t)
				queries := map[string][]string{
					"handles":  {`ALTER TABLE dispatch_lifecycle_handles ADD COLUMN incompatible TEXT`},
					"receipts": {`ALTER TABLE dispatch_lifecycle_receipts ADD COLUMN incompatible TEXT`},
					"index":    {`DROP INDEX dispatch_lifecycle_task_owner`, `CREATE UNIQUE INDEX dispatch_lifecycle_task_owner ON dispatch_lifecycle_handles(handle_token)`},
					"trigger":  {`DROP TRIGGER dispatch_task_delete_guard`, `CREATE TRIGGER dispatch_task_delete_guard BEFORE DELETE ON tasks BEGIN SELECT 1; END`},
				}
				for _, q := range queries[object] {
					if _, err := s.db.Exec(q); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := s.db.Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, stamp); err != nil {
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
				if err == nil || !strings.Contains(err.Error(), "incompatible dispatch lifecycle schema") {
					t.Fatal("incompatible ledger object was not refused clearly", err)
				}
			})
		}
	}
}

func TestSQLiteStoreCloseAfterInitializationError(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.db.Exec(`UPDATE _weft_meta SET value='invalid' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	failed, err := New(s.dbPath, s.projectRoot, false)
	if err == nil || failed != nil {
		t.Fatalf("fixture must return an initialization error and nil store: store=%v err=%v", failed != nil, err)
	}
	if err := failed.Close(); err != nil {
		t.Fatal("cleanup after initialization failure", err)
	}
	var zero SQLiteStore
	if err := zero.Close(); err != nil {
		t.Fatal("cleanup of uninitialized store", err)
	}
}

func TestDispatchSchemaReplayValidatesReservations(t *testing.T) {
	for _, stamp := range []string{"61", "62", "63"} {
		for _, defect := range []struct {
			name    string
			queries []string
		}{
			{"missing_table", []string{`DROP TABLE dispatch_session_reservations`}},
			{"missing_index", []string{`DROP INDEX dispatch_reservation_slot`}},
			{"incompatible_table", []string{`ALTER TABLE dispatch_session_reservations ADD COLUMN incompatible TEXT`}},
			{"incompatible_index", []string{`DROP INDEX dispatch_reservation_slot`, `CREATE UNIQUE INDEX dispatch_reservation_slot ON dispatch_session_reservations(ownership_token)`}},
		} {
			t.Run(stamp+"/"+defect.name, func(t *testing.T) {
				s := newTestStore(t)
				for _, query := range defect.queries {
					if _, err := s.db.Exec(query); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := s.db.Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, stamp); err != nil {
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
				if !errors.As(err, &incompatible) {
					t.Fatalf("lost or incompatible reservation evidence must refuse migration: %v", err)
				}
			})
		}
	}
}
