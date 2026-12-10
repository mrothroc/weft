package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

type scopedResumeCheckpoints struct {
	base    executor.CheckpointStore
	b       *daemonWorkerBackend
	deleted chan struct{}
}

func (s scopedResumeCheckpoints) LoadCheckpoint(ctx context.Context, id string) (*executor.GateCheckpoint, error) {
	return s.base.LoadCheckpoint(ctx, id)
}
func (s scopedResumeCheckpoints) ListCheckpoints(ctx context.Context) ([]executor.GateCheckpoint, error) {
	return s.base.ListCheckpoints(ctx)
}
func (s scopedResumeCheckpoints) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	return sqlite.NewLeaseCheckpointStore(s.b.ownerLeaser()).SaveCheckpoint(ctx, cp)
}
func (s scopedResumeCheckpoints) DeleteCheckpoint(ctx context.Context, id string) error {
	err := sqlite.NewLeaseCheckpointStore(s.b.ownerLeaser()).DeleteCheckpoint(ctx, id)
	if err == nil {
		select {
		case s.deleted <- struct{}{}:
		default:
		}
	}
	return err
}

type resumeCountingGates struct{ calls *atomic.Int32 }

func (g resumeCountingGates) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.calls.Add(1)
	res := &gate.RunResult{Accepted: true}
	for _, name := range names {
		res.Results = append(res.Results, gate.GateResult{GateName: name, Passed: true})
	}
	return res, nil
}

type resumeBootstrapBridge struct {
	*renewalLoopBridge
	ttl     time.Duration
	entered chan struct{}
	release <-chan struct{}
	calls   atomic.Int32
}

func (b *resumeBootstrapBridge) Register(ctx context.Context, id worker.WorkerIdentity) (worker.RegisterResponse, error) {
	response, err := b.renewalLoopBridge.Register(ctx, id)
	if err == nil && b.ttl != 0 {
		err = b.b.ownerLeaser().ConfigureLeaseClock(b.ttl, b.clock.read)
	}
	return response, err
}
func (b *resumeBootstrapBridge) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	ack, err := b.renewalLoopBridge.RenewLease(ctx, ref)
	if b.calls.Add(1) == 1 && b.entered != nil {
		close(b.entered)
		select {
		case <-b.release:
		case <-ctx.Done():
			return worker.LeaseRenewal{}, ctx.Err()
		}
	}
	return ack, err
}

func (b *resumeBootstrapBridge) Complete(ctx context.Context, token string, result executor.RunResult) error {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	row, err := b.b.store.GetTask(ctx, binding.TaskID)
	if err != nil {
		return err
	}
	if row.Status == model.TaskStatusClaimed {
		params := hostproto.BoundWorkerWorkflowStateParams{
			WorkerExecutionBinding:    daemonproto.BindingFromContext(ctx),
			WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: token, From: "claimed", State: "in_progress"},
		}
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		if _, err := b.b.handleWorkflowState(ctx, raw); err != nil {
			return err
		}
	}
	return b.renewalLoopBridge.Complete(ctx, token, result)
}

func TestRestartedWorkerResumesOnlyDurableAuthority(t *testing.T) {
	for _, condition := range []string{"healthy", "locked_checkpoint", "ceiling", "above_ceiling", "bootstrap_barrier", "generation", "identity", "root", "expiry"} {
		t.Run(condition, func(t *testing.T) {
			testRestartedWorkerResumeCondition(t, condition)
		})
	}
}
func TestDaemonWorker_ColdRebindEmptyObservationThenRelockRemainsReclaimable(t *testing.T) {
	testRestartedWorkerResumeCondition(t, "retained_pair")
}
func TestDaemonWorker_TerminalRetainedLockReclaimedAtGenerationLimit(t *testing.T) {
	testRestartedWorkerResumeCondition(t, "generation_limit")
}
func TestDaemonWorker_MigrationEraCheckpointLegacyRecovery(t *testing.T) {
	for _, arm := range []string{"cleanup_before_restart", "skip_cleanup"} {
		t.Run(arm, func(t *testing.T) { testRestartedWorkerResumeCondition(t, "migration_"+arm) })
	}
}
func testRestartedWorkerResumeCondition(t *testing.T, condition string) {
	store, root := newEscalateCrashStore(t)
	audit := newExecutionMutationAudit()
	t.Cleanup(func() { audit.check(t) })
	first := audit.track(t, newEscalateCrashBackend(t, store, root))
	registration, _ := json.Marshal(hostproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "same-holder", Labels: map[string]string{worker.ProjectRootLabel: root}}})
	if _, err := first.handleRegister(t.Context(), registration); err != nil {
		t.Fatal(err)
	}
	proj, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "durable resume"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := first.snapshotBinding().taskSvc.Create(t.Context(), model.CreateTask{ProjectID: proj.ID, Title: "checkpoint", Status: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	if err = first.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, ProjectRoot: root, RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	if condition == "generation_limit" {
		if _, err := store.DB().Exec(`UPDATE task_queue SET lease_generation=?`, int64(math.MaxInt64-2)); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := first.handleLease(t.Context(), redispatchRaceJSON(t, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1}))
	if err != nil {
		t.Fatal(err)
	}
	var lease daemonproto.WorkerLeaseResult
	if err = json.Unmarshal(raw, &lease); err != nil {
		t.Fatal(err)
	}

	if condition == "locked_checkpoint" || condition == "retained_pair" || condition == "generation_limit" {
		lock, marshalErr := json.Marshal(hostproto.LockParams{
			WorkerExecutionBinding: redispatchRaceBinding(lease),
			TaskID:                 task.ID, LockerID: "same-holder",
		})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if _, err = first.handleExecutionLock(t.Context(), lock); err != nil {
			t.Fatal("initial completion lock was not acquired:", err)
		}
	}
	if condition == "retained_pair" || condition == "generation_limit" {
		redispatchRaceMustCall(t, first.handleExecutionUnlock, hostproto.LockParams{WorkerExecutionBinding: redispatchRaceBinding(lease), TaskID: task.ID, LockerID: "same-holder"})
	}

	request, _ := json.Marshal(hostproto.LeaseTokenParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}, LeaseToken: lease.LeaseToken})
	if _, err = first.handleAck(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	base := sqlite.NewSQLiteCheckpointStore(store.DB())
	workspace := t.TempDir()
	cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: task.ID, LeaseToken: lease.LeaseToken, LeaseGeneration: lease.LeaseGeneration, ExecutionID: lease.ExecutionID, WorkspacePath: workspace, GateNames: []string{"inspect"}, RequiredEngine: "engine"})
	if err = base.SaveCheckpoint(t.Context(), cp); err != nil {
		t.Fatal(err)
	}
	if condition == "migration_cleanup_before_restart" || condition == "migration_skip_cleanup" {
		// Historical fixture data: a v54 checkpoint carries LockedBy without a record.
		if _, err := store.DB().Exec(`UPDATE tasks SET locked_by='same-holder' WHERE id=?`, task.ID); err != nil {
			t.Fatal(err)
		}
		store = migrateCheckpointFixtureV54(t, store, root)
		base = sqlite.NewSQLiteCheckpointStore(store.DB())
		if condition == "migration_cleanup_before_restart" {
			plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
			if err != nil {
				t.Fatal(err)
			}
			request := redispatchRaceJSON(t, map[string]string{"action": "unlock_legacy_completion_lock", "task_id": task.ID, "expected_holder": "same-holder", "agent_id": "*coordinator*", "operator": "upgrade operator", "reason": "quiesced migration cleanup"})
			if _, err := plugin.HandleRequest(t.Context(), "tasks", request); err != nil {
				t.Fatal(err)
			}
		}
		resumed := audit.track(t, newEscalateCrashBackend(t, store, root))
		redispatchRaceMustCall(t, resumed.handleRegister, hostproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "same-holder", Labels: map[string]string{worker.ProjectRootLabel: root}}})
		before, err := store.GetTask(t.Context(), task.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = resumed.handleRenew(t.Context(), redispatchRaceJSON(t, redispatchRaceBinding(lease)))
		var protocol *transport.ProtocolError
		if !errors.As(err, &protocol) || protocol.Details[daemonproto.ErrorKindDetailKey] != "run_identity_required" || protocol.Details["task_id"] != task.ID || protocol.Details["lease_id"] != worker.LeaseID(executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}) || protocol.Details["queue_id"] != nil {
			t.Fatalf("legacy saved grant was not refused: %v", err)
		}
		after, err := store.GetTask(t.Context(), task.ID)
		if err != nil || after.LockedBy != before.LockedBy || after.Status != before.Status || !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatal("legacy renewal changed task")
		}
		retained, err := base.LoadCheckpoint(t.Context(), task.ID)
		if err != nil || retained.ExecutionID != cp.ExecutionID {
			t.Fatal("legacy refusal lost recovery evidence")
		}
		return

	}

	switch condition {
	case "generation":
		_, err = store.DB().Exec(`UPDATE task_queue SET lease_generation=2`)
	case "identity":
		_, err = store.DB().Exec(`UPDATE task_queue SET leased_by='another-holder'`)
	case "root":
		_, err = store.DB().Exec(`UPDATE task_queue SET project_root='/another-root'`)
	case "expiry":
		_, err = store.DB().Exec(`UPDATE task_queue SET lease_expires_at=datetime('now','-1 minute')`)
	}
	if err != nil {
		t.Fatal(err)
	}
	second := audit.track(t, newEscalateCrashBackend(t, store, root))
	var grants, gates, engines atomic.Int32
	clock := &renewalClock{now: time.Now().UTC()}
	bridge := &resumeBootstrapBridge{renewalLoopBridge: &renewalLoopBridge{second, clock, &grants, make(chan time.Time, 16), make(chan time.Time, 16), nil}}
	accepted := condition == "migration_cleanup_before_restart" || condition == "healthy" || condition == "locked_checkpoint" || condition == "retained_pair" || condition == "generation_limit" || condition == "ceiling" || condition == "bootstrap_barrier"
	if condition == "ceiling" {
		bridge.ttl = worker.MaxResumeRenewalHeartbeatIntervals * time.Second
	}
	if condition == "above_ceiling" {
		bridge.ttl = worker.MaxResumeRenewalHeartbeatIntervals*time.Second + time.Nanosecond
	}
	var release chan struct{}
	if condition == "bootstrap_barrier" || condition == "retained_pair" || condition == "generation_limit" {
		bridge.entered = make(chan struct{})
		release = make(chan struct{})
		bridge.release = release
	}
	loop := worker.NewWorkerLoop(bridge, bridge, bridge, func(string) (executor.RuntimeEngine, error) { engines.Add(1); return nil, nil }, renewalWorkspace{root}, resumeCountingGates{&gates}, worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "same-holder", Labels: map[string]string{worker.ProjectRootLabel: root}}, 1, time.Millisecond, time.Millisecond)
	deleted := make(chan struct{}, 1)
	loop.SetCheckpointStore(scopedResumeCheckpoints{base, second, deleted})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lost := make(chan executor.LeaseLoss, 1)
	loop.SetLeaseLossObserver(func(loss executor.LeaseLoss, _ string) {
		select {
		case lost <- loss:
		default:
		}
		cancel()
	})
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	if condition == "bootstrap_barrier" || condition == "retained_pair" || condition == "generation_limit" {
		select {
		case <-bridge.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("bootstrap never reached acknowledgment barrier")
		}
		if condition == "retained_pair" || condition == "generation_limit" {
			redispatchRaceMustCall(t, first.handleExecutionLock, hostproto.LockParams{WorkerExecutionBinding: redispatchRaceBinding(lease), TaskID: task.ID, LockerID: "same-holder"})
		}

		row, getErr := store.GetTask(t.Context(), task.ID)
		retained, loadErr := base.LoadCheckpoint(t.Context(), task.ID)
		noEffects := engines.Load() == 0 && gates.Load() == 0 && grants.Load() == 0 && getErr == nil && row.Status != model.TaskStatusCompleted && loadErr == nil && retained.ExecutionID == cp.ExecutionID
		close(release)
		if !noEffects {
			t.Fatal("resume performed effects before bootstrap acknowledgment")
		}
	}
	var admissionFailure error
	if accepted {
		select {
		case <-deleted:
			cancel()
		case loss := <-lost:
			t.Fatalf("matching durable authority lost: %+v", loss)
		case <-time.After(5 * time.Second):
			t.Fatal("restart resume admitted no completion")
		}
	} else {
		select {
		case admissionFailure = <-done:
			var refusal *worker.RunAdmissionError
			if !errors.As(admissionFailure, &refusal) {
				t.Fatalf("expected saved-grant admission refusal: %v", admissionFailure)
			}
		case loss := <-lost:
			if condition == "above_ceiling" && loss.Reason != executor.LeaseLossRenewalUnavailable {
				t.Fatal("excessive bootstrap had wrong loss reason")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("invalid or excessive resume authority admitted")
		}
	}
	if admissionFailure == nil {
		select {
		case err = <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("resumed loop failed to stop")
		}
	}

	if engines.Load() != 0 {
		t.Fatal("checkpoint resume invoked executor")
	}
	if accepted {
		if gates.Load() != 1 {
			t.Fatal("rebound execution did not resume gates")
		}
		row, err := store.GetTask(t.Context(), task.ID)
		if err != nil || row.Status != model.TaskStatusCompleted {
			t.Fatal("rebound execution did not confirm completion")
		}
		if condition == "locked_checkpoint" {
			plugin, pluginErr := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
			if pluginErr != nil {
				t.Fatal(pluginErr)
			}
			reads := NewRegistry()
			RegisterPluginHandlers(reads, plugin)
			readFixture := &terminalLockFixture{t: t, audit: audit, taskID: task.ID, reads: reads}
			t.Logf("cold checkpoint terminal snapshot: task=%s queue=%s", readFixture.read("get"), readFixture.read("list_queue"))
			if readFixture.task().LockedBy != "" {
				t.Fatal("cold checkpoint resume retained its own completion lock")
			}
		}
	} else {
		if gates.Load() != 0 {
			t.Fatal("refused resume performed gate effects")
		}
		retained, err := base.LoadCheckpoint(t.Context(), task.ID)
		if err != nil || retained.ExecutionID != cp.ExecutionID || retained.LeaseGeneration != cp.LeaseGeneration {
			t.Fatal("resume loss deleted recovery checkpoint")
		}
		if _, err = os.Stat(workspace); err != nil {
			t.Fatal("resume loss removed workspace")
		}
	}
	if condition == "retained_pair" || condition == "generation_limit" {
		row, err := store.GetTask(t.Context(), task.ID)
		if err != nil || row.LockedBy != "same-holder" {
			t.Fatal("cold-rebind residual did not retain its own pair")
		}
		redispatchRaceMustCall(t, second.handleExecutionUnlock, hostproto.LockParams{WorkerExecutionBinding: redispatchRaceBinding(lease), TaskID: task.ID, LockerID: "same-holder"})
		if _, err := first.handleExecutionUnlock(t.Context(), redispatchRaceJSON(t, hostproto.LockParams{WorkerExecutionBinding: redispatchRaceBinding(lease), TaskID: task.ID, LockerID: "same-holder"})); err == nil {
			t.Fatal("old active unlock accepted completed acquisition")
		}

		plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
		if err != nil {
			t.Fatal(err)
		}
		reads := NewRegistry()
		RegisterPluginHandlers(reads, plugin)
		if _, err := RegisterDaemonDispatchMCPHandlers(reads, plugin); err != nil {
			t.Fatal(err)
		}
		f := &terminalLockFixture{t: t, audit: audit, store: store, root: root, taskID: task.ID, b: first, reads: reads, payload: json.RawMessage(`{"required_engine":"codex"}`)}
		f.reopen()
		f.b = f.backend("worker")
		f.lease = f.acquire(f.b)
		if f.lease.LeaseToken == lease.LeaseToken {
			t.Fatal("terminal regrant reused terminal row")
		}
		if _, err := f.b.handleExecutionLock(t.Context(), redispatchRaceJSON(t, f.lockParams(f.lease, "worker"))); err != nil {
			if condition == "generation_limit" {
				t.Fatalf("terminal retained completion lock at MaxInt64-1 was stranded by regrant-only headroom refusal: %v", err)
			}
			t.Fatalf("cold-rebind retained pair was not reclaimable after completion: %v", err)
		}
		redispatchRaceMustCall(t, f.b.handleAck, hostproto.LeaseTokenParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), LeaseToken: f.lease.LeaseToken})
		if err := f.report(t.Context(), "complete"); err != nil {
			t.Fatal(err)
		}
		if f.task().Status != model.TaskStatusCompleted || f.task().LockedBy != "" {
			t.Fatal("cold-rebind retained pair was not reclaimable after completion")
		}
		t.Logf("retained terminal reclaim: task=%s queue=%s audits=%s", f.read("get"), f.read("list_queue"), f.read("list_gate_evaluations"))
		var generation int64
		if err := store.DB().QueryRow(`SELECT lease_generation FROM task_queue WHERE id=?`, lease.LeaseToken).Scan(&generation); err != nil {
			t.Fatal(err)
		}
		if condition == "generation_limit" && generation != math.MaxInt64 {
			t.Fatal("terminal retained generation was not permanently fenced")
		}
	}

}

func migrateCheckpointFixtureV54(t *testing.T, source *sqlite.SQLiteStore, root string) *sqlite.SQLiteStore {
	t.Helper()
	var sourcePath string
	var seq int
	var name string
	if err := source.DB().QueryRow(`SELECT seq,name,file FROM pragma_database_list WHERE name='main'`).Scan(&seq, &name, &sourcePath); err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "historical-v54.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../internal/storage/sqlite/testdata/schema_v54.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ATTACH DATABASE ? AS source`, sourcePath); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT name FROM main.sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name!='_weft_meta'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if err := copyCheckpointFixtureTable(db, table); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	return upgraded
}

// Historical fixtures project current rows onto the old named columns, never ordinals.
func copyCheckpointFixtureTable(db *sql.DB, table string) error {
	old, err := checkpointFixtureColumns(db, "main", table)
	if err != nil {
		return err
	}
	current, err := checkpointFixtureColumns(db, "source", table)
	if err != nil {
		return err
	}
	names := make(map[string]bool, len(current))
	for _, col := range current {
		names[col.name] = true
	}
	var columns []string
	for _, col := range old {
		if names[col.name] {
			columns = append(columns, checkpointFixtureIdentifier(col.name))
			continue
		}
		if col.required && !col.defaultValue.Valid {
			return fmt.Errorf("historical fixture %s: required v54 column %q has no source column or default", table, col.name)
		}
	}
	if len(columns) == 0 {
		return fmt.Errorf("historical fixture %s: no compatible source columns", table)
	}
	roster := strings.Join(columns, ",")
	_, err = db.Exec(fmt.Sprintf("INSERT INTO main.%s (%s) SELECT %s FROM source.%s", checkpointFixtureIdentifier(table), roster, roster, checkpointFixtureIdentifier(table)))
	if err != nil {
		return fmt.Errorf("copy historical fixture %s: %w", table, err)
	}
	return nil
}

type checkpointFixtureColumn struct {
	name         string
	required     bool
	defaultValue sql.NullString
}

func checkpointFixtureColumns(db *sql.DB, schema, table string) ([]checkpointFixtureColumn, error) {
	rows, err := db.Query(fmt.Sprintf("PRAGMA %s.table_info(%s)", schema, checkpointFixtureIdentifier(table)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var cols []checkpointFixtureColumn
	for rows.Next() {
		var cid, required, pk int
		var dataType string
		var col checkpointFixtureColumn
		if err := rows.Scan(&cid, &col.name, &dataType, &required, &col.defaultValue, &pk); err != nil {
			return nil, err
		}
		col.required = required != 0
		cols = append(cols, col)
	}
	return cols, rows.Err()
}

func checkpointFixtureIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func TestCheckpointFixtureCopiesHistoricalColumnsByName(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := db.Exec(`ATTACH DATABASE ':memory:' AS source;
 CREATE TABLE main.compat (id TEXT NOT NULL, value TEXT NOT NULL, optional TEXT, defaulted TEXT NOT NULL DEFAULT 'fallback');
 CREATE TABLE source.compat (added TEXT, value TEXT NOT NULL, id TEXT NOT NULL);
 INSERT INTO source.compat VALUES ('extra','kept','row');
 CREATE TABLE main.missing (required TEXT NOT NULL);
 CREATE TABLE source.missing (unrelated TEXT);`); err != nil {
		t.Fatal(err)
	}
	if err := copyCheckpointFixtureTable(db, "compat"); err != nil {
		t.Fatal(err)
	}
	var id, value, defaulted string
	var optional sql.NullString
	if err := db.QueryRow("SELECT id,value,optional,defaulted FROM main.compat").Scan(&id, &value, &optional, &defaulted); err != nil {
		t.Fatal(err)
	}
	if id != "row" || value != "kept" || optional.Valid || defaulted != "fallback" {
		t.Fatalf("historical projection changed row: %q/%q/%+v/%q", id, value, optional, defaulted)
	}
	if err := copyCheckpointFixtureTable(db, "missing"); err == nil || !strings.Contains(err.Error(), `required v54 column "required"`) {
		t.Fatalf("missing required historical column not refused: %v", err)
	}
}
