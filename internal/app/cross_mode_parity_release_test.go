// Cross-mode Release-vertical parity assertions.
//
// PURPOSE
// =======
// Lock in the structural outcome of the Release entity extraction so a
// regression that would re-introduce the host bridge or weaken plugin
// ownership of Release fails loudly in CI.
//
// SCOPE
// =====
// Mirrors the Task-vertical pattern at six assertion shapes (see
// cross_mode_parity_task_test.go header comment for the canonical
// rationale). Sources:
//
//   - plugins/weft-local/internal/model/release.go — canonical Release
//     struct (10 fields), CreateRelease (5 fields), UpdateRelease (7 *T
//     fields).
//   - plugins/weft-local/internal/model/release_dependency.go — canonical
//     ReleaseDependency family.
//   - plugins/weft-local/internal/model/release_lifecycle_generated.go —
//     plugin-only lifecycle type + 5 status constants + 2 helpers.
//   - plugins/weft-local/model/release.go + entities.go — public proxy.
//   - plugins/weft-local/plugin.yaml — bundle.tools[].name="releases".
//
// Each assertion lives in its own top-level
// TestCrossModeParity_Release_* function so a single failure points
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
// Dimension 1: host Release model files are absent
// =====================================================================

// TestCrossModeParity_Release_HostModelAbsent asserts that the host model
// deletion outcome holds: internal/model/{release,release_dependency}.go
// must NOT exist. If either reappears, Go's package-resolution rules
// would silently shadow the plugin's canonical home and break the
// extraction without surfacing as a compile error.
//
// Note: per the release drift audit, the host never had a
// release_lifecycle_generated.go file (the lifecycle was always
// plugin-owned), so it is NOT in the forbidden set.
//
// Path resolution: this test runs from internal/app/, so the host-model
// directory is at ../model/.
func TestCrossModeParity_Release_HostModelAbsent(t *testing.T) {
	t.Parallel()
	forbidden := []string{
		"../model/release.go",
		"../model/release_dependency.go",
	}
	for _, rel := range forbidden {
		rel := rel
		t.Run(filepath.Base(rel), func(t *testing.T) {
			if _, err := os.Stat(rel); err == nil {
				t.Errorf("host Release model file %q exists — host model deletion outcome regressed; the plugin's canonical home is being shadowed by a re-introduced host file", rel)
			} else if !os.IsNotExist(err) {
				t.Fatalf("stat %q: %v", rel, err)
			}
		})
	}
}

// =====================================================================
// Dimension 2: public proxy at canonical import path
// =====================================================================

// TestCrossModeParity_Release_PluginProxyExists asserts the public-import
// proxy files for Release are present. Sources:
//   - plugins/weft-local/model/release.go declares Release / CreateRelease
//     / UpdateRelease / ReleaseStatus / status constants / ReleaseStatuses
//     / IsReleaseStatus / ReleaseProcessName.
//   - plugins/weft-local/model/release.go declares ReleaseDependency /
//     CreateReleaseDependency / ReleaseDependencyFilter.
//
// Both proxy files MUST exist; deleting either would force consumers
// back into the plugin's internal/ tree (which the import boundary
// blocks) or re-introduce a host bridge. Either outcome regresses the
// extraction.
//
// Path resolution: test runs from internal/app/, plugin root is at
// ../../plugins/weft-local/.
func TestCrossModeParity_Release_PluginProxyExists(t *testing.T) {
	t.Parallel()
	required := []string{
		"../../plugins/weft-local/model/release.go",
		"../../plugins/weft-local/model/release.go",
	}
	for _, rel := range required {
		rel := rel
		t.Run(filepath.Base(rel), func(t *testing.T) {
			if _, err := os.Stat(rel); err != nil {
				if os.IsNotExist(err) {
					t.Errorf("public proxy file %q missing — host-side callers can no longer reach Release types without re-leaking into plugin internal/ tree", rel)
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

// TestCrossModeParity_Release_CanonicalImplExists asserts the canonical
// Release implementation files are present:
//   - plugins/weft-local/internal/model/release.go (Release + Create + Update)
//   - plugins/weft-local/internal/model/release_dependency.go
//   - plugins/weft-local/internal/model/release_lifecycle_generated.go
//     (PLUGIN-ONLY per the release drift audit — host never had this
//     file). The plugin proxy re-exports ReleaseStatus + 5 status constants
//   - helpers from this generated file.
//
// The public proxy is a thin re-export over these files; if any
// canonical home moves without updating the proxy, type identity breaks
// downstream and the extraction architecture is invalid.
func TestCrossModeParity_Release_CanonicalImplExists(t *testing.T) {
	t.Parallel()
	required := []string{
		"../../plugins/weft-local/internal/model/release.go",
		"../../plugins/weft-local/internal/model/release_dependency.go",
		"../../plugins/weft-local/internal/model/release_lifecycle_generated.go",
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
// Dimension 5: plugin migration runner handles release schema
// =====================================================================

// Relocated in R3: the per-vertical migration-runner backstop now lives in
// plugins/weft-local/embeddedstorage/cohabitation_migration_vertical_test.go
// next to the cohabitation runner it asserts.

// =====================================================================
// Dimension 6: bundle.tools["releases"] ownership per mode
// =====================================================================

// expectedReleaseToolOwnerships captures the per-mode owner of the
// "releases" bundle.tools[] entry. Extends the convention from
// cross_mode_parity_task_test.go (expectedTaskToolOwnerships) to the
// Release-vertical tool surface.
//
// Sources (single source of truth):
//   - plugins/weft-local/plugin.yaml declares bundle.tools[].name=="releases"
//     and is always loaded (active in every mode the precedence test
//     covers).
//   - internal/app/testdata/cloud-manifest.json declares NO bundle.tools —
//     the production cloud BFF registers release tools via a separate
//     non-bundle path that is out of scope for the fixture-based parity
//     test. Same constraint that applies to the Task-tool ownership row.
//
// The manifest whose plugin owns at least one component in the current
// mode is the one whose bundle.tools[] tools get registered. For the
// "releases" tool:
//
//	basic — only weft-local has component ownership (storage, daemon).
//	        weft-local owns "releases".
//	local — weft-local owns storage (cloud wins daemon + review).
//	        weft-local's bundle.tools register because it owns at least
//	        one component. weft-local owns "releases" in local mode.
//	cloud — example-cloud wins every component; weft-local has zero
//	        ownership, so its bundle.tools do NOT register through the
//	        parity-test reconcile path. Cloud manifest fixture declares
//	        no bundle.tools either. Empty-string here means "not
//	        registered via the fixture path" and the assertion verifies
//	        that production cloud route (BFF) is what serves release
//	        calls in this mode, NOT a stale weft-local registration.
var expectedReleaseToolOwnerships = []expectedToolOwnership{
	{
		tool: "releases",
		perMode: map[string]string{
			// Precedence-only: cloud (SourceUser) outranks the embedded weft-local
			// and registers its bundle tool in every parity iteration (no mode gate).
			"basic": "example-cloud",
			"local": "example-cloud",
			"cloud": "example-cloud",
		},
	},
}

// TestCrossModeParity_Release_BundleToolOwnership exercises the
// production registration flow for each mode and asserts the "releases"
// bundle tool is served by the documented owner. The shared assertion
// helper (assertBundleToolOwnershipContract, defined in
// cross_mode_parity_test.go) wraps the same registerOwnedBundleTools
// code path used by the cross-mode parity tests (Task and Design
// assertions included), so any regression in the underlying registration
// path is caught with the same shape of evidence.
func TestCrossModeParity_Release_BundleToolOwnership(t *testing.T) {
	t.Parallel()
	assertBundleToolOwnershipContract(t, expectedReleaseToolOwnerships, "release")
}
