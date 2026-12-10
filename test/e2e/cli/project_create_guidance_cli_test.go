package cli

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestCLI_ProjectCreateGuidance drives the real binary's `projects create` and
// checks the public response's pattern_guidance: a new project's next step is
// a project-only task, and epic/release planning is optional.
func TestCLI_ProjectCreateGuidance(t *testing.T) {
	db := e2eutil.TestDB(t)
	stdout, stderr, err := e2eutil.RunCLI(t, db, "projects", "create", "--name", "Guidance Project")
	if err != nil {
		t.Fatalf("projects create failed: %v\nstderr: %s", err, stderr)
	}

	var project map[string]any
	if err := json.Unmarshal([]byte(stdout), &project); err != nil {
		t.Fatalf("projects create output should be JSON: %v for %q", err, stdout)
	}
	e2eutil.AssertProjectCreateGuidance(t, project)
}
