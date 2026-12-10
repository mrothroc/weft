// Cross-mode Journey-vertical parity assertions.
//
// PURPOSE
// =======
// Lock in the structural outcome of the Journey entity extraction so
// a regression that would re-introduce the host bridge or weaken plugin
// ownership of Journey fails loudly in CI.
//
// SCOPE
// =====
// Mirrors the Release / Design parity pattern at six assertion shapes
// (see cross_mode_parity_release_test.go and
// cross_mode_parity_design_test.go for the template rationale). Sources:
//
//   - plugins/weft-local/internal/model/journey.go - canonical Journey
//     struct (9 fields), CreateJourney (5 fields), UpdateJourney (6 *T
//     fields; DueDate is **time.Time).
//   - plugins/weft-local/model/journey.go - public proxy aliases for
//     Journey / CreateJourney / UpdateJourney.
//   - plugins/weft-local/plugin.yaml - bundle.tools[].name="journeys".
//
// Journey has no generated lifecycle file: Status is plain string and the
// whitelist is enforced at the service layer.
//
// Each assertion lives in its own top-level
// TestCrossModeParity_Journey_* function so a single failure points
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
// Dimension 1: host Journey model bridge is absent
// =====================================================================

// TestCrossModeParity_Journey_HostModelAbsent asserts that host-side
// Journey model files and aliases stay deleted. internal/model/journey.go
// never existed as a standalone canonical file, but the path is still a
// defense-in-depth guard against a future host reintroduction. aliases.go
// must not re-export Journey symbols after the alias deletion.
func TestCrossModeParity_Journey_HostModelAbsent(t *testing.T) {
	t.Parallel()
	assertHostModelAbsentAndAliasGone(t, "Journey", "journey.go",
		[]string{"Journey", "CreateJourney", "UpdateJourney"})
}

// =====================================================================
// Dimension 2: public proxy at canonical import path
// =====================================================================

// TestCrossModeParity_Journey_PluginProxyExists asserts the public-import
// proxy file for Journey is present. Journey is re-exported through
// plugins/weft-local/model/journey.go alongside other SDLC entities.
func TestCrossModeParity_Journey_PluginProxyExists(t *testing.T) {
	t.Parallel()
	required := "../../plugins/weft-local/model/journey.go"
	if _, err := os.Stat(required); err != nil {
		if os.IsNotExist(err) {
			t.Errorf("public proxy file %q missing - callers can no longer reach Journey types without importing plugin internal/ code", required)
		} else {
			t.Fatalf("stat %q: %v", required, err)
		}
	}
}

// =====================================================================
// Dimension 3: canonical implementation in plugin internal/
// =====================================================================

// TestCrossModeParity_Journey_CanonicalImplExists asserts the canonical
// Journey implementation file is present under the plugin internal model
// package. The public proxy is a thin re-export over this file.
func TestCrossModeParity_Journey_CanonicalImplExists(t *testing.T) {
	t.Parallel()
	required := "../../plugins/weft-local/internal/model/journey.go"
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
// Dimension 5: plugin migration runner handles journey schema
// =====================================================================

// Relocated in R3: the per-vertical migration-runner backstop now lives in
// plugins/weft-local/embeddedstorage/cohabitation_migration_vertical_test.go
// next to the cohabitation runner it asserts.

// =====================================================================
// Dimension 6: bundle.tools["journeys"] ownership per mode
// =====================================================================

var expectedJourneyToolOwnerships = []expectedToolOwnership{
	{
		tool: "journeys",
		perMode: map[string]string{
			// Precedence-only: cloud (SourceUser) outranks the embedded weft-local
			// and registers its bundle tool in every parity iteration (no mode gate).
			"basic": "example-cloud",
			"local": "example-cloud",
			"cloud": "example-cloud",
		},
	},
}

// TestCrossModeParity_Journey_BundleToolOwnership exercises the
// production registration flow for each mode and asserts the "journeys"
// bundle tool is served by the documented owner.
func TestCrossModeParity_Journey_BundleToolOwnership(t *testing.T) {
	t.Parallel()
	assertBundleToolOwnershipContract(t, expectedJourneyToolOwnerships, "journey")
}
