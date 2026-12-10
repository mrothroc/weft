package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

// TestCheckpoint_CommandIdentityRoundTrip pins that the command id and gate
// invocations survive Load and List: a resumed worker recovers the admitted
// invocation from them instead of starting another evaluation.
func TestCheckpoint_CommandIdentityRoundTrip(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()
	refused := time.Date(2026, 10, 21, 1, 2, 3, 456000, time.UTC)
	now := time.Now().Truncate(time.Second)
	cp := executor.GateCheckpoint{
		CommandID: "command-1",
		Invocations: []executor.GateInvocation{
			{ExplicitRunID: "run-1", State: "draft", GateName: "judge", InputHash: "aa", InvocationID: "bb",
				SessionID: "session-1", ReservationID: "reservation-1", Status: executor.GateInvocationRunning},
			{ExplicitRunID: "run-1", State: "draft", GateName: "lint", InputHash: "cc", InvocationID: "dd",
				Status: executor.GateInvocationHumanBlocked, Refusal: json.RawMessage(`{"code":"REFUSED"}`), RefusedAt: &refused},
		},
		TaskID: "task-identity", LeaseToken: "lease-identity", WorkspacePath: "/ws/task-identity",
		StageOutput: json.RawMessage(`{}`), CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	if err := store.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.LoadCheckpoint(ctx, cp.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.ListCheckpoints(ctx)
	if err != nil || len(listed) != 1 {
		t.Fatalf("list = %v, %v", listed, err)
	}
	for name, got := range map[string]executor.GateCheckpoint{"load": *loaded, "list": listed[0]} {
		if got.CommandID != cp.CommandID {
			t.Errorf("%s command id = %q", name, got.CommandID)
		}
		if !reflect.DeepEqual(got.Invocations, cp.Invocations) {
			t.Errorf("%s invocations = %+v, want %+v", name, got.Invocations, cp.Invocations)
		}
	}
	// A checkpoint without invocations reads back none, not an empty list.
	cp.TaskID, cp.Invocations = "task-plain", nil
	if err := store.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatal(err)
	}
	if plain, err := store.LoadCheckpoint(ctx, cp.TaskID); err != nil || plain.Invocations != nil {
		t.Fatalf("plain checkpoint invocations = %#v, %v", plain, err)
	}
	// An empty stored value is no invocations, as an empty gate_names is no
	// gate names, rather than an unreadable checkpoint.
	if _, err := s.DB().Exec(`UPDATE gate_checkpoints SET gate_invocations='' WHERE task_id=?`, cp.TaskID); err != nil {
		t.Fatal(err)
	}
	if empty, err := store.LoadCheckpoint(ctx, cp.TaskID); err != nil || empty.Invocations != nil {
		t.Fatalf("empty stored invocations = %#v, %v", empty, err)
	}
	if listed, err := store.ListCheckpoints(ctx); err != nil || len(listed) != 2 {
		t.Fatalf("list with an empty stored value = %d, %v", len(listed), err)
	}
}

// TestMigrationCheckpointCommandIdentity upgrades a frozen historical store:
// gate_checkpoints gains command_id and gate_invocations, an existing row
// survives and reads no fabricated identity, the upgraded table matches a
// fresh store, and reopening is a no-op.
func TestMigrationCheckpointCommandIdentity(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("testdata/schema_v59.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO gate_checkpoints
		(task_id,lease_token,workspace_path,workspace_uri,passed_gates,stage_output,retry_count,gate_names,created_at,expires_at,required_engine,model,execution_id,lease_generation)
		VALUES('task-retained','lease-retained','/ws/retained','uri://retained','[]','{}',3,'["verification"]','2026-10-01T00:00:00Z','2026-10-02T00:00:00Z','engine','model','execution','7')`); err != nil {
		t.Fatal(err)
	}
	columns := []string{"task_id", "lease_token", "workspace_path", "workspace_uri", "passed_gates", "stage_output",
		"retry_count", "gate_names", "created_at", "expires_at", "required_engine", "model", "execution_id", "lease_generation"}
	before := snapshotMigrationTableColumns(t, db, "gate_checkpoints", columns)
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if after := snapshotMigrationTableColumns(t, s.DB(), "gate_checkpoints", columns); !reflect.DeepEqual(before, after) {
		t.Fatalf("migration changed historical rows: before=%v after=%v", before, after)
	}
	defaults := checkpointColumnDefaults(t, s.DB())
	for col, want := range map[string]string{"command_id": "''", "gate_invocations": "'[]'"} {
		if got, ok := defaults[col]; !ok || got != want {
			t.Fatalf("gate_checkpoints.%s default = %q (present=%v), want %s; columns=%v", col, got, ok, want, sortedKeys(defaults))
		}
	}
	loaded, err := NewSQLiteCheckpointStore(s.DB()).LoadCheckpoint(context.Background(), "task-retained")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.CommandID != "" || loaded.Invocations != nil {
		t.Fatalf("migration fabricated identity: command=%q invocations=%+v", loaded.CommandID, loaded.Invocations)
	}
	upgraded, err := dbTableColumns(s.DB(), "gate_checkpoints")
	if err != nil {
		t.Fatal(err)
	}
	freshCols, err := dbTableColumns(newTestStore(t).DB(), "gate_checkpoints")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(upgraded, freshCols) {
		t.Fatalf("fresh/upgraded columns differ: upgraded=%v fresh=%v", upgraded, freshCols)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := dbTableColumns(s.DB(), "gate_checkpoints")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reopened, upgraded) {
		t.Fatalf("reopen changed columns: first=%v second=%v", upgraded, reopened)
	}
}

// A worker (bound) delete of a checkpoint holding a blocked gate invocation is
// refused: the record is what the human resolves against. An operator
// (unbound) delete still removes it.
func TestBoundCheckpointDeleteRetainsHumanBlocked(t *testing.T) {
	store := newTestStore(t)
	leaser := NewSQLiteTaskLeaser(store.DB(), "holder", []string{"codex", "engine"})
	if err := leaser.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "blocked-task", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	grant, err := leaser.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	binding := executor.LeaseBinding{TaskID: grant.TaskID, ExecutionID: "execution", Lease: executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	checkpoints := NewLeaseCheckpointStore(leaser)
	for _, blocked := range []bool{false, true} {
		cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: grant.TaskID, LeaseToken: grant.RowID, LeaseGeneration: grant.LeaseGeneration, ExecutionID: binding.ExecutionID, WorkspacePath: "ws", GateNames: []string{"inspect"}})
		if blocked {
			cp.Invocations = []executor.GateInvocation{{ExplicitRunID: "run", State: "s", GateName: "inspect", InputHash: "aa", InvocationID: "bb",
				Status: executor.GateInvocationHumanBlocked, Refusal: json.RawMessage(`{"code":"REFUSED"}`)}}
		}
		if err := checkpoints.SaveCheckpoint(ctx, cp); err != nil {
			t.Fatal(err)
		}
		err := checkpoints.DeleteCheckpoint(ctx, grant.TaskID)
		_, loadErr := checkpoints.LoadCheckpoint(t.Context(), grant.TaskID)
		if blocked {
			if !errors.Is(err, executor.ErrCheckpointRetained) || loadErr != nil {
				t.Fatalf("bound delete of a blocked checkpoint = %v (load %v), want retained", err, loadErr)
			}
			if err := NewSQLiteCheckpointStore(store.DB()).DeleteCheckpoint(t.Context(), grant.TaskID); err != nil {
				t.Fatalf("operator delete: %v", err)
			}
			if _, err := checkpoints.LoadCheckpoint(t.Context(), grant.TaskID); err == nil {
				t.Fatal("operator delete left the row")
			}
		} else if err != nil || loadErr == nil {
			t.Fatalf("bound delete positive control = %v, row present=%v", err, loadErr == nil)
		}
	}
	// An empty stored value is no invocations, so it does not block the delete.
	cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: grant.TaskID, LeaseToken: grant.RowID, LeaseGeneration: grant.LeaseGeneration, ExecutionID: binding.ExecutionID, WorkspacePath: "ws", GateNames: []string{"inspect"}})
	if err := checkpoints.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`UPDATE gate_checkpoints SET gate_invocations='' WHERE task_id=?`, grant.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := checkpoints.DeleteCheckpoint(ctx, grant.TaskID); err != nil {
		t.Fatalf("bound delete with an empty stored value = %v", err)
	}
	if _, err := checkpoints.LoadCheckpoint(t.Context(), grant.TaskID); err == nil {
		t.Fatal("bound delete with an empty stored value left the row")
	}
}

// A save carries only unacknowledged invocations, so the store merges them
// into what it already holds for the task, keyed by invocation id, instead of
// overwriting: acknowledged history survives, and a held refusal is never
// downgraded by a later save.
func TestCheckpoint_SaveMergesStoredInvocations(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	inv := func(id string, status executor.GateInvocationStatus) executor.GateInvocation {
		out := executor.GateInvocation{ExplicitRunID: "run", State: "s", GateName: "g-" + id, InputHash: "aa", InvocationID: id, Status: status}
		if status == executor.GateInvocationHumanBlocked {
			out.Refusal = json.RawMessage(`{"code":"REFUSED"}`)
		}
		return out
	}
	cp := executor.GateCheckpoint{CommandID: "c1", TaskID: "task-merge", LeaseToken: "lease", WorkspacePath: "/ws",
		StageOutput: json.RawMessage(`{}`), CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Invocations: []executor.GateInvocation{inv("a", executor.GateInvocationRunning), inv("b", executor.GateInvocationHumanBlocked), inv("e", executor.GateInvocationCompleted)}}
	if err := store.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatal(err)
	}
	cp.CommandID = "c2"
	cp.Invocations = []executor.GateInvocation{inv("a", executor.GateInvocationCompleted), inv("b", executor.GateInvocationPending), inv("c", executor.GateInvocationPending)}
	if err := store.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.LoadCheckpoint(ctx, cp.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]executor.GateInvocationStatus{}
	for _, i := range loaded.Invocations {
		got[i.InvocationID] = i.Status
	}
	want := map[string]executor.GateInvocationStatus{"a": executor.GateInvocationCompleted, "b": executor.GateInvocationHumanBlocked, "c": executor.GateInvocationPending, "e": executor.GateInvocationCompleted}
	if !reflect.DeepEqual(got, want) || loaded.CommandID != "c2" {
		t.Fatalf("merged invocations = %v (command %q), want %v", got, loaded.CommandID, want)
	}
	// A deleted checkpoint starts afresh.
	if err := store.DeleteCheckpoint(ctx, cp.TaskID); err != nil {
		t.Fatal(err)
	}
	cp.Invocations = []executor.GateInvocation{inv("d", executor.GateInvocationPending)}
	if err := store.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatal(err)
	}
	if fresh, err := store.LoadCheckpoint(ctx, cp.TaskID); err != nil || len(fresh.Invocations) != 1 || fresh.Invocations[0].InvocationID != "d" {
		t.Fatalf("checkpoint after delete = %+v, %v", fresh, err)
	}
}
