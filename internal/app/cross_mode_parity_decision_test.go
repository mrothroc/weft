// Cross-mode Decision-vertical parity assertions.
//
// PURPOSE
// =======
// Lock in the structural outcome of the Decision entity extraction so
// a regression that would re-introduce the host bridge or weaken plugin
// ownership of any of the 9 Decision/Knowledge bridge types fails loudly
// in CI.
//
// SCOPE
// =====
// Mirrors the Journey / Project pattern at six assertion
// shapes (see cross_mode_parity_journey_test.go and
// cross_mode_parity_project_test.go for the template rationale). Sources:
//
//   - plugins/weft-local/internal/model/knowledge.go - canonical impl
//     home for ALL 9 bridge struct types + 4 const blocks + 6 Valid*
//     / All* helpers. No standalone host knowledge.go ever existed;
//     the host surface was alias-only in internal/model/aliases.go:167-210,
//     all of which were later removed.
//   - plugins/weft-local/model/knowledge.go - public proxy aliases for
//     all 9 bridge types + the const blocks + the helper vars.
//   - plugins/weft-local/plugin.yaml - bundle.tools[].name=="decisions"
//     AND bundle.tools[].name=="knowledge" (Decision is the FIRST
//     entity with TWO bundle tools).
//   - plugins/weft-local/internal/storage/sqlite/schema.go:326,346 -
//     plugin-owned "decisions" + "knowledge_relationships" tables.
//
// Decision has no Update* counterpart (no UpdateDecision struct) and no
// lifecycle-status enum: Status is plain string and the whitelist is
// enforced by both the SQLite CHECK constraint at schema.go:331-332 and
// the ValidDecisionStatus helper. None of the 9 struct types contain
// pointer fields, which gives Decision a structural fingerprint distinct
// from Release/Design (ReviewedAt *time.Time), Journey/Epic/Project
// (Update* pointer fields), and Task (no pointer fields, but with a
// matching Update* type).
//
// Each assertion lives in its own top-level
// TestCrossModeParity_Decision_* function so a single failure points
// directly at the regressed invariant. Per earlier lessons from the
// Journey/Project patterns, the 9-struct identity sweep now lives in
// plugins/weft-local/model with the public-proxy type-identity dimensions.
//
// CI WIRING
// =========
// The Makefile target `make parity-suite` already selects
// ^TestCrossModeParity_ so this file's tests are picked up without any
// Makefile change.

package app

import (
	"os"
	"regexp"
	"testing"
)

// =====================================================================
// Dimension 1: host Decision model bridge is absent
// =====================================================================

// TestCrossModeParity_Decision_HostModelAbsent asserts that host-side
// Decision model files and aliases stay deleted. The host never had a
// standalone internal/model/decision.go; the canonical knowledge model
// file at internal/model/knowledge.go was deleted in an earlier change
// and the 30-entry alias block in internal/model/aliases.go:167-210 was
// subsequently removed. The path-stat half is a
// defense-in-depth guard against a future host reintroduction; the
// aliases.go grep half locks in the deletion outcome across all
// 9 bridge types AND the 17 const + 6 var helper re-exports.
//
// A later change expanded the symbol sweep beyond
// the 9 struct types to also cover the 17 enum-constants and 6 helper
// vars in the Decision/Knowledge surface. assertHostModelAbsentAndAliasGone
// already matches `type|const|var <symbol>` in aliases.go so adding the
// non-type symbols here exercises the same regex against the const +
// var shapes a future regression would use to re-introduce them. The
// canonical-presence half lives in TestCrossModeParity_Decision_CanonicalConstsAndHelpers
// below.
func TestCrossModeParity_Decision_HostModelAbsent(t *testing.T) {
	t.Parallel()
	assertHostModelAbsentAndAliasGone(t, "Decision", "knowledge.go",
		[]string{
			// 9 struct types (drift audit §3-4).
			"Decision",
			"CreateDecision",
			"KnowledgeRelationship",
			"CreateRelationship",
			"SearchResult",
			"SearchItem",
			"ContextResult",
			"ContextItem",
			"HistoryEntry",

			// 5 RelationType* enum constants.
			"RelationTypeSupersedes",
			"RelationTypeConflictsWith",
			"RelationTypeInfluences",
			"RelationTypeParentChild",
			"RelationTypeRelated",

			// 5 DecisionType* enum constants.
			"DecisionTypeArchitectural",
			"DecisionTypeFeature",
			"DecisionTypeTechnical",
			"DecisionTypeProcess",
			"DecisionTypeStrategic",

			// 2 DecidedBy* enum constants.
			"DecidedByHuman",
			"DecidedByAgent",

			// 5 DecisionStatus* enum constants.
			"DecisionStatusProposed",
			"DecisionStatusApproved",
			"DecisionStatusImplemented",
			"DecisionStatusRejected",
			"DecisionStatusSuperseded",

			// 6 helper vars (Valid* predicates + All* enumerators).
			// Decision types come from the plugin's recording policy, so no
			// type enumerator exists to list here.
			"ValidDecidedBy",
			"ValidDecisionType",
			"ValidDecisionStatus",
			"ValidRelationType",
			"AllDecisionStatuses",
			"AllRelationTypes",
		})
}

// =====================================================================
// Dimension 2: public proxy at canonical import path
// =====================================================================

// TestCrossModeParity_Decision_PluginProxyExists asserts the public-import
// proxy file for Decision/Knowledge bridge types is present AND
// re-exports every one of the 9 bridge type aliases. Decision is
// re-exported through plugins/weft-local/model/knowledge.go alongside
// other SDLC entities; the per-type subtests below guard against a
// regression that deletes ANY alias line without also deleting the
// corresponding canonical struct (which would silently break consumer
// imports).
//
// Per the drift audit, all 9 type aliases live in entities.go
// lines 112-122; the const + var helper re-exports below (DecisionType*,
// DecisionStatus*, RelationType*, ValidDecidedBy, etc.)
// are NOT re-checked here because they are not types — the alias-deletion
// scan in Dimension 1 already covers them by symbol name when their
// `const` / `var` shape lands in aliases.go (which was confirmed
// empty of Decision symbols after the extraction).
func TestCrossModeParity_Decision_PluginProxyExists(t *testing.T) {
	t.Parallel()
	required := "../../plugins/weft-local/model/knowledge.go"
	info, err := os.Stat(required)
	if err != nil {
		if os.IsNotExist(err) {
			t.Fatalf("public proxy file %q missing - callers can no longer reach Decision/Knowledge types without importing plugin internal/ code", required)
		}
		t.Fatalf("stat %q: %v", required, err)
	}
	if info.IsDir() {
		t.Fatalf("public proxy %q is a directory - proxy file shape regression", required)
	}

	content, err := os.ReadFile(required)
	if err != nil {
		t.Fatalf("read %q: %v", required, err)
	}

	// The 9 bridge type aliases. The regex matches both the verbose form
	// (`type X = pkg.X`) and any future short form a refactor might
	// introduce (`type X=pkg.X`). Anchored to `type` keyword to avoid
	// matching const/var lines that share a symbol name.
	aliases := []string{
		"Decision",
		"CreateDecision",
		"KnowledgeRelationship",
		"CreateRelationship",
		"SearchResult",
		"SearchItem",
		"ContextResult",
		"ContextItem",
		"HistoryEntry",
	}
	for _, symbol := range aliases {
		symbol := symbol
		t.Run(symbol, func(t *testing.T) {
			re := regexp.MustCompile(`(?m)^\s*type\s+` + regexp.QuoteMeta(symbol) + `\s*=\s*internalmodel\.` + regexp.QuoteMeta(symbol) + `\b`)
			if !re.Match(content) {
				t.Errorf("public proxy %q missing `type %s = internalmodel.%s` re-export - host-side callers would lose the alias bridge to the canonical plugin type", required, symbol, symbol)
			}
		})
	}
}

// =====================================================================
// Dimension 3: canonical implementation in plugin internal/
// =====================================================================

// TestCrossModeParity_Decision_CanonicalImplExists asserts the canonical
// Decision/Knowledge implementation file is present under the plugin
// internal model package. The public proxy is a thin re-export over
// this file; all 9 struct types + the const blocks + the helper
// functions live here. If this file moves
// without updating the proxy, type identity breaks downstream and the
// extraction architecture is invalid.
func TestCrossModeParity_Decision_CanonicalImplExists(t *testing.T) {
	t.Parallel()
	required := "../../plugins/weft-local/internal/model/knowledge.go"
	if _, err := os.Stat(required); err != nil {
		if os.IsNotExist(err) {
			t.Errorf("canonical impl file %q missing - proxy re-exports point at a non-existent home; package would fail to build", required)
		} else {
			t.Fatalf("stat %q: %v", required, err)
		}
	}
}

// Dimension 4 moved to plugins/weft-local/model/cross_mode_parity_typeidentity_test.go.

// =====================================================================
// Dimension 5: plugin migration runner handles decision schema
// =====================================================================

// Relocated in R3: the per-vertical migration-runner backstop now lives in
// plugins/weft-local/embeddedstorage/cohabitation_migration_vertical_test.go
// next to the cohabitation runner it asserts.

// =====================================================================
// Dimension 6: bundle.tools[{"decisions","knowledge"}] ownership per mode
// =====================================================================

// expectedDecisionToolOwnerships captures the per-mode owner of BOTH
// the "decisions" AND "knowledge" bundle.tools[] entries. Decision is
// the first entity to register TWO bundle tools - the
// assertBundleToolOwnershipContract helper already iterates per row,
// so adding the second entry here exercises both registrations in the
// same shape as the existing single-entry verticals (Project / Design /
// Journey / Epic).
//
// Sources (single source of truth):
//   - plugins/weft-local/plugin.yaml declares bundle.tools[].name=="decisions"
//     at line 105 AND bundle.tools[].name=="knowledge" at line 114; both
//     are always loaded (active in every mode the precedence test
//     covers).
//   - internal/app/testdata/cloud-manifest.json declares the "decisions" and
//     "knowledge" bundle tools with activate_when.mode=[cloud]; example-cloud
//     owns them in cloud mode. Same precedence-only constraint that applies to
//     Project / Design / Journey / Epic / Task / Release ownership rows.
var expectedDecisionToolOwnerships = []expectedToolOwnership{
	{
		tool: "decisions",
		perMode: map[string]string{
			// Precedence-only: cloud (SourceUser) outranks the embedded weft-local
			// and registers its bundle tool in every parity iteration (no mode gate).
			"basic": "example-cloud",
			"local": "example-cloud",
			"cloud": "example-cloud",
		},
	},
	{
		tool: "knowledge",
		perMode: map[string]string{
			// Precedence-only: cloud (SourceUser) outranks the embedded weft-local
			// and registers its bundle tool in every parity iteration (no mode gate).
			"basic": "example-cloud",
			"local": "example-cloud",
			"cloud": "example-cloud",
		},
	},
}

// TestCrossModeParity_Decision_BundleToolOwnership exercises the
// production registration flow for each mode and asserts BOTH the
// "decisions" and "knowledge" bundle tools are served by the
// documented owner. The shared assertion helper
// (assertBundleToolOwnershipContract, defined in
// cross_mode_parity_test.go) wraps the same registerOwnedBundleTools
// code path used by the existing cross-mode parity tests, so any
// regression in the underlying registration path is caught with the
// same shape of evidence.
func TestCrossModeParity_Decision_BundleToolOwnership(t *testing.T) {
	t.Parallel()
	assertBundleToolOwnershipContract(t, expectedDecisionToolOwnerships, "decision")
}

// Dimension 7 moved to plugins/weft-local/model/cross_mode_parity_typeidentity_test.go.
