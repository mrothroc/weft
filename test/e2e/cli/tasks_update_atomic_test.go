package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func b5CLIAtomicTask(t *testing.T, db, root, id string) map[string]any {
	t.Helper()
	stdout, stderr, err := e2eutil.RunCLIInDir(t, db, root, "tasks", "get", "--task-id", id)
	if err != nil {
		t.Fatalf("tasks get: %v\nstderr: %s", err, stderr)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(stdout), &row); err != nil {
		t.Fatalf("task JSON: %v\nstdout: %s", err, stdout)
	}
	if row["id"] != id {
		t.Fatalf("wrong task response: %+v", row)
	}
	for _, field := range []string{"name", "description", "status", "updated_at"} {
		if _, ok := row[field].(string); !ok {
			t.Fatalf("missing/string field %s: %+v", field, row)
		}
	}
	return row
}

func TestCLI_TaskUpdateCombinedAtomic(t *testing.T) {
	db, root := e2eutil.TestDB(t), t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte(`{"mode":"basic"}`), 0600); err != nil {
		t.Fatal(err)
	}
	version, stderr, err := e2eutil.RunCLIInDir(t, db, root, "--version")
	if err != nil || version == "" {
		t.Fatalf("binary attribution: %v\nstderr: %s", err, stderr)
	}
	t.Logf("harness binary=%s; version=%s", e2eutil.HeadBinary(t, "task update attribution"), version)
	stdout := e2eutil.MustRunCLIInDir(t, db, root, "projects", "create", "--name", "B5 atomic CLI")
	projectID := e2eutil.ExtractID(t, stdout)
	stdout = e2eutil.MustRunCLIInDir(t, db, root, "tasks", "create", "--project-id", projectID, "--name", "original title", "--description", "original description")
	id := e2eutil.ExtractID(t, stdout)
	if _, stderr, err := e2eutil.RunCLIInDir(t, db, root, "tasks", "claim", id, "--agent-id", "atomic-fixture"); err != nil {
		t.Fatalf("claim task: %v\nstderr: %s", err, stderr)
	}
	if _, stderr, err := e2eutil.RunCLIInDir(t, db, root, "tasks", "update", "--task-id", id, "--status", "in_progress", "--agent-id", "atomic-fixture"); err != nil {
		t.Fatalf("enter work: %v\nstderr: %s", err, stderr)
	}
	before := b5CLIAtomicTask(t, db, root, id)
	if before["status"] != "in_progress" || before["name"] != "original title" || before["description"] != "original description" || before["updated_at"] == "" {
		t.Fatalf("bad starting task: %+v", before)
	}
	// The unforced in_progress -> completed edge is still illegal after checked work entry.
	_, stderr, err = e2eutil.RunCLIInDir(t, db, root, "tasks", "update", "--task-id", id, "--name", "X", "--status", "completed")
	if err == nil || !strings.Contains(stderr, "INVALID_PARAMS") || !strings.Contains(stderr, "cannot transition") {
		t.Fatalf("want illegal-transition refusal, got err=%v stderr=%s", err, stderr)
	}
	t.Logf("refused update: %v; stderr=%s", err, stderr)
	after := b5CLIAtomicTask(t, db, root, id)
	for _, field := range []string{"name", "description", "status", "updated_at"} {
		if after[field] != before[field] {
			t.Errorf("refusal changed %s: before=%v after=%v", field, before[field], after[field])
		}
	}
	// The same invocation with force proves both flags reach the service.
	_, stderr, err = e2eutil.RunCLIInDir(t, db, root, "tasks", "update", "--task-id", id, "--name", "X", "--status", "completed", "--force")
	if err != nil {
		t.Fatalf("forced positive control: %v\nstderr: %s", err, stderr)
	}
	forced := b5CLIAtomicTask(t, db, root, id)
	if forced["name"] != "X" || forced["status"] != "completed" || forced["description"] != before["description"] || forced["updated_at"] == before["updated_at"] || forced["completed_at"] == nil {
		t.Fatalf("forced data/status not applied together: %+v", forced)
	}
}
