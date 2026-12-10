package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	local "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

type blockedSchedulerMirrorStore struct {
	*sqlite.SQLiteStore
	committed chan struct{}
	publish   <-chan struct{}
}

func (s *blockedSchedulerMirrorStore) UpdateSchedulerAcquisition(ctx context.Context, a daemonproto.SchedulerAcquisition, operation string, by time.Duration, now func() time.Time, release func(storage.Store) error) (time.Time, error) {
	if operation != daemonproto.MethodSchedulerNack {
		return s.SQLiteStore.UpdateSchedulerAcquisition(ctx, a, operation, by, now, release)
	}
	return s.SQLiteStore.UpdateSchedulerAcquisition(ctx, a, operation, by, now, func(tx storage.Store) error {
		if !sqlite.AfterCommit(tx, func() {
			close(s.committed)
			<-s.publish
		}) {
			return errors.New("scheduler release has no post-commit transaction")
		}
		return release(tx)
	})
}

func TestMirrorSkipsSupersededCommit(t *testing.T) {
	root := t.TempDir()
	opened, err := storeinit.OpenSQLite(filepath.Join(root, "sdlc.db"), root, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	publish, release := framedBarrier(t)
	store := &blockedSchedulerMirrorStore{SQLiteStore: opened.(*sqlite.SQLiteStore), committed: make(chan struct{}), publish: publish}
	plugin, err := local.New("", local.WithStore(store), local.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "mirror test"})
	if err != nil {
		t.Fatal(err)
	}
	releaseRow, err := store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: project.ID, Name: "mirror release", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	f := &redispatchFixture{store: store.SQLiteStore, projectID: project.ID, releaseID: releaseRow.ID, taskSvc: service.NewTaskService(service.DepsFromFullStore(store))}
	task := f.createTask(t, "older")
	r := NewRegistry()
	RegisterPluginHandlers(r, plugin)
	if _, err := RegisterDaemonSchedulerHandlers(r, plugin); err != nil {
		t.Fatal(err)
	}
	session := startFramedTestSession(t, r, nil)
	t.Cleanup(release)
	lease := schedulerProducerLeaseRequest(t, f, "mirror-selection", "acquire")
	session.send(framedRequest("daemon", daemonproto.MethodSchedulerLease, "grant", lease))
	grant := session.response()
	result, err := daemonproto.DecodeSchedulerLeaseResult(grant.Result)
	if grant.Error != nil || err != nil || result.Grant == nil {
		t.Fatalf("scheduler grant = %+v, decode: %v", grant, err)
	}
	nack := daemonproto.SchedulerNackParams{Version: 1, Acquisition: result.Grant.Acquisition, Reason: "release before title edit"}
	session.send(framedRequest("daemon", daemonproto.MethodSchedulerNack, "release", nack))
	awaitFramedSignal(t, store.committed, "release commit before older mirror")

	path := filepath.Join(root, ".weft", "tasks", task+".json")
	checkMirror := func(phase string) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var mirror model.Task
		if err := json.Unmarshal(raw, &mirror); err != nil {
			t.Fatal(err)
		}
		if mirror.Title != "newer" {
			t.Fatalf("%s: mirror title = %q, want newer", phase, mirror.Title)
		}
	}
	session.send(framedRequest("tasks", "update", "edit", map[string]string{"task_id": task, "name": "newer"}))
	if reply := session.response(); reply.RequestID != "edit" || reply.Error != nil {
		t.Fatalf("newer update: %+v", reply)
	}
	checkMirror("newer commit published")
	release()
	if reply := session.response(); reply.RequestID != "release" || reply.Error != nil {
		t.Fatalf("older release: %+v", reply)
	}
	checkMirror("after superseded release publication")
}
