package sqlite

import (
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSchedulerProducer_Migration(t *testing.T) {
	s := newTestStore(t)
	var count int
	if err := s.db.QueryRow("SELECT count(*) FROM pragma_table_info('dispatch_session_reservations') WHERE name IN ('reservation_kind','scheduler_receipt')").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("grant-or-negative reservation columns missing: %d", count)
	}
	// An ungranted seal uses NULL task/session/token, never synthetic entities.
	_, err := s.db.Exec(`INSERT INTO dispatch_session_reservations(preparation_id,request_digest,request,provider_namespace,repo_root,reservation_kind,state,scheduler_receipt,created_at,updated_at) VALUES('negative','digest','{}','provider','/project','scheduler_lease','sealed_no_grant','{}','now','now')`)
	if err != nil {
		t.Fatalf("schema cannot represent taskless negative seal: %v", err)
	}
	_, err = s.db.Exec(`INSERT INTO dispatch_session_reservations(preparation_id,request_digest,request,provider_namespace,repo_root,reservation_kind,state,created_at,updated_at) VALUES('invalid-session','digest','{}','provider','/project','work_session','reserved','now','now')`)
	if err == nil {
		t.Fatal("work_session constraints weakened by taskless scheduler union")
	}
}

func TestSchedulerProducer_MigrationHistoricalAuthority(t *testing.T) {
	s := newTestStore(t)
	freshDiscoverySchema := schedulerDiscoverySchemaSnapshot(t, s.db)
	// These are the unchanged historical execution-ledger declarations from
	// before scheduler reservation resolution, not the new table rebuild DDL.
	for _, statement := range []string{"DROP TRIGGER dispatch_task_delete_guard", "DROP TABLE dispatch_lifecycle_handles", "DROP TABLE dispatch_lifecycle_receipts", "DROP TABLE dispatch_session_reservations", dispatchExecutionAllTablesDDL + dispatchExecutionDeleteTriggerDDL} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	task := sessionTask(t, s)
	at := time.Now().UTC()
	clock := func() time.Time { return at }
	acquisition, _ := schedulerGrant(t, s, task.ID, clock)
	command := schedulerParams(t, acquisition, "progress")
	first, err := s.ApplySchedulerLifecycle(t.Context(), command, clock, schedulerProgress(t.Context(), task.ID))
	if err != nil {
		t.Fatal(err)
	}
	columns := map[string][]columnTuple{}
	values := map[string]map[string]string{}
	for _, table := range []string{"dispatch_lifecycle_handles", "dispatch_lifecycle_receipts"} {
		columns[table] = pragmaTableColumns(t, s.db, table)
		values[table] = selectColumnValues(t, s.db, table, columns[table])
	}
	if _, err = s.db.Exec("UPDATE _weft_meta SET value='67' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := New(s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := upgraded.Close(); err != nil {
			t.Error(err)
		}
	})
	assertSchedulerDiscoverySnapshot(t, upgraded.db, freshDiscoverySchema)
	for table, oldColumns := range columns {
		assertEveryColumnPreserved(t, "historical scheduler authority", upgraded.db, table, oldColumns, values[table])
	}
	replay, err := upgraded.ApplySchedulerLifecycle(t.Context(), command, clock, func(storage.Store, *daemonproto.SchedulerLifecycleReceipt) error {
		t.Error("migration replayed acknowledged effect")
		return nil
	})
	if err != nil || replay.Receipt != first.Receipt {
		t.Fatalf("migration lost exact old acquisition/receipt: %+v %v", replay, err)
	}
	var kind string
	if err = upgraded.db.QueryRow("SELECT type FROM pragma_table_info('dispatch_session_reservations') WHERE name='reservation_kind'").Scan(&kind); err != nil {
		t.Fatal("upgrade did not install reservation discriminator", err)
	}
}

func TestSchedulerProducer_MigrationRefusesLostLeaseEvidence(t *testing.T) {
	for _, stamp := range []string{"current", "61"} {
		t.Run(stamp, func(t *testing.T) {
			s := newTestStore(t)
			contract, err := s.SchedulerLifecycleContract(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			request := daemonproto.SchedulerLeaseParams{Version: 2, Action: "resolve", ReservationID: "retained-negative", ProviderNamespace: contract.ProviderNamespace, RepoRoot: s.WorkflowProjectRoot(), ProducerID: "producer-a"}
			request.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(request)
			if err != nil {
				t.Fatal(err)
			}
			seal, err := s.ResolveSchedulerLease(t.Context(), request, "daemon", time.Minute, time.Now, nil, nil)
			if err != nil || seal.State != "sealed_no_grant" {
				t.Fatalf("negative was not committed: %+v %v", seal, err)
			}
			if _, err = s.db.Exec("DROP TABLE dispatch_session_reservations"); err != nil {
				t.Fatal(err)
			}
			if stamp != "current" {
				if _, err = s.db.Exec("UPDATE _weft_meta SET value=? WHERE key='schema_version'", stamp); err != nil {
					t.Fatal(err)
				}
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := New(s.dbPath, s.projectRoot, false)
			if reopened != nil {
				if closeErr := reopened.Close(); closeErr != nil {
					t.Error(closeErr)
				}
			}
			var incompatible *IncompatibleDatabaseError
			if !errors.As(err, &incompatible) {
				t.Fatalf("lost durable negative evidence was repaired or lacked typed refusal: %v", err)
			}
		})
	}
}
