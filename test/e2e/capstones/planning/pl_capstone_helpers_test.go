package planning

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func plCreateRelease(t *testing.T, f e2eutil.CLIFixture) (project, release string) {
	t.Helper()
	project = e2eutil.LocalID(t, f.Object(t, "projects", "create", "--name", "Planning capstone"))
	row := f.Object(t, "releases", "create", "--project-id", project, "--name", "Planning release", "--status", "planned")
	e2eutil.AssertFields(t, row, map[string]any{"status": "planned"})
	return project, e2eutil.LocalID(t, row)
}

func plTaskArgs(project, release, journey, title string) []string {
	return []string{"tasks", "create", "--project-id", project, "--release-id", release, "--journey-id", journey,
		"--name", title, "--description", "Show this release detail on the operator's planning page",
		"--acceptance-criteria", "Open the planning page and verify that it displays: " + title,
		"--estimated-hours", "1"}
}

func plClaimArgs(id string) []string {
	return []string{"tasks", "claim", "--task-id", id, "--agent-id", plAgent}
}

func plCompleteArgs(id string) []string {
	return []string{"tasks", "complete", "--task-id", id, "--agent-id", plAgent, "--summary", "Verified the planning page displays the release detail"}
}

func plTaskStatus(t *testing.T, f e2eutil.CLIFixture, id, want string) {
	t.Helper()
	e2eutil.AssertFields(t, f.Object(t, "tasks", "get", "--task-id", id), map[string]any{"status": want})
}

func plRefused(t *testing.T, f e2eutil.CLIFixture, kind string, args ...string) {
	t.Helper()
	r := e2eutil.ExecCommand(t, f.Root, f.Env, 20*time.Second, f.Binary, append([]string{"--db", f.DB}, args...)...)
	var refusal struct {
		Code    string `json:"code"`
		Details struct {
			Kind string `json:"error_kind"`
		} `json:"details"`
	}
	decodeErr := json.NewDecoder(strings.NewReader(r.Err)).Decode(&refusal)
	if r.Code != 1 || strings.TrimSpace(r.Out) != "" || decodeErr != nil ||
		refusal.Code != "INVALID_PARAMS" || refusal.Details.Kind != kind {
		t.Fatalf("%v: want exit 1 with INVALID_PARAMS / %s, got exit %d\nstdout=%s\nstderr=%s", args, kind, r.Code, r.Out, r.Err)
	}
}

func plHistoryEvent(t *testing.T, f e2eutil.CLIFixture, id, key, event string) map[string]any {
	t.Helper()
	history := f.Object(t, "tasks", "list_status_history", "--task-id", id)
	e2eutil.AssertFields(t, history, map[string]any{"success": true, "task_id": id})
	for _, item := range e2eutil.RowsField(t, history, "history") {
		if row, ok := item.(map[string]any); ok && row[key] == event {
			return row
		}
	}
	t.Fatalf("task %s history missing %s=%q: %v", id, key, event, history)
	return nil
}

func plReleaseCheck(t *testing.T, row map[string]any, release, outcome string) {
	t.Helper()
	e2eutil.AssertFields(t, e2eutil.MapField(t, row, "release_check"), map[string]any{"release_id": release, "outcome": outcome})
}

// plUpgrade restores a store written by the pre-4455 release (see
// testdata/pre-4455/PROVENANCE.md) and upgrades it with the current binary.
func plUpgrade(t *testing.T, host e2eutil.CapstoneHost) {
	f := e2eutil.NewCLIFixture(t, host.Binary)
	store := filepath.Join(f.Root, ".weft")
	if err := os.RemoveAll(store); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(store, os.DirFS(filepath.Join("testdata", "pre-4455", "store"))); err != nil {
		t.Fatalf("restore pre-4455 store: %v", err)
	}
	project, release, id := plPre4455Claim(t, f.DB)

	// Keep the project and DB path. Materialize the successor's bundled plugin
	// in a fresh cache before reading the migrated status-history row.
	f.Env = e2eutil.SetEnv(f.Env, "WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Logf("upgrade target weft --version: %s", strings.TrimSpace(f.Run(t, "--version").Out))
	// The older init predates the explicit project marker for projects at HOME.
	// Re-running init writes that marker and preserves the existing store.
	f.Run(t, "init")
	// The completion write opens and upgrades the existing store. A read-only
	// opener cannot perform the migration.
	f.Run(t, plCompleteArgs(id)...)
	plTaskStatus(t, f, id, "completed")
	row := plHistoryEvent(t, f, id, "lifecycle_event", "grandfather")
	e2eutil.AssertFields(t, row, map[string]any{"old_status": "claimed", "new_status": "claimed", "legacy_source": "current_claim"})
	plReleaseCheck(t, row, release, "grandfathered")
	e2eutil.AssertFields(t, f.Object(t, "releases", "get", "--id", release), map[string]any{"status": plRunning})
	t.Logf("pre-4455 project=%s release=%s task=%s", project, release, id)
}

// plPre4455Claim reads the restored store's one claimed task without opening it
// through weft, which would migrate it first.
func plPre4455Claim(t *testing.T, path string) (project, release, id string) {
	t.Helper()
	db := e2eutil.OpenCapstoneDBReadOnly(t, path)
	var status, agent string
	err := db.QueryRow("SELECT id, project_id, release_id, status, claimed_by FROM tasks WHERE title = ?", "Show the original release roster").
		Scan(&id, &project, &release, &status, &agent)
	if err != nil {
		t.Fatalf("pre-4455 claimed task: %v", err)
	}
	var started string
	if err = db.QueryRow("SELECT status FROM releases WHERE id = ?", release).Scan(&started); err != nil {
		t.Fatalf("pre-4455 release: %v", err)
	}
	if status != "claimed" || agent != plAgent || started != plRunning {
		t.Fatalf("pre-4455 store is not the claimed fixture: task=%s by %q, release=%s", status, agent, started)
	}
	return project, release, id
}
