// Cross-mode Task-vertical parity assertions for the Task entity extraction.
//
// PURPOSE
// =======
// Lock in the structural outcome of the Task entity extraction so a
// regression that would re-introduce the host bridge or weaken plugin
// ownership of Task fails loudly in CI.
//
// SCOPE
// =====
// Six structural assertions build on top of the cross-mode
// parity suite. Each assertion has its own top-level TestCrossModeParity_Task_*
// function so a single failure points directly at the regressed invariant:
//
//   - TestCrossModeParity_Task_HostModelAbsent
//     The host's internal/model/{task,task_dependency,task_lifecycle_generated}.go
//     files do NOT exist. This is the expected deletion outcome — any new
//     host-task model file would silently shadow the plugin's canonical
//     home through Go's package-resolution rules and break the extraction.
//
//   - TestCrossModeParity_Task_PluginProxyExists
//     The public-import proxy at plugins/weft-local/model/{task,task_dependency}.go
//     IS present. This is the canonical public import path host-side
//     callers reach through; deleting it would force consumers back into
//     the plugin's internal/ tree, re-leaking the bridge.
//
//   - TestCrossModeParity_Task_CanonicalImplExists
//     The canonical implementation at
//     plugins/weft-local/internal/model/{task,task_dependency,task_lifecycle_generated}.go
//     IS present. The proxy is a thin re-export over these files; if the
//     canonical home moves without updating the proxy, type identity
//     breaks downstream and the extraction architecture is invalid.
//
//   - TestCrossModeParity_Task_TypeIdentityPreserved
//     The public-proxy Task type and the canonical-internal Task type
//     share Go runtime identity via the alias chain. Field shape, field
//     types, and field count must match exactly so the proxy is a pure
//     re-export. A reflect-based check catches accidental divergence
//     (e.g. someone redeclaring Task as a wrapper struct in the proxy).
//
//   - TestCrossModeParity_Task_PluginMigrationRunnerInvoked
//     Opening an embedded SQLite store via plugins/weft-local/embeddedstorage
//     actually runs the plugin cohabitation runner. Verified by a
//     side-effect check: the per-plugin ledger table
//     (_weft_plugin_weft_local_migrations) exists with non-zero recorded
//     steps. Skipping the runner would silently break the cohabitation
//     contract that task-domain invariants are checked before any
//     task-shaped traffic flows.
//
//   - TestCrossModeParity_Task_BundleToolOwnership
//     The "tasks" bundle.tools[] entry is owned by weft-local in basic
//     and local modes, and by example-cloud in cloud mode. This is the
//     runtime ownership contract — extends the
//     expectedComponentOwnerships convention to a Task-vertical surface
//     that lives in bundle.tools[] (not at the reconcile-component
//     level). Locked here so a future manifest edit cannot silently
//     change who serves task tool calls per mode.
//
// DEFERRED ASSERTIONS
// ===================
// An earlier change deferred deletion of the host Task service in favor of a
// verified deferral. Several tighter assertions belong here once subsequent
// Release+Design verticals close the gap:
//
//   - "Task service lives in plugin only" — host internal/service/tasks*.go
//     still active per a prior verified deferral.
//   - "Host has no SDLC Task storage files" — an earlier pass deleted most,
//     but the host SQLite store path (internal/storage/sqlite/) still backs
//     production until a subsequent extraction lifts it.
//
// Both have inline follow-up markers so whoever extends the suite finds
// them in the same file.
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
// Dimension 1: host Task model files are absent
// =====================================================================

// TestCrossModeParity_Task_HostModelAbsent asserts that the expected
// deletion outcome holds: internal/model/{task,task_dependency,task_lifecycle_generated}.go
// must NOT exist. If any of them reappears, Go's package-resolution rules
// would silently shadow the plugin's canonical home and break the
// extraction without surfacing as a compile error.
//
// Path resolution: this test runs from internal/app/, so the host-model
// directory is at ../model/.
func TestCrossModeParity_Task_HostModelAbsent(t *testing.T) {
	t.Parallel()
	forbidden := []string{
		"../model/task.go",
		"../model/task_dependency.go",
		"../model/task_lifecycle_generated.go",
	}
	for _, rel := range forbidden {
		rel := rel
		t.Run(filepath.Base(rel), func(t *testing.T) {
			if _, err := os.Stat(rel); err == nil {
				t.Errorf("host Task model file %q exists — deletion outcome regressed; the plugin's canonical home is being shadowed by a re-introduced host file", rel)
			} else if !os.IsNotExist(err) {
				t.Fatalf("stat %q: %v", rel, err)
			}
		})
	}
}

// =====================================================================
// Dimension 2: public proxy at canonical import path
// =====================================================================

// TestCrossModeParity_Task_PluginProxyExists asserts the public-import
// proxy at plugins/weft-local/model/{task,task_dependency}.go IS present.
// This is the canonical public import path that non-plugin callers reach
// the Task types through; deleting it would force consumers back into
// the plugin's internal/ tree (which the import boundary blocks) or
// re-introduce a host bridge. Either outcome regresses the extraction.
//
// Path resolution: test runs from internal/app/, plugin root is at
// ../../plugins/weft-local/.
func TestCrossModeParity_Task_PluginProxyExists(t *testing.T) {
	t.Parallel()
	required := []string{
		"../../plugins/weft-local/model/task.go",
		"../../plugins/weft-local/model/task_dependency.go",
	}
	for _, rel := range required {
		rel := rel
		t.Run(filepath.Base(rel), func(t *testing.T) {
			if _, err := os.Stat(rel); err != nil {
				if os.IsNotExist(err) {
					t.Errorf("public proxy file %q missing — host-side callers can no longer reach Task types without re-leaking into plugin internal/ tree", rel)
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

// TestCrossModeParity_Task_CanonicalImplExists asserts the canonical
// implementation at plugins/weft-local/internal/model/{task,task_dependency,task_lifecycle_generated}.go
// IS present. The public proxy is a thin re-export over these files; if
// the canonical home moves without updating the proxy, type identity
// breaks downstream and the extraction architecture is invalid.
func TestCrossModeParity_Task_CanonicalImplExists(t *testing.T) {
	t.Parallel()
	required := []string{
		"../../plugins/weft-local/internal/model/task.go",
		"../../plugins/weft-local/internal/model/task_dependency.go",
		"../../plugins/weft-local/internal/model/task_lifecycle_generated.go",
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
// Dimension 5: plugin migration runner registered + invoked
// =====================================================================

// Relocated in R3: the per-vertical migration-runner backstop now lives in
// plugins/weft-local/embeddedstorage/cohabitation_migration_vertical_test.go
// next to the cohabitation runner it asserts.

// =====================================================================
// Dimension 6: bundle.tools["tasks"] ownership per mode
// =====================================================================

// expectedTaskToolOwnership captures the per-mode owner of the "tasks"
// bundle.tools[] entry. This extends the
// expectedComponentOwnerships table convention (which covers reconcile
// components like storage/resources/review/daemon) to a Task-vertical
// surface that lives in bundle.tools[].
//
// Sources (single source of truth):
//   - plugins/weft-local/plugin.yaml declares bundle.tools[].name=="tasks"
//     and is always loaded (active in every mode the precedence test
//     covers).
//   - internal/app/testdata/cloud-manifest.json is the cloud
//     fixture. It declares NO bundle.tools — the production cloud BFF
//     registers task tools via a separate non-bundle path that is out
//     of scope for the fixture-based parity test. See the TODO below.
//
// The ownership rule (precedence-only contract): a bundle tool registers under
// registerOwnedBundleTools / app_bundles.go when its owning plugin owns at
// least one reconcile component. Deployment mode no longer gates anything —
// neither component eligibility nor bundle-tool registration.
//
// In this fixture pair the cloud plugin (SourceUser) outranks the embedded
// weft-local for every component both declare, so cloud owns the components and
// weft-local owns ZERO. weft-local's bundle.tools therefore never register
// (it owns nothing). The cloud manifest fixture's "tasks" bundle tool now
// registers in every parity iteration (the activate_when.mode gate is gone), so
// "tasks" is owned by example-cloud uniformly.
type expectedToolOwnership struct {
	tool    string
	perMode map[string]string
}

var expectedTaskToolOwnerships = []expectedToolOwnership{
	{
		tool: "tasks",
		perMode: map[string]string{
			// Cloud owns the components and registers its "tasks" bundle tool
			// in every parity iteration (precedence-only; no mode gate).
			"basic": "example-cloud",
			"local": "example-cloud",
			"cloud": "example-cloud",
		},
	},
}

// TestCrossModeParity_Task_BundleToolOwnership exercises the production
// registration flow for each mode and asserts the "tasks" bundle tool is
// served by the documented owner. Uses the same registerOwnedBundleTools
// helper that the TestCrossModeParity_ToolCatalogRefresh test uses,
// so any regression in the underlying registration path is caught with
// the same shape of evidence.
func TestCrossModeParity_Task_BundleToolOwnership(t *testing.T) {
	t.Parallel()
	// Per-vertical owner table (expectedTaskToolOwnerships) + the shared
	// assertion helper (assertBundleToolOwnershipContract, defined in
	// cross_mode_parity_test.go). An earlier refactor extracted the
	// shared body so dupl-lint stays clean as additional verticals are
	// added; the per-vertical table is what makes a single failing test
	// point directly at the regressed vertical.
	assertBundleToolOwnershipContract(t, expectedTaskToolOwnerships, "task")
}

// EXTENSION POINT (informational, no code):
// when adding Release/Design-vertical assertions, reach
// for parityManagerWithFixture + reconcileForParity (already in
// cross_mode_parity_test.go) rather than introducing a new helper.
// Both are package-private and re-usable across parity files.
