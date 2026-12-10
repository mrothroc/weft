package cli_lifecycle

import (
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

func TestCLI_DesignsCreate(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a project and task first (designs require a task_id).
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Design Test Project")
	projectID := e2eutil.ExtractID(t, projOut)

	taskOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Design target task")
	taskID := e2eutil.ExtractID(t, taskOut)

	// Create a design. An earlier change moved `weft designs create` to the
	// CLI plugin proxy which emits JSON from the weft-local designs tool.
	// The legacy "ID:        <value>" tabwriter line was retired with the
	// static cobra commands; the JSON envelope contains the same
	// id/task_id/status/content fields. The <problem_analysis> opening tag
	// is JSON-escaped to "<problem_analysis>" — we assert on the
	// unescaped substring of the URL-encoded form to keep the assertion
	// robust.
	stdout, _, err := e2eutil.RunCLI(t, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)
	if err != nil {
		t.Fatalf("create design: %v", err)
	}
	if !strings.Contains(stdout, `"id":"`) {
		t.Errorf("output should contain JSON id field, got: %q", stdout)
	}
	if !strings.Contains(stdout, taskID) {
		t.Errorf("output should contain task ID %s, got: %q", taskID, stdout)
	}
	if !strings.Contains(stdout, `"status":"draft"`) {
		t.Errorf("output should show default status 'draft', got: %q", stdout)
	}
	if !strings.Contains(stdout, "problem_analysis") {
		t.Errorf("output should contain design content, got: %q", stdout)
	}
}

func TestCLI_DesignsList(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "List Designs Project")
	projectID := e2eutil.ExtractID(t, projOut)

	taskOut1 := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task A")
	taskID1 := e2eutil.ExtractID(t, taskOut1)

	taskOut2 := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task B")
	taskID2 := e2eutil.ExtractID(t, taskOut2)

	_, _, _ = e2eutil.RunCLI(t, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID1, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)
	_, _, _ = e2eutil.RunCLI(t, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID2, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)

	stdout, _, err := e2eutil.RunCLI(t, db, "designs", "list", "--project-id", projectID)
	if err != nil {
		t.Fatalf("list designs: %v", err)
	}
	if !strings.Contains(stdout, taskID1) {
		t.Errorf("list should contain task ID %s, got: %q", taskID1, stdout)
	}
	if !strings.Contains(stdout, taskID2) {
		t.Errorf("list should contain task ID %s, got: %q", taskID2, stdout)
	}
}

// createDesignForTask creates a design via the CLI and returns its id parsed
// from the JSON envelope (not a substring scan of the rendered output).
func createDesignForTask(t *testing.T, dbPath, taskID string) string {
	t.Helper()
	stdout, stderr, err := e2eutil.RunCLI(t, dbPath, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)
	if err != nil {
		t.Fatalf("create design for task %s: %v\nstderr: %s", taskID, err, stderr)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(stdout), &created); err != nil {
		t.Fatalf("create design for task %s: decode envelope: %v\nstdout: %q", taskID, err, stdout)
	}
	if created.ID == "" {
		t.Fatalf("create design for task %s: envelope has no id: %q", taskID, stdout)
	}
	return created.ID
}

// TestCLI_DesignsListFilters is the regression check that tells a working
// `designs list` filter from one that is silently ignored. TestCLI_DesignsList
// above only asserts that both seeded designs appear in an unfiltered listing,
// so it passes unchanged when the handler drops TaskID/Status from the filter
// and returns every row. Here each filter is asserted against a per-task
// expected set, and a nonexistent task id must yield zero rows rather than the
// full listing.
func TestCLI_DesignsListFilters(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "List Filters Project")
	projectID := e2eutil.ExtractID(t, projOut)

	taskOutA := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Filter task A")
	taskIDA := e2eutil.ExtractID(t, taskOutA)

	taskOutB := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Filter task B")
	taskIDB := e2eutil.ExtractID(t, taskOutB)

	designA := createDesignForTask(t, db, taskIDA)
	designB := createDesignForTask(t, db, taskIDB)

	// Positive control: an unfiltered listing sees both seeded designs. If
	// this fails, the per-filter assertions below are meaningless.
	e2eutil.AssertItemIDs(t, "designs list (unfiltered)", e2eutil.ListItemIDs(t, db, "designs", "--project-id", projectID), []string{designA, designB})

	// Each --task-id filter must isolate its own design. An ignored filter
	// returns both ids here, which the set comparison reports as got [A B].
	e2eutil.AssertItemIDs(t, "designs list --task-id A", e2eutil.ListItemIDs(t, db, "designs", "--project-id", projectID, "--task-id", taskIDA), []string{designA})
	e2eutil.AssertItemIDs(t, "designs list --task-id B", e2eutil.ListItemIDs(t, db, "designs", "--project-id", projectID, "--task-id", taskIDB), []string{designB})

	// A well-formed but nonexistent task id must return ZERO rows. If the
	// filter were ignored this returns the full listing; the message names
	// exactly that failure mode.
	const nonexistentTaskID = "ffffffffffffffff"
	if got := e2eutil.ListItemIDs(t, db, "designs", "--project-id", projectID, "--task-id", nonexistentTaskID); len(got) != 0 {
		t.Errorf("designs list --task-id %s: filter ignored (expected zero rows, got %v -- the full listing)", nonexistentTaskID, got)
	}

	// Both designs stay draft. `--status approved` is asserted EMPTY rather
	// than populated because approval is not exercised here -- and pinning it
	// would couple this filter test to the CLI approval path, which
	// TestCLI_DesignsListFilterByStatus already covers for a populated
	// non-draft status (rejected). An ignored status filter returns both
	// drafts here, which the assertions report.
	if got := e2eutil.ListItemIDs(t, db, "designs", "--project-id", projectID, "--status", "approved"); len(got) != 0 {
		t.Errorf("designs list --status approved: status filter ignored (expected zero rows, got %v -- both drafts)", got)
	}
	e2eutil.AssertItemIDs(t, "designs list --status draft", e2eutil.ListItemIDs(t, db, "designs", "--project-id", projectID, "--status", "draft"), []string{designA, designB})
}

func TestCLI_DesignsGet(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Get Design Project")
	projectID := e2eutil.ExtractID(t, projOut)

	taskOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task for get")
	taskID := e2eutil.ExtractID(t, taskOut)

	createOut := e2eutil.MustRunCLI(t, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)
	designID := e2eutil.ExtractID(t, createOut)

	stdout, _, err := e2eutil.RunCLI(t, db, "designs", "get", designID)
	if err != nil {
		t.Fatalf("get design: %v", err)
	}
	if !strings.Contains(stdout, designID) {
		t.Errorf("get should show design ID, got: %q", stdout)
	}
	// JSON output: content is escaped as <problem_analysis>; we accept
	// either form so the assertion survives format tweaks.
	if !strings.Contains(stdout, "problem_analysis") {
		t.Errorf("get should show content, got: %q", stdout)
	}
	if !strings.Contains(stdout, taskID) {
		t.Errorf("get should show task ID, got: %q", stdout)
	}
}

func TestCLI_DesignsGetByTask(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "GetByTask Design Project")
	projectID := e2eutil.ExtractID(t, projOut)

	taskOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Lookup task")
	taskID := e2eutil.ExtractID(t, taskOut)

	createOut := e2eutil.MustRunCLI(t, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)
	designID := e2eutil.ExtractID(t, createOut)

	// `designs get-by-task <task-id>` routes as `designs get_by_task
	// --task-id <task-id>` via the proxy. The action enum uses snake_case;
	// the positional-arg heuristic in pluginproxy.command_builder binds
	// the first positional to schema property `id` when present, but
	// `get_by_task`'s schema branch keys on `task_id`, so we use the
	// flag form here to keep the assertion deterministic.
	stdout, _, err := e2eutil.RunCLI(t, db, "designs", "get_by_task", "--task-id", taskID)
	if err != nil {
		t.Fatalf("get-by-task: %v", err)
	}
	if !strings.Contains(stdout, designID) {
		t.Errorf("get-by-task should show design ID %s, got: %q", designID, stdout)
	}
	if !strings.Contains(stdout, taskID) {
		t.Errorf("get-by-task should show task ID, got: %q", stdout)
	}
}

func TestCLI_DesignsUpdateStatus(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Update Design Project")
	projectID := e2eutil.ExtractID(t, projOut)

	taskOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Update design task")
	taskID := e2eutil.ExtractID(t, taskOut)

	createOut := e2eutil.MustRunCLI(t, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)
	designID := e2eutil.ExtractID(t, createOut)

	// Use rejected — the approved transition is now gated on a clean
	// review; rejected exercises the same status-update plumbing without
	// needing review evidence.
	stdout, _, err := e2eutil.RunCLI(t, db, "designs", "update", designID, "--status", "rejected")
	if err != nil {
		t.Fatalf("update design status: %v", err)
	}
	if !strings.Contains(stdout, "rejected") {
		t.Errorf("should show rejected status, got: %q", stdout)
	}
	// Content should be preserved (JSON-escaped or raw).
	if !strings.Contains(stdout, "problem_analysis") {
		t.Errorf("should preserve content, got: %q", stdout)
	}
}

func TestCLI_DesignsUpdateContent(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Update Content Project")
	projectID := e2eutil.ExtractID(t, projOut)

	taskOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Content update task")
	taskID := e2eutil.ExtractID(t, taskOut)

	createOut := e2eutil.MustRunCLI(t, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)
	designID := e2eutil.ExtractID(t, createOut)

	stdout, _, err := e2eutil.RunCLI(t, db, testfixture.DesignFlags([]string{"designs", "update", designID}, e2eutil.UpdatedDesignContent)...)
	if err != nil {
		t.Fatalf("update design content: %v", err)
	}
	if !strings.Contains(stdout, "Updated problem") {
		t.Errorf("should show updated content, got: %q", stdout)
	}
	// Status should be preserved as draft.
	if !strings.Contains(stdout, "draft") {
		t.Errorf("should preserve draft status, got: %q", stdout)
	}
}

func TestCLI_DesignsDelete(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Delete Design Project")
	projectID := e2eutil.ExtractID(t, projOut)

	taskOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Delete design task")
	taskID := e2eutil.ExtractID(t, taskOut)

	createOut := e2eutil.MustRunCLI(t, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)
	designID := e2eutil.ExtractID(t, createOut)

	stdout, _, err := e2eutil.RunCLI(t, db, "designs", "delete", designID)
	if err != nil {
		t.Fatalf("delete design: %v", err)
	}
	// The proxy emits the plugin's "deleted" payload directly. The design
	// ID is verified by the get-after-delete probe below.
	if !strings.Contains(stdout, "deleted") {
		t.Errorf("should confirm deletion, got: %q", stdout)
	}

	// Verify gone.
	_, stderr, err := e2eutil.RunCLI(t, db, "designs", "get", designID)
	if err == nil {
		t.Fatal("get deleted design should fail")
	}
	if !strings.Contains(stderr, "not found") {
		t.Errorf("stderr should mention not found, got: %q", stderr)
	}
}

func TestCLI_DesignsCreateFromFile(t *testing.T) {
	// The legacy `weft designs create --file <path>` CLI-only flag has no
	// equivalent in the weft-local designs plugin tool — the proxy exposes
	// only schema-declared parameters, and the plugin schema requires the
	// content to be passed in-band (as `--content` or via the structured
	// section flags). The file-reading convenience was a CLI shim that did
	// not survive the plugin migration. Operators piping a file continue to
	// work via `weft designs create --task-id <id> --content
	// "$(cat <path>)"`. Follow-up: schema-driven file upload on the proxy
	// (a generic --content-file flag handled at the proxy layer before
	// dispatch).
	t.Skip("intentional UX change: --file flag removed; use --content \"$(cat path)\"")
}

func TestCLI_DesignsCreateDuplicateTaskFails(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Dup Design Project")
	projectID := e2eutil.ExtractID(t, projOut)

	taskOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Dup design task")
	taskID := e2eutil.ExtractID(t, taskOut)

	// First design should succeed.
	_, _, err := e2eutil.RunCLI(t, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)
	if err != nil {
		t.Fatalf("first create: %v", err)
	}

	// Second design with same task_id should fail (UNIQUE constraint).
	_, stderr, err := e2eutil.RunCLI(t, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)
	if err == nil {
		t.Fatal("duplicate task_id should fail")
	}
	if !strings.Contains(stderr, "conflict") {
		t.Errorf("error should mention conflict, got: %q", stderr)
	}
}

func TestCLI_DesignsListFilterByStatus(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Filter Designs Project")
	projectID := e2eutil.ExtractID(t, projOut)

	taskOut1 := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Filter task 1")
	taskID1 := e2eutil.ExtractID(t, taskOut1)

	taskOut2 := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Filter task 2")
	taskID2 := e2eutil.ExtractID(t, taskOut2)

	// Create one draft and one rejected design to exercise the status filter.
	createOut1 := e2eutil.MustRunCLI(t, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID1, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)
	designID1 := e2eutil.ExtractID(t, createOut1)
	_, _, _ = e2eutil.RunCLI(t, db, "designs", "update", designID1, "--status", "rejected")

	_, _, _ = e2eutil.RunCLI(t, db, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID2, "--agent-id", "e2e-cli-design-author"}, e2eutil.ValidDesignContent)...)

	// Filter by rejected — should only show the first.
	stdout, _, err := e2eutil.RunCLI(t, db, "designs", "list", "--project-id", projectID, "--status", "rejected")
	if err != nil {
		t.Fatalf("list with status filter: %v", err)
	}
	if !strings.Contains(stdout, taskID1) {
		t.Errorf("filtered list should contain rejected design's task, got: %q", stdout)
	}
	if strings.Contains(stdout, taskID2) {
		t.Errorf("filtered list should not contain draft design's task, got: %q", stdout)
	}
}
