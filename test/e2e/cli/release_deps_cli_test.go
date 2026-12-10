//nolint:dupl // Independent entity boundary fixtures intentionally preserve their original assertions.
package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestCLI_ReleaseDeps_AddAndList(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a project and two releases.
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Rel Dep Project")
	projectID := e2eutil.ExtractID(t, projOut)

	r1Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0")
	release1 := e2eutil.ExtractID(t, r1Out)

	r2Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v2.0")
	release2 := e2eutil.ExtractID(t, r2Out)

	// Add dependency: v2.0 depends on v1.0.
	addOut, _, err := e2eutil.RunCLI(t, db, "releases", "add_dep", "--release-id", release2, "--depends-on-release-id", release1)
	if err != nil {
		t.Fatalf("add dep: %v", err)
	}
	// The plugin proxy returns the created dependency as JSON.
	var dep struct {
		ID                 string `json:"id"`
		ReleaseID          string `json:"release_id"`
		DependsOnReleaseID string `json:"depends_on_release_id"`
	}
	if err := json.Unmarshal([]byte(addOut), &dep); err != nil {
		t.Fatalf("add output should be JSON, got error %v for %q", err, addOut)
	}
	if dep.ID == "" {
		t.Errorf("add output should contain a non-empty id, got: %q", addOut)
	}
	if dep.ReleaseID != release2 {
		t.Errorf("add output release_id = %q, want %q", dep.ReleaseID, release2)
	}
	if dep.DependsOnReleaseID != release1 {
		t.Errorf("add output depends_on_release_id = %q, want %q", dep.DependsOnReleaseID, release1)
	}

	// List deps for release2 (default direction).
	listOut, _, err := e2eutil.RunCLI(t, db, "releases", "list_deps", "--release-id", release2)
	if err != nil {
		t.Fatalf("list deps: %v", err)
	}
	if !strings.Contains(listOut, release1) {
		t.Errorf("list should show depends-on %s, got: %q", release1, listOut)
	}
}

func TestCLI_ReleaseDeps_DirectionBlockedBy(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Rel Dir Project")
	projectID := e2eutil.ExtractID(t, projOut)

	r1Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0")
	relA := e2eutil.ExtractID(t, r1Out)

	r2Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v2.0")
	relB := e2eutil.ExtractID(t, r2Out)

	// B depends on A.
	_, _, _ = e2eutil.RunCLI(t, db, "releases", "add_dep", "--release-id", relB, "--depends-on-release-id", relA)

	// --direction blocked_by from B's perspective should show A.
	listOut, _, err := e2eutil.RunCLI(t, db, "releases", "list_deps", "--release-id", relB, "--direction", "blocked_by")
	if err != nil {
		t.Fatalf("list blocked_by: %v", err)
	}
	if !strings.Contains(listOut, relA) {
		t.Errorf("blocked_by should show %s, got: %q", relA, listOut)
	}
}

func TestCLI_ReleaseDeps_DirectionBlocks(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Rel Blocks Project")
	projectID := e2eutil.ExtractID(t, projOut)

	r1Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0")
	relA := e2eutil.ExtractID(t, r1Out)

	r2Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v2.0")
	relB := e2eutil.ExtractID(t, r2Out)

	// B depends on A.
	_, _, _ = e2eutil.RunCLI(t, db, "releases", "add_dep", "--release-id", relB, "--depends-on-release-id", relA)

	// --direction blocks from A's perspective should show B.
	listOut, _, err := e2eutil.RunCLI(t, db, "releases", "list_deps", "--release-id", relA, "--direction", "blocks")
	if err != nil {
		t.Fatalf("list blocks: %v", err)
	}
	if !strings.Contains(listOut, relB) {
		t.Errorf("blocks should show %s, got: %q", relB, listOut)
	}
}

func TestCLI_ReleaseDeps_Remove(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Rel Rm Dep Project")
	projectID := e2eutil.ExtractID(t, projOut)

	r1Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0")
	rel1 := e2eutil.ExtractID(t, r1Out)

	r2Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v2.0")
	rel2 := e2eutil.ExtractID(t, r2Out)

	// Add and capture the dependency ID.
	addOut := e2eutil.MustRunCLI(t, db, "releases", "add_dep", "--release-id", rel2, "--depends-on-release-id", rel1)
	depID := e2eutil.ExtractID(t, addOut)

	// Remove it by dependency ID.
	removeOut, _, err := e2eutil.RunCLI(t, db, "releases", "remove_dep", "--dependency-id", depID)
	if err != nil {
		t.Fatalf("remove dep: %v", err)
	}
	if !strings.Contains(removeOut, "\"deleted\":true") {
		t.Errorf("remove output should report deletion, got: %q", removeOut)
	}

	// List should be empty (empty JSON array).
	listOut, _, err := e2eutil.RunCLI(t, db, "releases", "list_deps", "--release-id", rel2)
	if err != nil {
		t.Fatalf("list deps: %v", err)
	}
	if strings.Contains(listOut, rel1) {
		t.Errorf("list should not contain %s after removal, got: %q", rel1, listOut)
	}
}

func TestCLI_ReleaseDeps_SelfDependencyError(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Rel Self Dep Project")
	projectID := e2eutil.ExtractID(t, projOut)

	r1Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0")
	relSelf := e2eutil.ExtractID(t, r1Out)

	// Self-dependency should fail.
	_, stderr, err := e2eutil.RunCLI(t, db, "releases", "add_dep", "--release-id", relSelf, "--depends-on-release-id", relSelf)
	if err == nil {
		t.Fatal("self-dependency should fail with non-zero exit")
	}
	if !strings.Contains(stderr, "itself") {
		t.Errorf("error should mention 'itself', got stderr: %q", stderr)
	}
}

func TestCLI_ReleaseDeps_CycleDetection(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Rel Cycle Project")
	projectID := e2eutil.ExtractID(t, projOut)

	r1Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0")
	relA := e2eutil.ExtractID(t, r1Out)

	r2Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v2.0")
	relB := e2eutil.ExtractID(t, r2Out)

	r3Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v3.0")
	relC := e2eutil.ExtractID(t, r3Out)

	// A -> B -> C (A depends on B, B depends on C).
	_, _, err := e2eutil.RunCLI(t, db, "releases", "add_dep", "--release-id", relA, "--depends-on-release-id", relB)
	if err != nil {
		t.Fatalf("add A->B: %v", err)
	}

	_, _, err = e2eutil.RunCLI(t, db, "releases", "add_dep", "--release-id", relB, "--depends-on-release-id", relC)
	if err != nil {
		t.Fatalf("add B->C: %v", err)
	}

	// C -> A would create a cycle, should fail.
	_, stderr, err := e2eutil.RunCLI(t, db, "releases", "add_dep", "--release-id", relC, "--depends-on-release-id", relA)
	if err == nil {
		t.Fatal("cycle-creating dependency should fail with non-zero exit")
	}
	if !strings.Contains(stderr, "cycle") {
		t.Errorf("error should mention 'cycle', got stderr: %q", stderr)
	}
}

func TestCLI_ReleaseDeps_CascadeDeleteRelease(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Rel Cascade Project")
	projectID := e2eutil.ExtractID(t, projOut)

	r1Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0")
	rel1 := e2eutil.ExtractID(t, r1Out)

	r2Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v2.0")
	rel2 := e2eutil.ExtractID(t, r2Out)

	// rel2 depends on rel1.
	_, _, _ = e2eutil.RunCLI(t, db, "releases", "add_dep", "--release-id", rel2, "--depends-on-release-id", rel1)

	// Delete rel1; cascade should remove the dependency.
	_, _, err := e2eutil.RunCLI(t, db, "releases", "delete", rel1)
	if err != nil {
		t.Fatalf("delete release: %v", err)
	}

	// List deps for rel2 should be an empty JSON array now.
	listOut, _, err := e2eutil.RunCLI(t, db, "releases", "list_deps", "--release-id", rel2)
	if err != nil {
		t.Fatalf("list deps: %v", err)
	}
	var deps []map[string]any
	if err := json.Unmarshal([]byte(listOut), &deps); err != nil {
		t.Fatalf("list output should be a JSON array, got error %v for %q", err, listOut)
	}
	if len(deps) != 0 {
		t.Errorf("expected 0 deps after cascade delete, got %d: %q", len(deps), listOut)
	}
}
