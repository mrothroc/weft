package e2eutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// workerStorePath returns the store a worker started with root as its working
// directory and env inherits: an explicit WEFT_DB, else the plugin's default
// project store.
func workerStorePath(root string, env []string) string {
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok && k == "WEFT_DB" && v != "" {
			return v
		}
	}
	return filepath.Join(root, ".weft", "sdlc.db")
}

// RemoveRetainedWorkspaces registers a t.Cleanup that removes the temporary
// workspaces and worktrees this test's OWN tasks caused. Production retains a
// rejected, escalated or crashed workspace (and any managed worktree) for
// operator recovery, so a test that started a worker or daemon against dbPath
// would otherwise leave those directories in the shared system temp directory
// after its own temp tree is gone.
//
// It reads the task IDs from that store, so it can only name directories those
// tasks caused, and it removes a directory only when it is a DIRECT child of
// os.TempDir() and its base name is exactly "weft-ws-<id>-<suffix>" or
// "weft-wt-<id>-<suffix>", where <id> is one of the store's task IDs and
// <suffix> is the non-empty MkdirTemp random suffix. No bare weft-ws-* or
// weft-wt-* pattern is ever matched.
//
// Register it BEFORE the worker's stop cleanup: t.Cleanup is LIFO, so the stop
// runs first and the workspace is no longer in use when it is removed.
func RemoveRetainedWorkspaces(t *testing.T, dbPath string) {
	t.Helper()
	t.Cleanup(func() { removeRetainedWorkspaces(t, dbPath) })
}

func removeRetainedWorkspaces(t *testing.T, dbPath string) {
	t.Helper()
	if dbPath == "" {
		return
	}
	if _, err := os.Stat(dbPath); err != nil {
		return
	}
	db, err := openCapstoneDBReadOnly(dbPath)
	if err != nil {
		t.Errorf("open store for retained workspace cleanup: %v", err)
		return
	}
	defer func() { _ = db.Close() }()

	rows, err := db.Query("SELECT id FROM tasks")
	if err != nil {
		// A store without a task table holds no task-owned workspace.
		if strings.Contains(err.Error(), "no such table") {
			return
		}
		t.Errorf("list task ids for retained workspace cleanup: %v", err)
		return
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Errorf("scan task id for retained workspace cleanup: %v", err)
			return
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Errorf("iterate task ids for retained workspace cleanup: %v", err)
		return
	}
	removeWorkspacesForTaskIDs(os.TempDir(), ids)
}

// removeWorkspacesForTaskIDs removes the tmpdir and worktree workspaces the
// given task IDs caused under parent. Each prefix ends with the "-" MkdirTemp
// inserts after the task id, so one task id that is a prefix of another cannot
// cross-match.
func removeWorkspacesForTaskIDs(parent string, ids []string) {
	if parent == "" {
		return
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, id := range ids {
		for _, prefix := range []string{"weft-ws-" + id + "-", "weft-wt-" + id + "-"} {
			for _, entry := range entries {
				name := entry.Name()
				if name == prefix || !strings.HasPrefix(name, prefix) {
					continue
				}
				path := filepath.Join(parent, name)
				if filepath.Dir(path) != filepath.Clean(parent) {
					continue
				}
				_ = os.RemoveAll(path)
			}
		}
	}
}
