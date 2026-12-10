package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

type poolStateFixture struct {
	b     *daemonWorkerBackend
	store *sqlite.SQLiteStore
	root  string
	lease daemonproto.WorkerLeaseResult
	clock atomic.Int64
}

type poolStateLocation struct {
	store    *sqlite.SQLiteStore
	root     string
	runID    string
	skipInit bool // leave the run-state record absent
}

func newPoolStateFixture(t *testing.T, locations ...poolStateLocation) *poolStateFixture {
	t.Helper()
	s, root := newEscalateCrashStore(t)
	if len(locations) > 0 && locations[0].store != nil {
		root, s = locations[0].root, locations[0].store
	}
	f := &poolStateFixture{store: s, root: root, b: newEscalateCrashBackend(t, s, root)}
	redispatchRaceMustCall(t, f.b.handleRegister, hostproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex"}, WorkerID: "pool-" + poolidentity.Key(), Labels: map[string]string{worker.ProjectRootLabel: root}}})
	f.clock.Store(time.Now().UTC().UnixNano())
	if err := f.b.ownerLeaser().ConfigureLeaseClock(time.Minute, func() time.Time { return time.Unix(0, f.clock.Load()).UTC() }); err != nil {
		t.Fatal(err)
	}
	project, err := service.NewProjectService(s).Create(t.Context(), model.CreateProject{Name: "pool state"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.b.ownerTaskSvc().Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "pool state", Status: string(model.TaskStatusTodo)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := queuepayload.EncodeQueuePayload(queuepayload.Spec{RequiredEngine: "codex", TaskSpec: json.RawMessage(`{"prompt":"state"}`), Workflow: &executor.WorkflowSpec{ProcessName: "pool-state", ProcessYAML: "process: {name: pool-state, version: '1'}\ninitial: work\nstates:\n - {name: work, executor_action: implement}\n - {name: done, terminal: true, terminal_kind: success}\ntransitions:\n - {from: work, to: [done]}\n"}})
	if err != nil {
		t.Fatal(err)
	}
	admission := poolidentity.Admission()
	if len(locations) > 0 && locations[0].runID != "" {
		admission.RunID = locations[0].runID
	}
	if err = f.b.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{TaskID: task.ID, AdmissionKey: poolidentity.Key(), Run: admission, RawPayload: raw}); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(redispatchRaceMustCall(t, f.b.handleLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1}), &f.lease); err != nil {
		t.Fatal(err)
	}
	redispatchRaceMustCall(t, f.b.handleExecutionLock, hostproto.LockParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), TaskID: task.ID, LockerID: f.b.ownerID()})
	redispatchRaceMustCall(t, f.b.handleAck, hostproto.LeaseTokenParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), LeaseToken: f.lease.LeaseToken})
	if len(locations) == 0 || !locations[0].skipInit {
		f.apply(t, 0, "init")
	}
	return f
}

func TestPoolRunStateOpaqueRunIDCannotEscapeSessionDirectory(t *testing.T) {
	t.Parallel()
	f := newPoolStateFixture(t, poolStateLocation{runID: "../../../outside-source"})
	p := f.params(0, "init")
	p.Operation = "context"
	p.ExpectedRevision, p.Mutation, p.Digest = nil, nil, ""
	raw, err := f.b.handleRunState(t.Context(), redispatchRaceJSON(t, p))
	if err != nil {
		return
	}
	result, err := daemonproto.DecodeWorkerRunStateResult(raw, p)
	if err != nil {
		return
	}
	base := filepath.Join(result.Context.ScopeID, ".weft", "run-sessions")
	rel, err := filepath.Rel(base, result.Context.SessionDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if rel == ".." || len(rel) > 3 && rel[:3] == ".."+string(filepath.Separator) {
		t.Fatalf("valid opaque run ID escaped retained session root: relative=%q", rel)
	}
}
func (f *poolStateFixture) params(revision uint64, kind string) daemonproto.WorkerRunStateParams {
	m := executor.RunStateMutation{Kind: kind}
	if kind == "begin_visit" {
		m.Stage = "work"
	}
	return daemonproto.WorkerRunStateParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{ExecutionID: f.lease.ExecutionID, Lease: &f.lease.Run.Lease, Run: &f.lease.Run}, Version: 1, Operation: "apply", ExpectedRevision: &revision, Mutation: &m, Digest: executor.RunStateMutationDigest(revision, m)}
}
func (f *poolStateFixture) apply(t *testing.T, revision uint64, kind string) {
	t.Helper()
	redispatchRaceMustCall(t, f.b.handleRunState, f.params(revision, kind))
}
func (f *poolStateFixture) revision(t *testing.T) uint64 {
	t.Helper()
	s, err := runstate.New(filepath.Join(f.root, ".weft", "daemon.db")).ReadStageBinding(t.Context(), executor.ArtifactBinding{RunID: f.lease.Run.RunID})
	if err != nil {
		t.Fatal(err)
	}
	return s.Revision
}

func TestPoolRunStateExpiryAfterRunStateWriterWait(t *testing.T) {
	t.Parallel()
	f := newPoolStateFixture(t)
	db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = db.ExecContext(context.Background(), "ROLLBACK") }()
	admitted := make(chan struct{}, 1)
	if err = f.b.ownerLeaser().ConfigureLeaseClock(time.Minute, func() time.Time {
		now := time.Unix(0, f.clock.Load()).UTC()
		select {
		case admitted <- struct{}{}:
		default:
		}
		return now
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	raw := redispatchRaceJSON(t, f.params(1, "begin_visit"))
	done := make(chan error, 1)
	go func() { _, err := f.b.handleRunState(ctx, raw); done <- err }()
	select {
	case <-admitted:
	case <-ctx.Done():
		t.Fatal("provider writer not admitted")
	}
	f.clock.Add(int64(2 * time.Minute))
	if _, err = db.ExecContext(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
	case <-ctx.Done():
		t.Fatal("RunState writer did not drain")
	}
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != daemonproto.CodeLeaseLost || protocol.Details["reason"] != executor.LeaseLossExpired {
		t.Fatalf("expired pool RunState writer admitted or lost typed expiry: %v", err)
	}
	if revision := f.revision(t); revision != 1 {
		t.Fatalf("expired writer changed revision to %d", revision)
	}
}

// The control for the expiry case above: the same RunState writer wait with a
// grant that is still live when the writer is admitted commits normally, so the
// fresh recheck refuses expiry rather than every delayed write.
func TestPoolRunStateLiveAfterRunStateWriterWait(t *testing.T) {
	t.Parallel()
	f := newPoolStateFixture(t)
	db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = db.ExecContext(context.Background(), "ROLLBACK") }()
	admitted := make(chan struct{}, 1)
	if err = f.b.ownerLeaser().ConfigureLeaseClock(time.Minute, func() time.Time {
		select {
		case admitted <- struct{}{}:
		default:
		}
		return time.Unix(0, f.clock.Load()).UTC()
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	raw := redispatchRaceJSON(t, f.params(1, "begin_visit"))
	done := make(chan error, 1)
	go func() { _, err := f.b.handleRunState(ctx, raw); done <- err }()
	select {
	case <-admitted:
	case <-ctx.Done():
		t.Fatal("provider writer not admitted")
	}
	f.clock.Add(int64(30 * time.Second))
	if _, err = db.ExecContext(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
	case <-ctx.Done():
		t.Fatal("RunState writer did not drain")
	}
	if err != nil {
		t.Fatalf("live delayed RunState write refused: %v", err)
	}
	if revision := f.revision(t); revision != 2 {
		t.Fatalf("live delayed write revision=%d", revision)
	}
}

func TestPoolRunStateGenerationFence(t *testing.T) {
	t.Parallel()
	f := newPoolStateFixture(t)
	if _, err := f.store.DB().ExecContext(t.Context(), "UPDATE task_queue SET lease_generation=lease_generation+1 WHERE id=?", f.lease.LeaseToken); err != nil {
		t.Fatal(err)
	}
	_, err := f.b.handleRunState(t.Context(), redispatchRaceJSON(t, f.params(1, "begin_visit")))
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != daemonproto.CodeLeaseLost {
		t.Fatalf("stale generation admitted: %v", err)
	}
	if revision := f.revision(t); revision != 1 {
		t.Fatalf("stale generation wrote revision %d", revision)
	}
}

func TestPoolRunStateRequiresExactCompletionLock(t *testing.T) {
	t.Parallel()
	f := newPoolStateFixture(t)
	if _, err := f.store.DB().ExecContext(t.Context(), "UPDATE task_completion_locks SET lease_generation=lease_generation+1 WHERE task_id=?", f.lease.TaskID); err != nil {
		t.Fatal(err)
	}
	_, err := f.b.handleRunState(t.Context(), redispatchRaceJSON(t, f.params(1, "begin_visit")))
	if err == nil {
		t.Fatal("RunState accepted another acquisition's completion lock")
	}
	if revision := f.revision(t); revision != 1 {
		t.Fatalf("foreign lock allowed revision %d", revision)
	}
}

type poolUnknownCommit struct{ storage.Store }

type poolCommitProbe struct {
	storage.Store
	probe func(context.Context) error
}

func (s poolCommitProbe) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.Store.WithTx(ctx, func(tx storage.Store) error {
		if err := fn(tx); err != nil {
			return err
		}
		return s.probe(ctx)
	})
}

func TestPoolRunStateTransactionAndSchema(t *testing.T) {
	t.Parallel()
	f := newPoolStateFixture(t)
	var seq int
	var name, path string
	if err := f.store.DB().QueryRowContext(t.Context(), "PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	foreign, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = foreign.Close() }()
	if _, err = foreign.ExecContext(t.Context(), "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	before := poolSchema(t, foreign)
	probed := false
	f.b.store = poolCommitProbe{Store: f.b.store, probe: func(ctx context.Context) error {
		probed = true
		if f.revision(t) != 2 {
			return errors.New("provider callback returned before physical RunState commit")
		}
		_, err := foreign.ExecContext(ctx, "UPDATE task_queue SET id=id WHERE 0")
		if sqlite.RenewalStoreCategory(err) != "store_busy" {
			return errors.New("physical RunState commit lacked provider writer fence")
		}
		return nil
	}}
	_, err = f.b.handleRunState(t.Context(), redispatchRaceJSON(t, f.params(1, "begin_visit")))
	if err != nil || !probed {
		t.Fatalf("pool transaction/physical commit containment: probed=%t err=%v", probed, err)
	}
	if _, err = foreign.ExecContext(t.Context(), "UPDATE task_queue SET id=id WHERE 0"); err != nil {
		t.Fatalf("provider writer leaked: %v", err)
	}
	if !reflect.DeepEqual(before, poolSchema(t, foreign)) {
		t.Fatal("pool writer changed provider schema")
	}
}

func poolSchema(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "SELECT name,sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	schema := map[string]string{}
	for rows.Next() {
		var name, statement string
		if err = rows.Scan(&name, &statement); err != nil {
			t.Fatal(err)
		}
		schema[name] = statement
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return schema
}

func (s poolUnknownCommit) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	if err := s.Store.WithTx(ctx, fn); err != nil {
		return err
	}
	return errors.New("provider commit reply lost")
}

func TestPoolRunStateUnknownProviderCommit(t *testing.T) {
	t.Parallel()
	f := newPoolStateFixture(t)
	f.b.store = poolUnknownCommit{f.b.store}
	_, err := f.b.handleRunState(t.Context(), redispatchRaceJSON(t, f.params(1, "begin_visit")))
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.Details[daemonproto.ErrorKindDetailKey] != "run_state_recovery" {
		t.Fatalf("inner commit lost recovery classification: %v", err)
	}
	if revision := f.revision(t); revision != 2 {
		t.Fatalf("did not reach inner commit: revision=%d", revision)
	}
}

func TestPoolRunStateConcurrentAcquisitions(t *testing.T) {
	t.Parallel()
	const count = 12
	fixtures := make([]*poolStateFixture, count)
	for i := range fixtures {
		if i == 0 {
			fixtures[i] = newPoolStateFixture(t)
		} else {
			fixtures[i] = newPoolStateFixture(t, poolStateLocation{store: fixtures[0].store, root: fixtures[0].root})
		}
	}
	// All grants contend on the same provider and daemon.db writers, while each
	// request retains its own registered capture and task/run binding.
	var wg sync.WaitGroup
	errs := make(chan error, count)
	for _, f := range fixtures {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.b.handleRunState(t.Context(), redispatchRaceJSON(t, f.params(1, "begin_visit")))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("contended acquisition: %v", err)
		}
	}
	for _, f := range fixtures {
		if revision := f.revision(t); revision != 2 {
			t.Errorf("contended run revision=%d, want 2", revision)
		}
	}
}

// TestPoolRunStateIdentityFence: with every other authority fact valid and the
// expected revision current (so CAS cannot mask it), changing one immutable
// lease-identity fact of the queue grant refuses the RunState write as lease
// loss and leaves the record unchanged.
func TestPoolRunStateIdentityFence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, update string }{
		{"owner", "UPDATE task_queue SET leased_by='another-worker' WHERE id=?"},
		{"root", "UPDATE task_queue SET project_root='/elsewhere' WHERE id=?"},
		{"task", "UPDATE task_queue SET task_id='another-task' WHERE id=?"},
		{"run", "UPDATE task_queue SET run_id='another-run' WHERE id=?"},
		{"attempt", "UPDATE task_queue SET run_attempt=run_attempt+1 WHERE id=?"},
		{"dispatched-at", "UPDATE task_queue SET dispatched_at='2000-01-01T00:00:00.000000000Z' WHERE id=?"},
		{"predecessor", "UPDATE task_queue SET predecessor_run_id='another-predecessor' WHERE id=?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPoolStateFixture(t)
			if _, err := f.store.DB().ExecContext(t.Context(), tc.update, f.lease.LeaseToken); err != nil {
				t.Fatal(err)
			}
			_, err := f.b.handleRunState(t.Context(), redispatchRaceJSON(t, f.params(1, "begin_visit")))
			var protocol *transport.ProtocolError
			if !errors.As(err, &protocol) || protocol.Code != daemonproto.CodeLeaseLost {
				t.Fatalf("changed %s admitted or not a lease loss: %v", tc.name, err)
			}
			if revision := f.revision(t); revision != 1 {
				t.Fatalf("changed %s wrote revision %d", tc.name, revision)
			}
		})
	}
}
