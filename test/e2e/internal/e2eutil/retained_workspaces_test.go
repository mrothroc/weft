//go:build unix

package e2eutil

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRemoveRetainedWorkspaces proves the cleanup removes only the workspaces a
// store's task IDs name: the task-owned tmpdir and worktree go away once the
// subtest's cleanups run, while a decoy whose id is absent from the store
// survives.
func TestRemoveRetainedWorkspaces(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	ownedID := filepath.Base(t.TempDir())
	decoyID := filepath.Base(t.TempDir())
	dbPath := filepath.Join(t.TempDir(), "sdlc.db")
	writeTaskStore(t, dbPath, ownedID)

	owned := filepath.Join(tmp, "weft-ws-"+ownedID+"-0000000000")
	ownedWorktree := filepath.Join(tmp, "weft-wt-"+ownedID+"-00000000-0000000000")
	decoy := filepath.Join(tmp, "weft-ws-"+decoyID+"-0000000000")
	for _, dir := range []string{owned, ownedWorktree, decoy} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("create %s: %v", filepath.Base(dir), err)
		}
	}

	t.Run("cleanup-removes-own", func(t *testing.T) {
		RemoveRetainedWorkspaces(t, dbPath)
	})

	for _, dir := range []string{owned, ownedWorktree} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("task-owned workspace %s survived cleanup (stat err=%v)", filepath.Base(dir), err)
		}
	}
	if _, err := os.Stat(decoy); err != nil {
		t.Errorf("decoy workspace %s was removed: %v", filepath.Base(decoy), err)
	}
	if err := os.Remove(decoy); err != nil {
		t.Fatalf("remove decoy: %v", err)
	}
}

// writeTaskStore writes the smallest store removeRetainedWorkspaces reads: a
// tasks table carrying one id.
func writeTaskStore(t *testing.T, path, id string) {
	t.Helper()
	db, err := openCapstoneSQLite("file:" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE tasks AS SELECT ? AS id`, id); err != nil {
		t.Fatalf("create tasks table: %v", err)
	}
}
