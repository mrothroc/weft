package runcomposition

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/poolbackend"
	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/procidentity"
)

func TestCoreProcessObserverRecordsAllPhases(t *testing.T) {
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := poolstore.Open(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	session := poolstore.WorkerSession{ProjectRoot: root, WorkerID: "worker", SessionInstance: "session"}
	if err := s.Register(ctx, poolstore.Registration{
		WorkerSession: session, Target: "local", Engines: []string{"engine"}, Capacity: 1,
	}); err != nil {
		t.Fatal(err)
	}
	run, err := s.BeginAdmission(ctx, poolstore.EnqueueRequest{
		RunID: "process", AdmissionKey: "process", AdmissionDigest: "fixture", DispatchedAt: time.Now(),
		TaskRef: "task", Request: []byte("{}"), Target: "local", RequiredEngine: "engine",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PublishAdmission(ctx, run.AdmissionRef()); err != nil {
		t.Fatal(err)
	}
	offer, err := s.AcquireNext(ctx, poolstore.AcquireNextRequest{WorkerSession: session, OperationKey: "offer", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	port := poolbackend.Process{Store: s}
	factory := NewCoreProcessObserverFactory(port)
	if _, err := procidentity.ProcessHostIdentity(ctx); err != nil {
		t.Logf("native host identity unavailable, using fixture: %v", err)
		factory = coreProcessObserverFactory(port, func(context.Context) (daemonproto.ProcessHostIdentity, error) {
			return daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}, nil
		})
	}
	observer, err := factory(ctx, offer.ExecutionRef(root).Binding)
	if err != nil {
		t.Fatal(err)
	}
	id := execproc.ProcessIdentity{PID: 123, Group: 123, Birth: "birth", Nonce: "launch"}
	if err := observer.BeforeStart(ctx, id.Nonce); err != nil {
		t.Fatal(err)
	}
	if err := observer.Started(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := observer.Finished(ctx, execproc.ProcessEvidence{
		Nonce: id.Nonce, Leader: id, Owned: []execproc.ProcessIdentity{id}, Joined: true,
	}); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", sqliteuri.File(filepath.Join(root, ".weft", "daemon.db"), "mode=ro"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, phase := range []string{"launch_pending", "running", "finished"} {
		var count int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM pool_process_launches
			WHERE run_row=? AND generation=? AND nonce=? AND phase=?`, run.RowKey, offer.Grant.Generation, id.Nonce, phase).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("stored %s rows = %d, %v", phase, count, err)
		}
	}
}
