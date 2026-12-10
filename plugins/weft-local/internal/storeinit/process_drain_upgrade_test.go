package storeinit_test

import (
	"context"
	"database/sql"
	"errors"
	"github.com/google/uuid"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	pluginmigrations "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/migrations"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestOpenSQLite_V69ToV70ProcessDrainUpgrade(t *testing.T) {
	for _, priorLedger := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing-ledger", true: "existing-ledger"}[priorLedger], func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "historical.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile("../storage/sqlite/testdata/process_drain_v69.sql")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(string(raw)); err != nil {
				t.Fatal(err)
			}
			if priorLedger {
				if err := pluginmigrations.Run(db); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Exec("INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,run_id,run_attempt,placement,project_root) VALUES('queue','task','{}','leased','worker',7,'run',2,'pool',?)", root); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := storeinit.OpenSQLite(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			opened := s.(*sqlite.SQLiteStore)
			var version int
			if err := opened.DB().QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != sqlite.RegisteredSchemaVersion() {
				t.Fatalf("production upgrade: %d/%v", version, err)
			}
			applied, err := pluginmigrations.AppliedStepNames(opened.DB())
			if err != nil {
				t.Fatal("cohabitation missing", err)
			}
			wantSteps := map[string]bool{}
			for _, step := range pluginmigrations.Steps {
				wantSteps[step.Name] = true
			}
			for _, step := range applied {
				delete(wantSteps, step)
			}
			if len(wantSteps) != 0 {
				t.Fatal("production opener omitted cohabitation steps")
			}
			var legacyPolicy int
			if err := opened.DB().QueryRow("SELECT process_drain_hold_required FROM task_queue WHERE id='queue'").Scan(&legacyPolicy); err != nil || legacyPolicy != 0 {
				t.Fatal("pre-v70 acquisition enrolled", err)
			}
			// A NEW declared-policy grant is issued only after the real upgrade.
			if _, err := opened.DB().Exec("INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,run_id,run_attempt,placement,project_root,process_drain_hold_required) VALUES('queue-v70','task','{}','leased','worker',8,'run-v70',1,'pool',?,1)", root); err != nil {
				t.Fatal(err)
			}
			hold := storage.ProcessHold{
				ID: "hold", Provider: "weft-local", WorkerID: "worker", Root: root, QueueID: "queue-v70", TaskID: "task",
				RunID: "run-v70", Attempt: 1, ExecutionID: "execution", Lease: executor.LeaseRef{Token: "public-opaque-token", Generation: "8"},
				MaterialRoot: root, HeldAt: time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC),
				Drain: public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}},
			}
			ctx := executor.WithLeaseBinding(context.Background(), executor.LeaseBinding{TaskID: hold.TaskID, ExecutionID: hold.ExecutionID, Lease: hold.Lease, Run: executor.RunBinding{RunID: hold.RunID, Attempt: hold.Attempt}})
			var saved storage.ProcessHold
			if err := s.WithTx(ctx, func(tx storage.Store) error {
				var err error
				saved, err = tx.(storage.ProcessHoldWriter).PreserveProcessHold(ctx, hold)
				return err
			}); err != nil {
				t.Fatal("typed hold write", err)
			}
			if saved.Revision != 1 || saved.CapacityState != "held" || saved.MaterialState != "unknown" || saved.RetirementGeneration != "8" {
				t.Fatalf("invalid new hold state: %+v", saved)
			}
			if _, err := s.(storage.ProcessHoldReader).GetProcessHold(ctx, "hold"); err != nil {
				t.Fatal(err)
			}
			rollback := errors.New("rollback")
			if err := s.WithTx(ctx, func(tx storage.Store) error {
				bad := hold
				bad.ID = "other"
				bad.QueueID = "not-owned"
				_, err := tx.(storage.ProcessHoldWriter).PreserveProcessHold(ctx, bad)
				if err == nil {
					return rollback
				}
				return rollback
			}); !errors.Is(err, rollback) {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = storeinit.OpenSQLite(path, root, false)
			if err != nil {
				t.Fatal("production reopen", err)
			}
			defer func() { _ = s.Close() }()
			got, err := s.(storage.ProcessHoldReader).GetProcessHold(ctx, "hold")
			if err != nil || got == nil || !got.Equal(saved) {
				t.Fatalf("hold changed across reopen: %v", err)
			}
			if _, err := s.(storage.ProcessHoldReader).GetProcessHold(ctx, "other"); !errors.Is(err, storage.ErrProcessHoldNotFound) {
				t.Fatal("rollback leaked", err)
			}
			if err := s.WithTx(ctx, func(tx storage.Store) error {
				again, err := tx.(storage.ProcessHoldWriter).PreserveProcessHold(ctx, hold)
				if err != nil {
					return err
				}
				if !again.Equal(saved) {
					t.Fatal("redelivery changed debt")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			// The same production opener must preserve the immutable operator
			// receipt and exact retry after process restart, not just the DDL.
			intent := public.WorkerReleaseHoldParams{HoldID: "hold", ExpectedHoldRevision: 1, OperationID: uuid.NewString(), Reason: "explicit upgrade fixture release"}
			var receipt public.WorkerReleaseHoldResult
			if err := s.WithTx(context.Background(), func(tx storage.Store) error {
				var e error
				receipt, e = tx.(storage.ProcessHoldReleaser).ReleaseProcessHold(context.Background(), intent, "uid:123", time.Now, nil)
				return e
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = storeinit.OpenSQLite(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			var replay public.WorkerReleaseHoldResult
			if err := s.WithTx(context.Background(), func(tx storage.Store) error {
				var e error
				replay, e = tx.(storage.ProcessHoldReleaser).ReleaseProcessHold(context.Background(), intent, "uid:123", time.Now, nil)
				return e
			}); err != nil {
				t.Fatal(err)
			}
			if !replay.Replayed || !reflect.DeepEqual(receipt.Audit, replay.Audit) {
				t.Fatal("production reopen lost immutable audit")
			}

		})
	}
}
