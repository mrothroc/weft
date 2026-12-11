package cli

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/shlex"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestCLI_ProjectCreateGuidance drives the real binary's `projects create` and
// checks the public response's pattern_guidance: a new project's next step is
// a project-only task, and epic/release planning is optional.
func TestCLI_ProjectCreateGuidance(t *testing.T) {
	db := e2eutil.TestDB(t)
	root := e2eutil.InitializedProject(t)
	stdout, stderr, err := e2eutil.RunCLIInDir(t, db, root, "projects", "create", "--name", "Guidance Project")
	if err != nil {
		t.Fatalf("projects create failed: %v\nstderr: %s", err, stderr)
	}

	var project map[string]any
	if err := json.Unmarshal([]byte(stdout), &project); err != nil {
		t.Fatalf("projects create output should be JSON: %v for %q", err, stdout)
	}
	command := e2eutil.AssertCLIProjectCreateGuidance(t, project)
	args, err := shlex.Split(command)
	if err != nil || len(args) < 5 || args[0] != "weft" {
		t.Fatalf("expected runnable weft CLI guidance, got %q (%v)", command, err)
	}
	name := slices.Index(args, "--name")
	if name < 0 || name+1 >= len(args) || args[name+1] != "Task Title" {
		t.Fatalf("expected --name with the task title, got %q", args)
	}
	stdout = e2eutil.MustRunCLIInDir(t, db, root, args[1:]...)
	var task struct {
		ProjectID string `json:"project_id"`
		Title     string `json:"title"`
	}
	if err := json.Unmarshal([]byte(stdout), &task); err != nil {
		t.Fatalf("tasks create output should be JSON: %v for %q", err, stdout)
	}
	if task.ProjectID != project["id"] || task.Title != args[name+1] {
		t.Errorf("guidance created the wrong task: %+v", task)
	}
}
