package sqliteguard

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func TestM0ArtifactSessionFence(t *testing.T) {
	owner, plan, begin := maintenanceSessionFixture(t)
	owner.db.SetMaxOpenConns(1)
	var sequence int
	var name string
	if err := owner.db.QueryRow(`PRAGMA database_list`).Scan(&sequence, &name, &owner.config.SourcePath); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.db.Exec(`CREATE TABLE source_rows(id TEXT PRIMARY KEY,value TEXT);INSERT INTO source_rows VALUES('item','retained')`); err != nil {
		t.Fatal(err)
	}
	unscoped := filepath.Join(t.TempDir(), "unscoped")
	if _, err := owner.Snapshot(t.Context(), []string{"source_rows"}, unscoped); !errors.Is(err, ErrConflict) {
		t.Fatal("unscoped artifact accepted", err)
	}
	if _, err := os.Stat(unscoped); !os.IsNotExist(err) {
		t.Fatal("unscoped artifact created", err)
	}
	session, err := owner.BeginSession(t.Context(), plan, begin)
	if err != nil {
		t.Fatal(err)
	}
	first, err := session.SnapshotArtifact(t.Context(), []string{"source_rows"}, "backup")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(first.Path)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := session.SnapshotArtifact(t.Context(), []string{"source_rows"}, "backup")
	if err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatal("original artifact receipt not replayed", replay, err)
	}
	again, err := os.Stat(first.Path)
	if err != nil || !os.SameFile(info, again) || !info.ModTime().Equal(again.ModTime()) {
		t.Fatal("replay rewrote artifact", err)
	}
	// Simulate a crash after immutable publication but before receipt commit.
	if _, err = owner.db.Exec(`DELETE FROM receipts WHERE step_id=?`, "maintenance:artifact:"+public.MaintenanceBytesDigest([]byte("backup"))); err != nil {
		t.Fatal(err)
	}
	adopted, err := session.SnapshotArtifact(t.Context(), []string{"source_rows"}, "backup")
	if err != nil || !reflect.DeepEqual(first, adopted) {
		t.Fatal("orphan artifact recovery changed original", adopted, err)
	}
	physicalRoot, err := filepath.EvalSymlinks(plan.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	artifactRoot, err := os.OpenRoot(physicalRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = artifactRoot.Close() }()
	relative, err := filepath.Rel(physicalRoot, first.Path)
	if err != nil {
		t.Fatal(err)
	}
	replace := func(data []byte) {
		file, e := artifactRoot.OpenFile(relative, os.O_RDWR, 0600)
		if e != nil {
			t.Fatal(e)
		}
		e = file.Truncate(0)
		if e == nil {
			_, e = file.Write(data)
		}
		if e = errors.Join(e, file.Close()); e != nil {
			t.Fatal(e)
		}
	}
	original, err := artifactRoot.ReadFile(relative)
	if err != nil {
		t.Fatal(err)
	}
	replace([]byte("changed"))
	if _, err = session.SnapshotArtifact(t.Context(), []string{"source_rows"}, "backup"); !errors.Is(err, ErrConflict) {
		t.Fatal("replay accepted changed artifact", err)
	}
	replace(original)
	frozen, err := session.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = owner.write(OwnerReadContext(t.Context()), func(c *sql.Conn) error {
		_, e := owner.SnapshotArtifactOn(t.Context(), c, frozen, []string{"source_rows"}, "borrowed")
		return e
	})
	if err != nil {
		t.Fatal("artifact callback acquired another writer", err)
	}
	resume := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "resume", Payload: begin.Payload}
	resume.Session.Epoch = "1"
	resumed, err := owner.ResumeSession(t.Context(), resume)
	if err != nil {
		t.Fatal(err)
	}
	replay, err = resumed.SnapshotArtifact(t.Context(), []string{"source_rows"}, "backup")
	if err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatal("fresh resumed session lost original artifact receipt", replay, err)
	}
	if _, err = session.SnapshotArtifact(t.Context(), []string{"source_rows"}, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale epoch published artifact", err)
	}
	err = owner.write(OwnerReadContext(t.Context()), func(c *sql.Conn) error {
		_, e := owner.SnapshotArtifactOn(t.Context(), c, frozen, []string{"source_rows"}, "stale_borrow")
		return e
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatal("borrowed stale CAS published artifact", err)
	}
	replace([]byte("changed"))
	// Corruption cannot turn a retained artifact receipt into new authority.
	if err = verifyArtifact(first); !errors.Is(err, ErrConflict) {
		t.Fatal("artifact digest not immutable", err)
	}
}
