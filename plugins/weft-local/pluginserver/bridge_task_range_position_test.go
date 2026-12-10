package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestTaskRangePositionReadOnlyAndReserveRace(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	request, err := json.Marshal(map[string]any{"version": 1, "task_id": f.task})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := f.registry.HandleRequest(t.Context(), "position", "daemon", "task_range_position", request)
	if err != nil {
		t.Fatalf("provider position capability missing: %v", err)
	}
	var pos map[string]any
	if err = json.Unmarshal(raw, &pos); err != nil {
		t.Fatal(err)
	}
	if pos["status"] != "todo" || pos["process_name"] != "coordination-fixture" {
		t.Fatalf("snapshot=%s", raw)
	}
	before, err := f.store.GetTask(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	if before.ClaimedBy != "" || before.LockedBy != "" {
		t.Fatal("position read acquired task")
	}
	// Advance the provider-owned row after the snapshot and before reserve.
	svc := newRootTaskService(f.store, f.root)
	if err = f.store.WithTx(t.Context(), func(tx storage.Store) error {
		_, e := svc.InTransaction(tx).ClaimForCompletionLock(context.Background(), f.task, "intervening-actor")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	current, err := f.store.GetTask(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	command := map[string]any{"expected_updated_at": pos["updated_at"], "range_precondition": map[string]any{"entry": "todo", "position": pos}}
	p, err := f.adapter.Request("reserve", command)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.adapter.Execute(t.Context(), p)
	if err == nil || !strings.Contains(err.Error(), "RANGE_POSITION_CHANGED") {
		t.Fatalf("stale reserve should refuse: %v", err)
	}
	after, err := f.store.GetTask(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	if after.ClaimedBy != current.ClaimedBy || after.LockedBy != current.LockedBy || !after.UpdatedAt.Equal(current.UpdatedAt) {
		t.Fatalf("refusal mutated task: %+v", after)
	}
	if n := f.count(t, "work_sessions"); n != 0 {
		t.Fatalf("refusal opened %d sessions", n)
	}
}

func TestTaskRangeReserveSnapshotPreconditions(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"unchanged", "entry", "definition", "definition on disk", "receipt", "store", "task"} {
		t.Run(change, func(t *testing.T) {

			f := newCoordFixture(t)
			request, err := json.Marshal(daemonproto.TaskRangePositionParams{Version: 1, TaskID: f.task})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := f.registry.HandleRequest(t.Context(), "read", hostproto.ComponentDaemon, daemonproto.MethodTaskRangePosition, request)
			if err != nil {
				t.Fatal(err)
			}
			pos, err := daemonproto.DecodeTaskRangePositionResult(raw)
			if err != nil {
				t.Fatal(err)
			}
			pre := &daemonproto.TaskRangePrecondition{Entry: "todo", Position: pos}
			switch change {
			case "entry":
				pre.Entry = "claimed"
			case "definition on disk":
				if err = os.WriteFile(filepath.Join(f.root, ".weft", "process.yaml"), []byte(strings.Replace(coordinationFixtureProcess, "name: coordination-fixture", "name: coordination-fixture, version: next", 1)), 0600); err != nil {
					t.Fatal(err)
				}
			case "definition":
				pre.Position.DefinitionFingerprint = "foreign"
			case "receipt":
				pre.Position.RecordedState = new(string)
				*pre.Position.RecordedState = "claimed"
				pre.Position.ReceiptID = "foreign"
			case "store":
				pre.Position.StoreID = "foreign"
			case "task":
				pre.Position.TaskID = "foreign"
			}
			p, err := f.adapter.Request("reserve", daemonproto.TaskAdhocCommand{ExpectedUpdatedAt: &pos.UpdatedAt, RangePrecondition: pre})
			if err != nil {
				t.Fatal(err)
			}
			r, err := f.adapter.Execute(t.Context(), p)
			if change == "unchanged" {
				if err != nil || r.Phase != "reserved" {
					t.Fatalf("unchanged snapshot refused: %+v %v", r, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "RANGE_POSITION_CHANGED") {
				t.Fatalf("changed %s accepted: %+v %v", change, r, err)
			}
			task, err := f.store.GetTask(t.Context(), f.task)
			if err != nil {
				t.Fatal(err)
			}
			if task.ClaimedBy != "" || task.LockedBy != "" || !task.UpdatedAt.Equal(pos.UpdatedAt) || f.count(t, "work_sessions") != 0 {
				t.Fatal("precondition refused after effects")
			}
		})
	}
}
