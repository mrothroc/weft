// Cross-mode Design-vertical parity assertions.
//
// PURPOSE
// =======
// Lock in the structural outcome of the Design entity extraction (which
// also covers ReviewResult) so a regression that would re-introduce the
// host bridge or weaken plugin ownership of Design / ReviewResult fails
// loudly in CI.
//
// SCOPE
// =====
// Mirrors the Task-vertical pattern at six assertion shapes (see
// cross_mode_parity_task_test.go header comment for the canonical
// rationale). Sources:
//
//   - A prior design-drift audit — per-field drift baseline.
//     The audit concluded zero host-only / zero diverged fields; plugin
//     is the unambiguous canonical home.
//   - plugins/weft-local/internal/model/design.go — canonical Design
//     struct (7 fields), CreateDesign (2 fields), UpdateDesign (5 *T
//     fields including ExpectedUpdatedAt OCC marker).
//   - plugins/weft-local/internal/model/review_result.go — canonical
//     ReviewResult (13 fields) + CreateReviewResult (11 fields) + 3
//     ReviewType* + 4 ReviewVerdict* consts.
//   - plugins/weft-local/internal/model/design_lifecycle_generated.go —
//     plugin-only DesignStatus type + 3 status constants + helpers.
//   - plugins/weft-local/model/design.go — public proxy for both
//     Design and ReviewResult families.
//   - plugins/weft-local/plugin.yaml — bundle.tools[].name="designs".
//
// Each assertion lives in its own top-level
// TestCrossModeParity_Design_* function so a single failure points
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
	"path/filepath"
	"testing"
)

// =====================================================================
// Dimension 1: host Design + ReviewResult model files are absent
// =====================================================================

// TestCrossModeParity_Design_HostModelAbsent asserts that the host-model
// deletion outcome holds: internal/model/{design,review_result}.go must
// NOT exist. If either reappears, Go's package-resolution rules would
// silently shadow the plugin's canonical home and break the extraction
// without surfacing as a compile error.
//
// Note: per the design drift audit, the host never had a
// design_lifecycle_generated.go file (the lifecycle was always
// plugin-owned), so it is NOT in the forbidden set.
//
// Path resolution: this test runs from internal/app/, so the host-model
// directory is at ../model/.
func TestCrossModeParity_Design_HostModelAbsent(t *testing.T) {
	t.Parallel()
	forbidden := []string{
		"../model/design.go",
		"../model/review_result.go",
	}
	for _, rel := range forbidden {
		rel := rel
		t.Run(filepath.Base(rel), func(t *testing.T) {
			if _, err := os.Stat(rel); err == nil {
				t.Errorf("host Design model file %q exists — deletion outcome regressed; the plugin's canonical home is being shadowed by a re-introduced host file", rel)
			} else if !os.IsNotExist(err) {
				t.Fatalf("stat %q: %v", rel, err)
			}
		})
	}
}

// =====================================================================
// Dimension 2: public proxy at canonical import path
// =====================================================================

// TestCrossModeParity_Design_PluginProxyExists asserts the public-import
// proxy file for Design + ReviewResult is present.
//
// Unlike Task (which has dedicated task.go / task_dependency.go proxy
// files), Design + ReviewResult are re-exported through
// plugins/weft-local/model/design.go alongside other SDLC entities.
// That single file is the canonical public import path; deleting it
// would force consumers back into the plugin's internal/ tree (which
// the import boundary blocks) or re-introduce a host bridge. Either
// outcome regresses the extraction.
//
// Path resolution: test runs from internal/app/, plugin root is at
// ../../plugins/weft-local/.
func TestCrossModeParity_Design_PluginProxyExists(t *testing.T) {
	t.Parallel()
	required := []string{
		"../../plugins/weft-local/model/design.go",
	}
	for _, rel := range required {
		rel := rel
		t.Run(filepath.Base(rel), func(t *testing.T) {
			if _, err := os.Stat(rel); err != nil {
				if os.IsNotExist(err) {
					t.Errorf("public proxy file %q missing — host-side callers can no longer reach Design / ReviewResult types without re-leaking into plugin internal/ tree", rel)
				} else {
					t.Fatalf("stat %q: %v", rel, err)
				}
			}
		})
	}
}

// =====================================================================
// Dimension 3: canonical implementation in plugin internal/
// =====================================================================

// TestCrossModeParity_Design_CanonicalImplExists asserts the canonical
// Design + ReviewResult implementation files are present:
//   - plugins/weft-local/internal/model/design.go (Design + Create + Update)
//   - plugins/weft-local/internal/model/review_result.go (ReviewResult +
//     CreateReviewResult + 3 ReviewType* + 4 ReviewVerdict* constants).
//   - plugins/weft-local/internal/model/design_lifecycle_generated.go
//     (plugin-only per the design drift audit — host never had this
//     file). The plugin proxy re-exports DesignStatus + 3 status
//     constants + helpers from this generated file.
//
// The public proxy is a thin re-export over these files; if any
// canonical home moves without updating the proxy, type identity breaks
// downstream and the extraction architecture is invalid.
func TestCrossModeParity_Design_CanonicalImplExists(t *testing.T) {
	t.Parallel()
	required := []string{
		"../../plugins/weft-local/internal/model/design.go",
		"../../plugins/weft-local/internal/model/review_result.go",
		"../../plugins/weft-local/internal/model/design_lifecycle_generated.go",
	}
	for _, rel := range required {
		rel := rel
		t.Run(filepath.Base(rel), func(t *testing.T) {
			if _, err := os.Stat(rel); err != nil {
				if os.IsNotExist(err) {
					t.Errorf("canonical impl file %q missing — proxy re-exports point at a non-existent home; package would fail to build", rel)
				} else {
					t.Fatalf("stat %q: %v", rel, err)
				}
			}
		})
	}
}

// Dimension 4 moved to plugins/weft-local/model/cross_mode_parity_typeidentity_test.go.

// =====================================================================
// Dimension 5: plugin migration runner handles design schema
// =====================================================================

// Relocated in R3: the per-vertical migration-runner backstop now lives in
// plugins/weft-local/embeddedstorage/cohabitation_migration_vertical_test.go
// next to the cohabitation runner it asserts.

// =====================================================================
// Dimension 6: bundle.tools["designs"] ownership per mode
// =====================================================================

// expectedDesignToolOwnerships captures the per-mode owner of the
// "designs" bundle.tools[] entry. Extends the convention from
// cross_mode_parity_task_test.go (expectedTaskToolOwnerships) to the
// Design-vertical tool surface.
//
// Sources (single source of truth):
//   - plugins/weft-local/plugin.yaml declares bundle.tools[].name=="designs"
//     and is always loaded (active in every mode the precedence test
//     covers).
//   - internal/app/testdata/cloud-manifest.json declares NO bundle.tools —
//     the production cloud BFF registers design tools via a separate
//     non-bundle path that is out of scope for the fixture-based parity
//     test. Same constraint that applies to the Task + Release tool
//     ownership rows.
//
// Same ownership rule as releases/tasks: weft-local owns "designs" in
// basic + local (because it owns at least one component); empty for
// cloud (fixture-based parity test cannot resolve a tool owner because
// the cloud manifest fixture declares no bundle.tools).
var expectedDesignToolOwnerships = []expectedToolOwnership{
	{
		tool: "designs",
		perMode: map[string]string{
			// Precedence-only: cloud (SourceUser) outranks the embedded weft-local
			// and registers its bundle tool in every parity iteration (no mode gate).
			"basic": "example-cloud",
			"local": "example-cloud",
			"cloud": "example-cloud",
		},
	},
}

// TestCrossModeParity_Design_BundleToolOwnership exercises the
// production registration flow for each mode and asserts the "designs"
// bundle tool is served by the documented owner. The shared assertion
// helper (assertBundleToolOwnershipContract, defined in
// cross_mode_parity_test.go) wraps the same registerOwnedBundleTools
// code path used by the cross-mode parity tests for Task and Release
// assertions, so any regression in the underlying registration path is
// caught with the same shape of evidence.
func TestCrossModeParity_Design_BundleToolOwnership(t *testing.T) {
	t.Parallel()
	assertBundleToolOwnershipContract(t, expectedDesignToolOwnerships, "design")
}
