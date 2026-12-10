package weftlocal

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestLazyDispatchReservationRestart(t *testing.T) {
	root := t.TempDir()
	path := initializeLazyStoreRoot(t, root)
	s := newLazyStore(path, root, false)
	project, err := s.CreateProject(t.Context(), model.CreateProject{Name: "reservation restart"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "ownership"})
	if err != nil {
		t.Fatal(err)
	}
	db, err := s.SQLiteDB()
	if err != nil {
		t.Fatal(err)
	}
	var namespace string
	if err = db.QueryRow(`SELECT 'weft-local-sqlite:v1:'||value FROM _weft_meta WHERE key='adhoc_store_id'`).Scan(&namespace); err != nil {
		t.Fatal(err)
	}
	p := daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "restart-preparation", ExpectedProviderNamespace: namespace, Begin: daemonproto.DispatchSessionBegin{TaskID: task.ID, RepoRoot: root, AgentID: "dispatcher", ExecutionSource: "enqueue", Metadata: map[string]string{}}}
	first, err := s.ReserveDispatchSession(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := newLazyStore(path, root, false)
	defer func() { _ = reopened.Close() }()
	replay, err := reopened.ReserveDispatchSession(t.Context(), p)
	if err != nil || replay.OwnershipToken != first.OwnershipToken || replay.SessionID != first.SessionID || replay.State != "reserved" {
		t.Fatalf("restart lost grant identity: %v", err)
	}
	release := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: first.PreparationID, SessionID: first.SessionID, OwnershipToken: first.OwnershipToken, ExpectedProviderNamespace: namespace}
	if _, err = reopened.ReleaseDispatchSession(t.Context(), release); err != nil {
		t.Fatal(err)
	}
	// An old, closed lazy handle is terminal and cannot perform a late release.
	if _, err = s.ReleaseDispatchSession(t.Context(), release); !errors.Is(err, storeinit.ErrClosed) {
		t.Fatalf("closed handle reopened storage: %v", err)
	}
}

type storeWithoutDispatchReservations struct{ storage.Store }

func TestLazyDispatchReservationsRequireOptionalPort(t *testing.T) {
	s := &lazyStore{handle: storeinit.NewLazyHandle(func() (storage.Store, error) { return storeWithoutDispatchReservations{}, nil }, nil)}
	_, err := s.ReserveDispatchSession(t.Context(), daemonproto.WorkSessionReserveParams{})
	var unsupported *storage.UnsupportedCapabilityError
	if !errors.As(err, &unsupported) {
		t.Fatalf("missing optional port did not fail closed: %v", err)
	}
	_, err = s.ReleaseDispatchSession(t.Context(), daemonproto.WorkSessionReleaseParams{})
	if !errors.As(err, &unsupported) {
		t.Fatalf("missing optional release port did not fail closed: %v", err)
	}
}
