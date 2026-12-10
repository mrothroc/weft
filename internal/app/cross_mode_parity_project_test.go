// Cross-mode Project-vertical parity assertions.
//
// PURPOSE
// =======
// Lock in the structural outcome of the Project entity extraction so
// a regression that would re-introduce the host bridge or weaken plugin
// ownership of Project fails loudly in CI.
//
// SCOPE
// =====
// Mirrors the Journey / Epic pattern at six assertion shapes
// (see cross_mode_parity_journey_test.go and
// cross_mode_parity_epic_test.go for the template rationale). Sources:
//
//   - plugins/weft-local/internal/model/project.go - canonical Project
//     struct (8 fields), CreateProject (5 fields), UpdateProject (5 *string
//     fields).
//   - plugins/weft-local/model/project.go - public proxy aliases for
//     Project / CreateProject / UpdateProject.
//   - plugins/weft-local/plugin.yaml - bundle.tools[].name="projects".
//
// Project has no generated lifecycle file, ProjectStatus type/enum,
// ProjectProcessName constant, IsProjectStatus helper, or ProjectStatuses()
// helper: Status is plain string and the whitelist is enforced by the SQLite
// CHECK constraint. Project also has no DueDate field, so UpdateProject has
// no **time.Time double-pointer field; every update field is a bare *string.
//
// Each assertion lives in its own top-level
// TestCrossModeParity_Project_* function so a single failure points
// directly at the regressed invariant.
//
// Type-identity dimensions live in plugins/weft-local/model since R3 G1;
// this host file retains the non-model structural dimensions.
//
// CI WIRING
// =========
// The Makefile target `make parity-suite` already selects
// ^TestCrossModeParity_ so this file's tests are picked up without any
// Makefile change.

package app

import (
	"os"
	"testing"
)

// =====================================================================
// Dimension 1: host Project model bridge is absent
// =====================================================================

// TestCrossModeParity_Project_HostModelAbsent asserts that host-side
// Project model files and aliases stay deleted. The path is a
// defense-in-depth guard against a future host reintroduction. aliases.go
// must not re-export Project symbols after the alias deletion.
func TestCrossModeParity_Project_HostModelAbsent(t *testing.T) {
	t.Parallel()
	assertHostModelAbsentAndAliasGone(t, "Project", "project.go",
		[]string{"Project", "CreateProject", "UpdateProject"})
}

// =====================================================================
// Dimension 2: public proxy at canonical import path
// =====================================================================

// TestCrossModeParity_Project_PluginProxyExists asserts the public-import
// proxy file for Project is present. Project is re-exported through
// plugins/weft-local/model/project.go alongside other SDLC entities.
func TestCrossModeParity_Project_PluginProxyExists(t *testing.T) {
	t.Parallel()
	required := "../../plugins/weft-local/model/project.go"
	if _, err := os.Stat(required); err != nil {
		if os.IsNotExist(err) {
			t.Errorf("public proxy file %q missing - callers can no longer reach Project types without importing plugin internal/ code", required)
		} else {
			t.Fatalf("stat %q: %v", required, err)
		}
	}
}

// =====================================================================
// Dimension 3: canonical implementation in plugin internal/
// =====================================================================

// TestCrossModeParity_Project_CanonicalImplExists asserts the canonical
// Project implementation file is present under the plugin internal model
// package. The public proxy is a thin re-export over this file.
func TestCrossModeParity_Project_CanonicalImplExists(t *testing.T) {
	t.Parallel()
	required := "../../plugins/weft-local/internal/model/project.go"
	if _, err := os.Stat(required); err != nil {
		if os.IsNotExist(err) {
			t.Errorf("canonical impl file %q missing - proxy re-exports point at a non-existent home", required)
		} else {
			t.Fatalf("stat %q: %v", required, err)
		}
	}
}

// Dimension 4 moved to plugins/weft-local/model/cross_mode_parity_typeidentity_test.go.

// =====================================================================
// Dimension 5: plugin migration runner handles project schema
// =====================================================================

// Relocated in R3: the per-vertical migration-runner backstop now lives in
// plugins/weft-local/embeddedstorage/cohabitation_migration_vertical_test.go
// next to the cohabitation runner it asserts.

// =====================================================================
// Dimension 6: bundle.tools["projects"] ownership per mode
// =====================================================================

var expectedProjectToolOwnerships = []expectedToolOwnership{
	{
		tool: "projects",
		perMode: map[string]string{
			// Precedence-only: cloud (SourceUser) outranks the embedded weft-local
			// and registers its bundle tool in every parity iteration (no mode gate).
			"basic": "example-cloud",
			"local": "example-cloud",
			"cloud": "example-cloud",
		},
	},
}

// TestCrossModeParity_Project_BundleToolOwnership exercises the
// production registration flow for each mode and asserts the "projects"
// bundle tool is served by the documented owner.
func TestCrossModeParity_Project_BundleToolOwnership(t *testing.T) {
	t.Parallel()
	assertBundleToolOwnershipContract(t, expectedProjectToolOwnerships, "project")
}
