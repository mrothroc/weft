package storeinit_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestOpenSQLiteRestampedV71ProcessRecoverySuccessor(t *testing.T) {
	for _, tc := range []struct {
		name, extraColumn string
	}{
		{name: "released"},
		{name: "unknown_queue_column", extraColumn: "ALTER TABLE task_queue ADD COLUMN unrelated_successor TEXT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "restamped.db")
			store, err := storeinit.OpenSQLite(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			db := store.(*sqlite.SQLiteStore).DB()
			if tc.extraColumn != "" {
				if _, err := db.Exec(tc.extraColumn); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Exec("UPDATE _weft_meta SET value='71' WHERE key='schema_version'"); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}

			reopened, err := storeinit.OpenSQLite(path, root, false)
			if reopened != nil {
				defer func() { _ = reopened.Close() }()
			}
			if tc.extraColumn == "" {
				if err != nil {
					t.Fatalf("released successor was refused: %v", err)
				}
				return
			}
			if err == nil || reopened != nil {
				t.Fatal("production opener accepted a restamped successor with an unrelated task_queue column")
			}
			if !strings.Contains(err.Error(), "unknown process recovery successor shape") || !strings.Contains(err.Error(), "task_queue") {
				t.Fatalf("expected a named refusal for the unknown successor shape: %v", err)
			}
			raw, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = raw.Close() }()
			var version int
			if err := raw.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != 71 {
				t.Fatalf("refused store schema version = %d, %v", version, err)
			}
		})
	}
}

func TestOpenSQLiteProcessRecoveryUpgradeV71PreservesLiveHolds(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "upgrade.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../storage/sqlite/testdata/process_recovery_v71.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 1, 12, 0, 0, 123, time.UTC)
	for _, id := range []string{"held-a", "held-b", "released"} {
		h := storage.ProcessHold{ID: id, Provider: "weft-local", WorkerID: "worker", Root: root, HostNamespace: "local", QueueID: id, TaskID: id, RunID: id, Attempt: 2, ExecutionID: id, Lease: executor.LeaseRef{Token: id, Generation: "7"}, MaterialRoot: root, HeldAt: at, ObservedAt: &at, Drain: public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}, Reason: "retained evidence " + id}, CheckpointState: "absent"}
		var checkpoint, digest any
		if id == "held-a" {
			body := []byte(`{"retained":"historical checkpoint bytes"}`)
			sum := sha256.Sum256(body)
			checkpoint, digest = body, hex.EncodeToString(sum[:])
			h.CheckpointState = "retained"
			h.RetainedCheckpointJSON = body
			h.RetainedCheckpointDigest = digest.(string)
		}
		binding, _ := json.Marshal(h)
		drain, _ := json.Marshal(h.Drain)
		if _, err = db.Exec("INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,run_id,run_attempt,placement,project_root,process_drain_hold_required) VALUES(?,?,'{}','leased','worker',7,?,2,'pool',?,1)", id, id, id, root); err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`INSERT INTO worker_process_holds(hold_id,provider,worker_id,registered_root,host_namespace,queue_id,task_id,run_id,run_attempt,execution_id,lease_token,lease_generation,retirement_generation,session_id,workspace_id,workspace_root,material_root,held_at,observed_at,binding_json,process_drain_json,checkpoint_state,retained_checkpoint_json,retained_checkpoint_digest) VALUES(?,'weft-local','worker',?,'local',?,?,?,2,?,?,7,7,'','','',?,?,?,?,?,?,?,?)`, id, root, id, id, id, id, id, root, timefmt.Format(at), timefmt.Format(at), binding, string(drain), h.CheckpointState, checkpoint, digest); err != nil {
			t.Fatal(err)
		}
	}
	intent := public.WorkerReleaseHoldParams{HoldID: "released", ExpectedHoldRevision: 1, OperationID: uuid.NewString(), Reason: "historical audited decision"}
	snapshot := public.WorkerHoldReleaseSnapshot{CapturedAt: at, RetainedObservedAt: &at, ProcessDrain: public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}, Reason: "retained evidence released"}, FreshCensusState: "unavailable", UnavailableReason: "no_authenticated_engine_host_observer"}
	snapshotDigest, err := public.WorkerHoldReleaseSnapshotDigest(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	receipt := public.WorkerReleaseHoldResult{Audit: public.WorkerHoldReleaseAudit{AuditID: uuid.NewString(), OperationID: intent.OperationID, Provider: "weft-local", WorkerID: "worker", HoldID: "released", ExpectedHoldRevision: 1, ResultingHoldRevision: 2, Actor: "uid:123", ActorSource: "local_os_project_owner", Reason: intent.Reason, RecordedAt: at, TaskID: "released", RunID: "released", ExecutionID: "released", LeaseID: coreworker.LeaseID(executor.LeaseRef{Token: "released", Generation: "7"}), Disposition: "operator_released_unproven", QueueEffect: "not_runnable", Snapshot: snapshot, SnapshotDigest: snapshotDigest}}
	receiptRaw, _ := json.Marshal(receipt)
	if _, err = public.DecodeWorkerReleaseHoldResult(receiptRaw); err != nil {
		t.Fatal(err)
	}
	snapshotRaw, _ := json.Marshal(snapshot)
	intentRaw, _ := json.Marshal(struct {
		Params public.WorkerReleaseHoldParams
		Actor  string
	}{intent, "uid:123"})
	sum := sha256.Sum256(intentRaw)
	if _, err = db.Exec(`UPDATE worker_process_holds SET capacity_state='operator_released_unproven',hold_revision=2,release_operation_id=?,release_intent_digest=?,release_audit_id=?,release_actor='uid:123',release_actor_source='local_os_project_owner',release_reason=?,released_at=?,release_snapshot_json=?,release_snapshot_digest=?,release_queue_effect='not_runnable',release_receipt_json=? WHERE hold_id='released'`, intent.OperationID, hex.EncodeToString(sum[:]), receipt.Audit.AuditID, intent.Reason, timefmt.Format(at), string(snapshotRaw), snapshotDigest, string(receiptRaw)); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query("PRAGMA table_info(worker_process_holds)")
	if err != nil {
		t.Fatal(err)
	}
	var columns []string
	for rows.Next() {
		var cid, required, pk int
		var name, kind string
		var def any
		if err = rows.Scan(&cid, &name, &kind, &required, &def, &pk); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, name)
	}
	if err = rows.Close(); err != nil {
		t.Fatal(err)
	}
	snapshotRows := func(db *sql.DB) [][]any {
		t.Helper()
		rows, err := db.Query("SELECT " + strings.Join(columns, ",") + " FROM worker_process_holds ORDER BY hold_id")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var result [][]any
		for rows.Next() {
			values := make([]any, len(columns))
			targets := make([]any, len(columns))
			for i := range values {
				targets[i] = &values[i]
			}
			if err = rows.Scan(targets...); err != nil {
				t.Fatal(err)
			}
			result = append(result, values)
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := snapshotRows(db)
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	native := s.(*sqlite.SQLiteStore)
	if !reflect.DeepEqual(before, snapshotRows(native.DB())) {
		t.Fatal("upgrade changed historical hold bytes")
	}
	var invented int
	if err = native.DB().QueryRow("SELECT count(*) FROM task_queue WHERE process_drain_version<>0 OR process_host_json IS NOT NULL").Scan(&invented); err != nil || invented != 0 {
		t.Fatal("upgrade invented historical selection", err)
	}
	for _, table := range []string{"worker_process_launches", "worker_process_recovery_operations"} {
		if err = native.DB().QueryRow("SELECT count(*) FROM " + table).Scan(&invented); err != nil || invented != 0 {
			t.Fatal("upgrade invented recovery records", err)
		}
	}
	holds, err := s.(storage.ProcessHoldReader).ListProcessHolds(t.Context())
	if err != nil || len(holds) != 3 {
		t.Fatal("upgrade lost holds", err)
	}
	for _, h := range holds {
		if h.Recovery != nil || h.PendingCensusID != "" {
			t.Fatal("upgrade invented recovery authority")
		}
		if h.ID != "released" && (h.CapacityState != "held" || h.Revision != 1) {
			t.Fatal("historical held state changed")
		}
	}
	if err = s.WithTx(t.Context(), func(tx storage.Store) error {
		p := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: "held-a", ExpectedHoldRevision: 1, OperationID: uuid.NewString(), RecoveryDigest: strings.Repeat("c", 64), Host: public.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}}
		_, e := tx.(storage.ProcessRecoveryWriter).ApplyProcessRecovery(t.Context(), p, "uid:123", time.Now, nil)
		return e
	}); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("historical census accepted", err)
	}
	if err = s.WithTx(t.Context(), func(tx storage.Store) error {
		r, e := tx.(storage.ProcessHoldReleaser).ReleaseProcessHold(context.Background(), intent, "uid:123", time.Now, nil)
		if e == nil && (!r.Replayed || !reflect.DeepEqual(r.Audit, receipt.Audit)) {
			t.Fatal("historical receipt replay changed")
		}
		return e
	}); err != nil {
		t.Fatal(err)
	}
	intent.HoldID, intent.OperationID = "held-a", uuid.NewString()
	if err = s.WithTx(t.Context(), func(tx storage.Store) error {
		_, e := tx.(storage.ProcessHoldReleaser).ReleaseProcessHold(context.Background(), intent, "uid:123", time.Now, nil)
		return e
	}); err != nil {
		t.Fatal("historical audited release failed", err)
	}
}
