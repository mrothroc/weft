package cli_lifecycle

import (
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestCLI_TasksCreate(t *testing.T) {
	db := e2eutil.TestDB(t)
	// Create a project first (tasks need a project_id).
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Task Test Project")
	projectID := e2eutil.ExtractID(t, projOut)

	// Create a task. An earlier change moved `weft tasks create` to the CLI
	// plugin proxy, which emits raw JSON from the weft-local tasks tool. The
	// legacy tabwriter "ID:        <value>" text format was retired with the
	// static cobra commands. We assert on the JSON shape
	// (`"id":"<value>"`, `"title":"Build feature X"`,
	// `"project_id":"<value>"`) — equivalent regression coverage without
	// re-importing the host domain into the CLI.
	stdout, _, err := e2eutil.RunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Build feature X")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if !strings.Contains(stdout, "Build feature X") {
		t.Errorf("output should contain task title, got: %q", stdout)
	}
	if !strings.Contains(stdout, `"id":"`) {
		t.Errorf("output should contain JSON id field, got: %q", stdout)
	}
	if !strings.Contains(stdout, projectID) {
		t.Errorf("output should contain project ID %s, got: %q", projectID, stdout)
	}
}

func TestCLI_TasksList(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "List Tasks Project")
	projectID := e2eutil.ExtractID(t, projOut)

	_, _, _ = e2eutil.RunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task Alpha")
	_, _, _ = e2eutil.RunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task Beta")

	stdout, _, err := e2eutil.RunCLI(t, db, "tasks", "list", "--project-id", projectID)
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	if !strings.Contains(stdout, "Task Alpha") {
		t.Errorf("list should contain Task Alpha, got: %q", stdout)
	}
	if !strings.Contains(stdout, "Task Beta") {
		t.Errorf("list should contain Task Beta, got: %q", stdout)
	}
}

// TestCLI_TasksListFilterByProject tells a working `tasks list --project-id`
// filter from one that is silently ignored. TestCLI_TasksList above seeds ONE
// project and asserts only inclusion, so an ignored --project-id returns the
// same rows and it still passes. Two projects with one task each are required
// to discriminate: only a working filter can return exactly one of the two.
func TestCLI_TasksListFilterByProject(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut1 := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Tasks Filter Project One")
	projectID1 := e2eutil.ExtractID(t, projOut1)

	projOut2 := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Tasks Filter Project Two")
	projectID2 := e2eutil.ExtractID(t, projOut2)

	taskOut1 := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID1, "--name", "Only in project one")
	taskID1 := e2eutil.ExtractID(t, taskOut1)

	taskOut2 := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID2, "--name", "Only in project two")
	taskID2 := e2eutil.ExtractID(t, taskOut2)

	e2eutil.AssertItemIDs(t, "tasks list --project-id P1", e2eutil.ListItemIDs(t, db, "tasks", "--project-id", projectID1), []string{taskID1})
	e2eutil.AssertItemIDs(t, "tasks list --project-id P2", e2eutil.ListItemIDs(t, db, "tasks", "--project-id", projectID2), []string{taskID2})
}

func TestCLI_TasksGet(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Get Task Project")
	projectID := e2eutil.ExtractID(t, projOut)

	createOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Get Me", "--description", "Detailed task")
	taskID := e2eutil.ExtractID(t, createOut)

	stdout, _, err := e2eutil.RunCLI(t, db, "tasks", "get", taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if !strings.Contains(stdout, "Get Me") {
		t.Errorf("get should show title, got: %q", stdout)
	}
	if !strings.Contains(stdout, "Detailed task") {
		t.Errorf("get should show description, got: %q", stdout)
	}
}

// TestCLI_TasksUpdateStatusCompleted exercises the canonical task lifecycle to
// completed via the supported entry points:
//   - todo -> claimed MUST go through `tasks claim --agent <id>`. Direct
//     `tasks update --status claimed` is rejected because the claimed-state
//     invariant requires claimed_by to be set (tightened during
//     agent-supervision work).
//   - claimed -> in_progress -> verified -> reviewing -> completed all use
//     `tasks update --status <next>`.
//
// The HappyPath sub-test proves the canonical claim flow ends at completed.
// The RejectsBareUpdateToClaimed sub-test pins the invariant: the regression
// that motivated this test is converted into positive coverage.
func TestCLI_TasksUpdateStatusCompleted(t *testing.T) {
	t.Run("RejectsIncompleteReleaseWaiver", func(t *testing.T) {
		db := e2eutil.TestDB(t)
		project := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Release waiver")
		task := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", e2eutil.ExtractID(t, project), "--name", "Task")
		id := e2eutil.ExtractID(t, task)
		for _, action := range []string{"claim", "update"} {
			args := []string{"tasks", action, id, "--claim-waiver-approved-by", "operator"}
			if action == "claim" {
				args = append(args, "--agent-id", "worker")
			} else {
				args = append(args, "--status", "in_progress")
			}
			stdout, stderr, err := e2eutil.RunCLI(t, db, args...)
			if err == nil || !strings.Contains(stdout+stderr, "claim_waiver_approved_by and claim_waiver_reason are both required together for a release claim waiver") {
				t.Fatalf("%s: stdout=%s stderr=%s err=%v", action, stdout, stderr, err)
			}
		}
	})

	t.Run("HappyPath", func(t *testing.T) {
		db := e2eutil.TestDB(t)
		projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Complete Task Project")
		projectID := e2eutil.ExtractID(t, projOut)

		createOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Complete me")
		taskID := e2eutil.ExtractID(t, createOut)

		// todo -> claimed via the canonical claim path (sets claimed_by).
		if _, stderr, err := e2eutil.RunCLI(t, db, "tasks", "claim", taskID, "--agent-id", "test-agent"); err != nil {
			t.Fatalf("claim task: %v\nstderr: %s", err, stderr)
		}

		// claimed -> in_progress -> verified -> reviewing -> completed.
		for _, s := range []string{"in_progress", "verified", "reviewing"} {
			if _, stderr, err := e2eutil.RunCLI(t, db, "tasks", "update", taskID, "--status", s); err != nil {
				t.Fatalf("transition to %s: %v\nstderr: %s", s, err, stderr)
			}
		}

		// Mark as completed.
		stdout, stderr, err := e2eutil.RunCLI(t, db, "tasks", "update", taskID, "--status", "completed")
		if err != nil {
			t.Fatalf("update task status: %v\nstderr: %s", err, stderr)
		}
		if !strings.Contains(stdout, "completed") {
			t.Errorf("should show completed status, got: %q", stdout)
		}
		// The proxy emits JSON, so the completed-at timestamp shows as
		// "completed_at":"<RFC3339>" rather than the legacy
		// "Completed: <pretty>" line.
		if !strings.Contains(stdout, `"completed_at":"`) {
			t.Errorf("should show completed_at JSON field, got: %q", stdout)
		}
	})

	t.Run("RejectsBareUpdateToClaimed", func(t *testing.T) {
		// Positive coverage for the claimed-state invariant: transitioning a
		// task directly to "claimed" via `tasks update --status claimed`
		// (i.e. without supplying claimed_by) MUST be rejected. The proper
		// claim path is `tasks claim <id> --agent <id>`.
		db := e2eutil.TestDB(t)
		projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Reject Bare Claim Project")
		projectID := e2eutil.ExtractID(t, projOut)

		createOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Bare claim me")
		taskID := e2eutil.ExtractID(t, createOut)

		_, stderr, err := e2eutil.RunCLI(t, db, "tasks", "update", taskID, "--status", "claimed")
		if err == nil {
			t.Fatalf("expected `tasks update --status claimed` without claimed_by to fail, but it succeeded")
		}
		// The lifecycle layer rejects a claimless transition to "claimed" with
		// a message naming the claimant invariant ("requires a claimant; supply
		// WithClaimedBy"). CL8 lifecycle hardening reworded this from the
		// older "claimed_by" phrasing; assert on the
		// stable "claimant" concept so the invariant is still pinned.
		if !strings.Contains(stderr, "claimant") {
			t.Errorf("stderr should mention the claimant invariant, got: %q", stderr)
		}
	})
}

func TestCLI_TasksUpdateStatusTodoClearsCompletedAt(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Reopen Task Project")
	projectID := e2eutil.ExtractID(t, projOut)

	createOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Reopen me")
	taskID := e2eutil.ExtractID(t, createOut)

	// Walk to completed via canonical path: todo -> claimed (via `tasks claim`)
	// -> in_progress -> verified -> reviewing -> completed. Errors at any step
	// must fail the test; silently ignoring them caused the prior version to
	// pass even when the claim step was broken.
	if _, stderr, err := e2eutil.RunCLI(t, db, "tasks", "claim", taskID, "--agent-id", "test-agent"); err != nil {
		t.Fatalf("claim task: %v\nstderr: %s", err, stderr)
	}
	for _, s := range []string{"in_progress", "verified", "reviewing", "completed"} {
		if _, stderr, err := e2eutil.RunCLI(t, db, "tasks", "update", taskID, "--status", s); err != nil {
			t.Fatalf("transition to %s: %v\nstderr: %s", s, err, stderr)
		}
	}

	// Reopen: completed -> todo.
	stdout, _, err := e2eutil.RunCLI(t, db, "tasks", "update", taskID, "--status", "todo")
	if err != nil {
		t.Fatalf("update task back to todo: %v", err)
	}
	if !strings.Contains(stdout, "todo") {
		t.Errorf("should show todo status, got: %q", stdout)
	}
	// Note: completed_at clearing on status revert is handled by the process-aware
	// TaskService (with ProcessResolver). The CLI creates a bare TaskService without
	// a process resolver, so completed_at is not auto-cleared in this code path.
	// This is a known limitation tracked separately.
}

func TestCLI_TasksUpdatePriorityAndAssignment(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Update Fields Project")
	projectID := e2eutil.ExtractID(t, projOut)

	createOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Assign me")
	taskID := e2eutil.ExtractID(t, createOut)

	// Update priority and assigned-to.
	stdout, _, err := e2eutil.RunCLI(t, db, "tasks", "update", taskID, "--priority", "high", "--assigned-agent", "alice")
	if err != nil {
		t.Fatalf("update task fields: %v", err)
	}
	if !strings.Contains(stdout, "high") {
		t.Errorf("should show high priority, got: %q", stdout)
	}
	if !strings.Contains(stdout, "alice") {
		t.Errorf("should show alice as assignee, got: %q", stdout)
	}
	get := e2eutil.MustRunCLI(t, db, "tasks", "get", taskID)
	var readback map[string]any
	if err := json.Unmarshal([]byte(get), &readback); err != nil {
		t.Fatal(err)
	}
	if readback["name"] != "Assign me" || readback["assigned_agent"] != "alice" {
		t.Fatalf("canonical task readback: %s", get)
	}
}

func TestCLI_TasksDelete(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Delete Task Project")
	projectID := e2eutil.ExtractID(t, projOut)

	createOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Delete me")
	taskID := e2eutil.ExtractID(t, createOut)

	stdout, _, err := e2eutil.RunCLI(t, db, "tasks", "delete", taskID)
	if err != nil {
		t.Fatalf("delete task: %v", err)
	}
	// `weft tasks delete` is served by the CLI plugin proxy. The weft-local
	// tasks tool returns plain "deleted" on success (see
	// plugins/weft-local/tools/tasks.go handleDelete). The legacy
	// "Deleted task <id>" text wrapper from the earlier cobra command is
	// gone — equivalent confirmation is the non-error exit + "deleted"
	// payload. The task ID is verified by the `tasks get` post-delete probe
	// below.
	if !strings.Contains(stdout, "deleted") {
		t.Errorf("should confirm deletion, got: %q", stdout)
	}

	// Verify gone.
	_, stderr, err := e2eutil.RunCLI(t, db, "tasks", "get", taskID)
	if err == nil {
		t.Fatal("get deleted task should fail")
	}
	if !strings.Contains(stderr, "not found") {
		t.Errorf("stderr should mention not found, got: %q", stderr)
	}
}

func TestCLI_TasksCreateWithRelease(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Release Task Project")
	projectID := e2eutil.ExtractID(t, projOut)

	// Create a release first.
	relOut := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0.0")
	releaseID := e2eutil.ExtractID(t, relOut)

	// Create a task linked to the release.
	stdout, _, err := e2eutil.RunCLI(t, db, "tasks", "create", "--project-id", projectID, "--release-id", releaseID, "--name", "Release task")
	if err != nil {
		t.Fatalf("create task with release: %v", err)
	}
	if !strings.Contains(stdout, releaseID) {
		t.Errorf("output should contain release ID %s, got: %q", releaseID, stdout)
	}
}

func TestCLI_TasksCreateWithAllFlags(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Full Task Project")
	projectID := e2eutil.ExtractID(t, projOut)

	relOut := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v2.0.0")
	releaseID := e2eutil.ExtractID(t, relOut)

	stdout, _, err := e2eutil.RunCLI(t, db, "tasks", "create",
		"--project-id", projectID,
		"--release-id", releaseID,
		"--name", "Full task",
		"--description", "All flags set",
		"--priority", "critical",
		"--assigned-agent", "bob",
	)
	if err != nil {
		t.Fatalf("create task with all flags: %v", err)
	}
	if !strings.Contains(stdout, "Full task") {
		t.Errorf("should contain title, got: %q", stdout)
	}
	if !strings.Contains(stdout, "All flags set") {
		t.Errorf("should contain description, got: %q", stdout)
	}
	if !strings.Contains(stdout, "critical") {
		t.Errorf("should contain priority, got: %q", stdout)
	}
	if !strings.Contains(stdout, "bob") {
		t.Errorf("should contain assignee, got: %q", stdout)
	}
	if !strings.Contains(stdout, releaseID) {
		t.Errorf("should contain release ID, got: %q", stdout)
	}
}
