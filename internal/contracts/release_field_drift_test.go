package contracts

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// acceptedReleaseFieldDrift documents intentional differences between the
// Release entity's four surfaces. Every entry must be exercised by the drift
// test; stale allowances fail the lint so we never accumulate phantom
// exceptions.
//
// Re-uses the check identifiers (checkModelNotInMCP, checkMCPNotInModel,
// checkSQLiteNotInModel, checkModelNotInSQLite, checkGateInputNotInModel)
// declared in task_field_drift_test.go so the two lints stay in lock-step.
var acceptedReleaseFieldDrift = []driftAllowance{
	// Model fields that the MCP releases tool does not accept as input.
	// These are storage-managed timestamps and lifecycle metadata: clients
	// observe them on read but cannot set them directly.
	{Check: checkModelNotInMCP, Field: "id", Reason: "surfaced in the releases schema under the entity-qualified canonical name release_id (with `id` accepted as a CLI alias via x-weft-cli-aliases) per the id-flag naming convention"},
	{Check: checkModelNotInMCP, Field: "created_at", Reason: "storage-managed output field, not an MCP input"},
	{Check: checkModelNotInMCP, Field: "updated_at", Reason: "storage-managed output field, not an MCP input"},
	{Check: checkModelNotInMCP, Field: "reviewed_at", Reason: "lifecycle timestamp managed by the release review handler, not an MCP input"},
	{Check: checkModelNotInMCP, Field: "source_sha", Reason: "source_sha is snapshotted onto the release row by ReviewResultService.CacheResult, not an MCP input (clients observe it on read but cannot set it directly)"},

	// MCP releases tool inputs that are not Release entity fields. They are
	// either dispatcher arguments, pagination/filter knobs, dependency-
	// management foreign keys, or review-session control arguments.
	{Check: checkMCPNotInModel, Field: "action", Reason: "MCP dispatcher argument"},
	{Check: checkMCPNotInModel, Field: "all_projects", Reason: "list scope override (plugin-owned), not a Release field"},
	{Check: checkMCPNotInModel, Field: "async", Reason: "review-control argument: opt into async background review"},
	{Check: checkMCPNotInModel, Field: "clear_fields", Reason: "update operation input naming the free-text fields to clear explicitly (a blank value is refused); the clear is logged by the storage plugin, not persisted under this name on the Release"},
	{Check: checkMCPNotInModel, Field: "concurrency", Reason: "review_train control argument: bounded parallelism for the train review; not a Release field"},
	{Check: checkMCPNotInModel, Field: "cursor", Reason: "pagination argument for review status streaming"},
	{Check: checkMCPNotInModel, Field: "dependency_id", Reason: "dependency-management argument on the releases tool"},
	{Check: checkMCPNotInModel, Field: "depends_on_release_id", Reason: "dependency-management argument on the releases tool"},
	{Check: checkMCPNotInModel, Field: "direction", Reason: "dependency-listing argument on the releases tool"},
	{Check: checkMCPNotInModel, Field: "include", Reason: "health response narrowing argument, not a Release field"},
	{Check: checkMCPNotInModel, Field: "all_statuses", Reason: "list filter toggle, not a Release field"},
	{Check: checkMCPNotInModel, Field: "label", Reason: "single-label list filter (exact-match), not a Release field"},
	{Check: checkMCPNotInModel, Field: "limit", Reason: "pagination argument"},
	{Check: checkMCPNotInModel, Field: "max_tasks", Reason: "size limit for a suggested roster"},
	{Check: checkMCPNotInModel, Field: "offset", Reason: "pagination argument"},
	{Check: checkMCPNotInModel, Field: "release_id", Reason: "canonical entity-qualified id flag for the release's own id (model field `id`, get/update/delete/archive/review) AND the related-resource foreign key for dependency/health operations; the id-flag convention renames the bare `id` property to release_id and accepts `id` as an alias"},
	{Check: checkMCPNotInModel, Field: "session_id", Reason: "review-session identifier for async status polling"},
	{Check: checkMCPNotInModel, Field: "train_label", Reason: "review_train selector: the release-train label whose releases are reviewed together; not a Release field"},

	// Operator-side transition-intent params on the update action. They are
	// not persisted Release fields: they flow to ReleaseTransitionIntent and
	// drive the deploy-time gate bypass (audit-logged), then are dropped.
	{Check: checkMCPNotInModel, Field: "allow_skip_code_review", Reason: "update transition-intent: explicit operator bypass of the deploy-time code-review gate; not a Release field"},
	{Check: checkMCPNotInModel, Field: "code_review_deferrals", Reason: "update transition intent for per-finding audit records"},
	{Check: checkMCPNotInModel, Field: "finding", Reason: "nested deferral item identifies a finding in the latest review"},
	{Check: checkMCPNotInModel, Field: "task_id", Reason: "nested deferral item links the backlog task"},
	{Check: checkMCPNotInModel, Field: "named_test", Reason: "nested deferral item names the test in the backlog task criteria"},
	{Check: checkMCPNotInModel, Field: "reason", Reason: "nested deferral item records why the finding can be deferred"},
	{Check: checkMCPNotInModel, Field: "operator", Reason: "update transition-intent: operator identity recorded with an explicit bypass; not a Release field"},
	{Check: checkMCPNotInModel, Field: "bypass_reason", Reason: "update transition-intent: reason recorded with an explicit bypass; not a Release field"},
	{Check: checkMCPNotInModel, Field: "force", Reason: "update transition-intent: reserved transition override (bare force rejected for in_progress->deployed); not a Release field"},
}

// TestReleaseFieldInventoryDoesNotDrift mirrors TestTaskFieldInventoryDoesNotDrift
// for the Release entity. It pins the field inventory across the four Release
// surfaces — Go model, SQLite column set, MCP releases schema, and the plan
// gate input — so anyone changing one surface is forced to update the others
// (or document the asymmetry in the allow-list above).
//
// The plan gate input surface for Release is unusual: PlanInput.Release is
// the storage model directly (model.Release), unlike PlanTask which is a
// dedicated gate-facing struct. So the gate-input check is a tautology *by
// construction* today. The test still asserts the invariant so that if
// anyone ever forks Release into a "PlanRelease" struct, they have to
// update this lint (and add allowances) rather than silently letting the
// gate's view of a release drift from the model.
func TestReleaseFieldInventoryDoesNotDrift(t *testing.T) {
	root := repoRoot(t)

	// The host internal/model bridge has been removed; read the struct
	// declaration directly from the canonical plugin model so the drift
	// check has a real struct to inspect.
	modelFields, err := goStructFields(filepath.Join(root, "plugins/weft-local/internal/model/release.go"), "Release")
	if err != nil {
		t.Fatal(err)
	}
	modelJSON := jsonFieldSet(modelFields)
	modelGo := goFieldSet(modelFields)

	// host internal/storage/sqlite/ was deleted; canonical schema is
	// now plugin-owned.
	sqliteColumns, err := sqliteTableColumns(filepath.Join(root, "plugins/weft-local/internal/storage/sqlite/schema.go"), "releases")
	if err != nil {
		t.Fatal(err)
	}

	mcpFields, err := jsonSchemaProperties(filepath.Join(root, "plugins/weft-local/schemas/releases.json"))
	if err != nil {
		t.Fatal(err)
	}

	// PlanInput.Release is typed as weftlocalmodel.Release, so its field set
	// is by definition the plugin Release model's Go-field set. We assert
	// that invariant explicitly (so any future refactor that introduces a
	// PlanRelease struct must update this test) and then feed the model's
	// own Go field names into the drift check so the allow-list shape stays
	// parallel with the Task lint.
	//
	// the plan gate was updated to consume the canonical plugin Release type
	// (`weftlocalmodel.Release`) instead of host `model.Release`. The two
	// are field-identical (plugin Release mirrors host Release verbatim),
	// so the rest of the drift check (which compares JSON-tagged field sets
	// against MCP schema + SQLite columns) remains accurate.
	planReleaseFieldType, err := structFieldType(
		filepath.Join(root, "plugins/weft-local/internal/gates/plan/types.go"),
		"PlanInput", "Release",
	)
	if err != nil {
		t.Fatal(err)
	}
	const expectedPlanReleaseType = "weftlocalmodel.Release"
	if planReleaseFieldType != expectedPlanReleaseType {
		t.Fatalf(
			"PlanInput.Release type drift: got %q, want %q. "+
				"If you intentionally introduced a dedicated gate-facing release struct, "+
				"update this test to compare its fields against the plugin Release model and add "+
				"any intentional differences to acceptedReleaseFieldDrift.",
			planReleaseFieldType, expectedPlanReleaseType,
		)
	}
	planGo := modelGo

	t.Logf("Release field inventory:\n  model JSON tags: %v\n  SQLite columns: %v\n  MCP schema properties: %v\n  gate PlanInput.Release fields: %v",
		sortedKeys(modelJSON), sortedKeys(sqliteColumns), sortedKeys(mcpFields), sortedKeys(planGo))

	allowances := allowanceMap(acceptedReleaseFieldDrift)
	usedAllowances := make(map[string]bool)
	var drift []string

	drift = append(drift, unexpectedDrift(checkModelNotInMCP, modelJSON, mcpFields, allowances, usedAllowances)...)
	drift = append(drift, unexpectedDrift(checkMCPNotInModel, mcpFields, modelJSON, allowances, usedAllowances)...)
	drift = append(drift, unexpectedDrift(checkSQLiteNotInModel, sqliteColumns, modelJSON, allowances, usedAllowances)...)
	drift = append(drift, unexpectedDrift(checkModelNotInSQLite, modelJSON, sqliteColumns, allowances, usedAllowances)...)
	drift = append(drift, unexpectedDrift(checkGateInputNotInModel, planGo, modelGo, allowances, usedAllowances)...)

	for _, allowance := range acceptedReleaseFieldDrift {
		key := allowanceKey(allowance.Check, allowance.Field)
		if !usedAllowances[key] {
			drift = append(drift, fmt.Sprintf("%s: allowance for %q is stale; remove it or update the drift check (%s)", allowance.Check, allowance.Field, allowance.Reason))
		}
	}

	if len(drift) > 0 {
		sort.Strings(drift)
		t.Fatalf("Release field/API drift detected:\n  - %s", strings.Join(drift, "\n  - "))
	}
}

// structFieldType returns the textual rendering of the type of a named field
// on a named struct in the given Go source file. It exists so the Release
// drift lint can pin PlanInput.Release as model.Release without taking a
// runtime dependency on the plugin package.
func structFieldType(path string, structName string, fieldName string) (string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", path, err)
	}

	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if !ok || typeSpec.Name.Name != structName {
				continue
			}
			structType, ok := typeSpec.Type.(*ast.StructType)
			if !ok {
				return "", fmt.Errorf("%s: %s is not a struct", path, structName)
			}
			for _, field := range structType.Fields.List {
				for _, name := range field.Names {
					if name.Name != fieldName {
						continue
					}
					return renderType(field.Type), nil
				}
			}
			return "", fmt.Errorf("%s: struct %s has no field %s", path, structName, fieldName)
		}
	}
	return "", fmt.Errorf("%s: struct %s not found", path, structName)
}

// renderType produces a stable textual rendering of an AST type expression
// for the small set of forms expected here (identifiers and package-qualified
// names — model.Release, time.Time, etc.). It does not aim to be a general
// gofmt — just enough to compare a single struct field type against a
// known-good string.
func renderType(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return renderType(t.X) + "." + t.Sel.Name
	case *ast.StarExpr:
		return "*" + renderType(t.X)
	case *ast.ArrayType:
		return "[]" + renderType(t.Elt)
	default:
		return fmt.Sprintf("%T", expr)
	}
}
