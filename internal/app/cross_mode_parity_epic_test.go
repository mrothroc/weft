// Cross-mode Epic-vertical parity assertions.
//
// PURPOSE
// =======
// Lock in the structural outcome of the Epic entity extraction so a
// regression that would re-introduce the host bridge or weaken plugin
// ownership of Epic fails loudly in CI.
//
// SCOPE
// =====
// Mirrors the Release / Design parity pattern at six assertion shapes
// (see cross_mode_parity_release_test.go and
// cross_mode_parity_design_test.go for the template rationale). Sources:
//
//   - plugins/weft-local/internal/model/epic.go - canonical Epic struct
//     (10 fields), CreateEpic (6 fields), UpdateEpic (6 *T fields;
//     DueDate is **time.Time and ProjectID is immutable post-create).
//   - plugins/weft-local/model/epic.go - public proxy aliases for
//     Epic / CreateEpic / UpdateEpic.
//   - plugins/weft-local/plugin.yaml - bundle.tools[].name="epics".
//
// Epic has no generated lifecycle file: Status is plain string and the
// whitelist is enforced at the service layer.
//
// Each assertion lives in its own top-level
// TestCrossModeParity_Epic_* function so a single failure points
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
// Dimension 1: host Epic model bridge is absent
// =====================================================================

// TestCrossModeParity_Epic_HostModelAbsent asserts that host-side Epic
// model files and aliases stay deleted. internal/model/epic.go never
// existed as a standalone canonical file, but the path is still a
// defense-in-depth guard against a future host reintroduction. aliases.go
// must not re-export Epic symbols after the alias deletion.
func TestCrossModeParity_Epic_HostModelAbsent(t *testing.T) {
	t.Parallel()
	assertHostModelAbsentAndAliasGone(t, "Epic", "epic.go",
		[]string{"Epic", "CreateEpic", "UpdateEpic"})
}

// =====================================================================
// Dimension 2: public proxy at canonical import path
// =====================================================================

// TestCrossModeParity_Epic_PluginProxyExists asserts the public-import
// proxy file for Epic is present. Epic is re-exported through
// plugins/weft-local/model/epic.go alongside other SDLC entities.
func TestCrossModeParity_Epic_PluginProxyExists(t *testing.T) {
	t.Parallel()
	required := "../../plugins/weft-local/model/epic.go"
	if _, err := os.Stat(required); err != nil {
		if os.IsNotExist(err) {
			t.Errorf("public proxy file %q missing - callers can no longer reach Epic types without importing plugin internal/ code", required)
		} else {
			t.Fatalf("stat %q: %v", required, err)
		}
	}
}

// =====================================================================
// Dimension 3: canonical implementation in plugin internal/
// =====================================================================

// TestCrossModeParity_Epic_CanonicalImplExists asserts the canonical Epic
// implementation file is present under the plugin internal model package.
// The public proxy is a thin re-export over this file.
func TestCrossModeParity_Epic_CanonicalImplExists(t *testing.T) {
	t.Parallel()
	required := "../../plugins/weft-local/internal/model/epic.go"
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
// Dimension 5: plugin migration runner handles epic schema
// =====================================================================

// Relocated in R3: the per-vertical migration-runner backstop now lives in
// plugins/weft-local/embeddedstorage/cohabitation_migration_vertical_test.go
// next to the cohabitation runner it asserts.

// =====================================================================
// Dimension 6: bundle.tools["epics"] ownership per mode
// =====================================================================

var expectedEpicToolOwnerships = []expectedToolOwnership{
	{
		tool: "epics",
		perMode: map[string]string{
			// Precedence-only: cloud (SourceUser) outranks the embedded weft-local
			// and registers its bundle tool in every parity iteration (no mode gate).
			"basic": "example-cloud",
			"local": "example-cloud",
			"cloud": "example-cloud",
		},
	},
}

// TestCrossModeParity_Epic_BundleToolOwnership exercises the production
// registration flow for each mode and asserts the "epics" bundle tool is
// served by the documented owner.
func TestCrossModeParity_Epic_BundleToolOwnership(t *testing.T) {
	t.Parallel()
	assertBundleToolOwnershipContract(t, expectedEpicToolOwnerships, "epic")
}
