package contracts

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// acceptedDesignFieldDrift documents every field that legitimately exists on
// one Design surface but not another. Anything not listed here will fail the
// drift lint; anything listed here that no longer drifts will also fail. The
// goal is to make every cross-surface gap a deliberate, reviewed decision —
// the same contract enforced for Task by task_field_drift_test.go.
var acceptedDesignFieldDrift = []driftAllowance{
	{Check: checkModelNotInMCP, Field: "content", Reason: "stored envelope is assembled from the six tool section inputs"},
	// Model JSON tags absent from the MCP designs tool schema.
	{Check: checkModelNotInMCP, Field: "id", Reason: "surfaced in the designs schema under the entity-qualified canonical name design_id (with `id` accepted as a CLI alias via x-weft-cli-aliases) per the id-flag naming convention"},
	{Check: checkModelNotInMCP, Field: "created_at", Reason: "storage-managed output field, not an MCP input"},
	{Check: checkModelNotInMCP, Field: "updated_at", Reason: "storage-managed output field, not an MCP input"},
	{Check: checkModelNotInMCP, Field: "reviewed_at", Reason: "lifecycle timestamp managed by design review/approval handlers, not an MCP input"},
	{Check: checkModelNotInMCP, Field: "author", Reason: "storage-recorded output field, not a settable MCP input: authorship is RESOLVED at the create boundary from the storing agent's identity (explicit agent_id, else the task's current claimant) and is immutable thereafter — designs update deliberately cannot write it, so an agent cannot rewrite authorship to itself after the design was approved (ADR 0001)"},

	// SQLite tracks history and replacement reservations independently of design content.
	{Check: checkSQLiteNotInModel, Field: "retired", Reason: "selects the current design while retaining earlier drafts and their reviews"},
	{Check: checkSQLiteNotInModel, Field: "replacement_binding", Reason: "reserves replacement for the ad hoc binding that won prepare"},
	{Check: checkSQLiteNotInModel, Field: "replacement_revision", Reason: "guards publication against changes to the draft revision observed at prepare"},

	// MCP designs tool schema fields that are not Design entity fields.
	{Check: checkMCPNotInModel, Field: "design_id", Reason: "canonical entity-qualified id flag for the design's own id (model field `id`); the id-flag convention renames the bare `id` property to design_id and accepts `id` as an alias"},
	{Check: checkMCPNotInModel, Field: "action", Reason: "MCP dispatcher argument"},
	{Check: checkMCPNotInModel, Field: "all_projects", Reason: "list scope override (plugin-owned), not a Design field"},
	{Check: checkMCPNotInModel, Field: "project_id", Reason: "list scope filter resolved through the design's task, not a Design field"},
	{Check: checkMCPNotInModel, Field: "agent_id", Reason: "author IDENTITY INPUT for create/store, resolved into the stored author field rather than persisted under this name; optional because the task's current claimant is the usual source. Like every agent_id in weft it is self-asserted, so it supports continuity and audit, not authentication (ADR 0001)"},
	{Check: checkMCPNotInModel, Field: "approver", Reason: "named operator for the audited status=approved override, persisted as approved_by on the design_operator_overrides record rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "override_reason", Reason: "reason for the audited status=approved override, required with approver and persisted on the design_operator_overrides record rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "async", Reason: "review-invocation argument controlling background execution, not a Design field"},
	{Check: checkMCPNotInModel, Field: "cursor", Reason: "review-status pagination argument"},
	{Check: checkMCPNotInModel, Field: "implementation_plan", Reason: "design section input flattened into Design.Content at create/update time"},
	{Check: checkMCPNotInModel, Field: "limit", Reason: "pagination argument"},
	{Check: checkMCPNotInModel, Field: "offset", Reason: "pagination argument"},
	{Check: checkMCPNotInModel, Field: "problem_analysis", Reason: "design section input flattened into Design.Content at create/update time"},
	{Check: checkMCPNotInModel, Field: "proposed_solution", Reason: "design section input flattened into Design.Content at create/update time"},
	{Check: checkMCPNotInModel, Field: "risk_assessment", Reason: "design section input flattened into Design.Content at create/update time"},
	{Check: checkMCPNotInModel, Field: "session_id", Reason: "review-status lookup argument, not a Design field"},
	{Check: checkMCPNotInModel, Field: "technical_decisions", Reason: "design section input flattened into Design.Content at create/update time"},
	{Check: checkMCPNotInModel, Field: "testing_strategy", Reason: "design section input flattened into Design.Content at create/update time"},

	// Attestation inputs and nested findings are independent evidence, not Design fields.
	{Check: checkMCPNotInModel, Field: "action_class", Reason: "nested attest findings-item action classification, persisted within attestation findings rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "category", Reason: "nested attest findings-item category, persisted within attestation findings rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "file", Reason: "nested attest findings-item file location, persisted within attestation findings rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "findings", Reason: "attest action findings array, persisted on the attestation rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "findings_file", Reason: "attest action file-input alternative for findings, consumed by the handler and never persisted as a Design field"},
	{Check: checkMCPNotInModel, Field: "line", Reason: "nested attest findings-item line location, persisted within attestation findings rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "message", Reason: "nested attest findings-item message, persisted within attestation findings rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "recommendation", Reason: "nested attest findings-item recommendation, persisted within attestation findings rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "reviewer_id", Reason: "attest action reviewer identity, persisted on the independent review attestation rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "reviewer_kind", Reason: "attest action agent or human reviewer classification, persisted on the attestation rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "severity", Reason: "nested attest findings-item severity, persisted within attestation findings rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "source", Reason: "nested attest findings-item provenance, persisted within attestation findings rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "structural_review_id", Reason: "attest action input identifying the structural prerequisite receipt, persisted on the attestation record rather than the Design entity"},
	{Check: checkMCPNotInModel, Field: "verdict", Reason: "attest action independent review verdict, persisted on the attestation rather than the Design entity"},

	// Gate-input fields that are intentionally not Design model fields.
	{Check: checkGateInputNotInModel, Field: "Document", Reason: "parsed design body as section-keyed map; gates operate on parsed content rather than the raw Design.Content blob"},
	{Check: checkGateInputNotInModel, Field: "ProjectID", Reason: "KB-search scope passed alongside the design; not a Design field — comes from the owning task/project"},
}

func TestDesignFieldInventoryDoesNotDrift(t *testing.T) {
	root := repoRoot(t)

	// host internal/model/design.go is a type-alias bridge;
	// the canonical Design struct lives in plugins/weft-local/internal/model.
	// Follow the alias to the canonical declaration (same pattern as
	// task_field_drift_test.go).
	modelFields, err := goStructFields(filepath.Join(root, "plugins/weft-local/internal/model/design.go"), "Design")
	if err != nil {
		t.Fatal(err)
	}
	modelJSON := jsonFieldSet(modelFields)
	modelGo := goFieldSet(modelFields)

	// host internal/storage/sqlite/ was removed; canonical schema is
	// now plugin-owned.
	sqliteColumns, err := sqliteTableColumns(filepath.Join(root, "plugins/weft-local/internal/storage/sqlite/schema.go"), "designs")
	if err != nil {
		t.Fatal(err)
	}

	mcpFields, err := jsonSchemaProperties(filepath.Join(root, "plugins/weft-local/schemas/designs.json"))
	if err != nil {
		t.Fatal(err)
	}

	gateFields, err := goStructFields(filepath.Join(root, "plugins/weft-local/internal/gates/design/structure.go"), "DesignInput")
	if err != nil {
		t.Fatal(err)
	}
	gateGo := goFieldSet(gateFields)

	t.Logf("Design field inventory:\n  model JSON tags: %v\n  SQLite columns: %v\n  MCP schema properties: %v\n  gate DesignInput fields: %v",
		sortedKeys(modelJSON), sortedKeys(sqliteColumns), sortedKeys(mcpFields), sortedKeys(gateGo))

	allowances := allowanceMap(acceptedDesignFieldDrift)
	usedAllowances := make(map[string]bool)
	var drift []string

	drift = append(drift, unexpectedDrift(checkModelNotInMCP, modelJSON, mcpFields, allowances, usedAllowances)...)
	drift = append(drift, unexpectedDrift(checkMCPNotInModel, mcpFields, modelJSON, allowances, usedAllowances)...)
	drift = append(drift, unexpectedDrift(checkSQLiteNotInModel, sqliteColumns, modelJSON, allowances, usedAllowances)...)
	drift = append(drift, unexpectedDrift(checkModelNotInSQLite, modelJSON, sqliteColumns, allowances, usedAllowances)...)
	drift = append(drift, unexpectedDrift(checkGateInputNotInModel, gateGo, modelGo, allowances, usedAllowances)...)

	for _, allowance := range acceptedDesignFieldDrift {
		key := allowanceKey(allowance.Check, allowance.Field)
		if !usedAllowances[key] {
			drift = append(drift, fmt.Sprintf("%s: allowance for %q is stale; remove it or update the drift check (%s)", allowance.Check, allowance.Field, allowance.Reason))
		}
	}

	if len(drift) > 0 {
		sort.Strings(drift)
		t.Fatalf("Design field/API drift detected:\n  - %s", strings.Join(drift, "\n  - "))
	}
}
