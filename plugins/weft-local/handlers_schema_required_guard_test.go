package weftlocal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

// TestSchemaRequiredFieldsAreValidated closes the CLASS behind the
// list_deps/list_work_logs defect, not just its three instances.
//
// The instance was: plugins/weft-local/schemas/full/tasks.json and
// releases.json mark an id field required on several actions, but the handler
// registers no requestValidator for it. An absent or blank id then fell
// through to the store, whose filter treats "" as "no filter" and returns an
// UNSCOPED list-all across every task/release — a silently wrong answer, not a
// refusal.
//
// The guard derives everything from the SHIPPED schemas
// (schemas/full/*.json): every oneOf branch (and every root-required leaf
// schema such as export/import) whose "required" lists fields beyond "action".
// There is NO hand-maintained action list, because a stale hand list is
// exactly the defect being closed. registerHandler is the only place that owns
// validation; the guard exercises the registered handler directly through
// HandleRequest over a temp store (never ~/.weft).
//
// For each (tool, action) and each required field it builds a baseline payload
// that supplies every required field with a type-appropriate placeholder, then
// runs sub-cases:
//
//   - missing: the field is omitted entirely.
//   - empty / whitespace ("   "): additionally for schema-string fields.
//   - id-alias: for a string field whose schema property declares the legacy
//     `id` alias or whose action consumes `id`, the canonical field is omitted
//     and `id` is supplied instead. The expectation is DERIVED, not assumed:
//     `id` satisfies the field exactly when the property declares the alias AND
//     consumed.json marks `id` consumed for that action (the production rule),
//     so the case passes when the outcome matches that agreement.
//   - id-alias-blank: as above but `id` is "   ", which must never satisfy.
//
// That is the whole case set. There is no table of per-field exemptions: a
// blank value is blank under the coordinator's ruling regardless of the field's
// meaning (so a whitespace-only code path or agent id is a GAP, not a special
// case), and "required" is a presence question, not a range question (so -1 or
// 101 are NOT cases here — they are range validation, a different concern).
// guardSubCaseOverrides exists only as the single, self-policing extension
// point: it is empty today, every entry must carry a reason at source, and
// guardValidateOverrides FAILS on a key that matches no enumerated
// (tool.action.field), so a renamed action can never leave a stale exemption
// hiding a gap.
//
// PASS requires a *ProtocolError with Code INVALID_PARAMS whose message names
// the field (as a whole token, so "task_id" is not satisfied by
// "depends_on_task_id"). Success, a different code, a different-field message,
// or a panic are all GAPS.
//
// The store is SEEDED (two projects, tasks in each with a dependency edge, a
// claimed task with work logs, and two releases with a dependency edge) before
// the cases run. That matters for classifying a SUCCESS: every required field
// carries a non-existent placeholder, so a handler that answers a
// required-field-missing request by reading an UNSCOPED list returns the seeded
// rows, which belong to OTHER entities. The INVENTORY line then says
// `GAP (got: success, N rows)` instead of the misleading `success (no error)`
// an empty table would give. A success that returned nothing says
// `GAP (got: success, scoped-empty)`.
//
// With -v this prints one greppable INVENTORY line per (tool.action, field,
// case): VALIDATED or GAP (got: ...). That log is the PR inventory before and
// after the fix.
func TestSchemaRequiredFieldsAreValidated(t *testing.T) {
	entries := guardEnumerateRequiredActions(t)

	// A degenerate enumeration (a renamed directory, a schema shape change)
	// must fail loudly rather than pass over nothing. The shipped set is ~44
	// actions with required fields; 40 is a floor, not the expectation.
	const minExpected = 40
	if len(entries) < minExpected {
		t.Fatalf("enumerated only %d action(s) with required fields from schemas/full, want >= %d; the guard would be vacuous", len(entries), minExpected)
	}
	t.Logf("INVENTORY enumerated %d schema action(s) with required field(s) beyond `action`", len(entries))
	guardValidateOverrides(t, entries)

	gaps := 0
	cases := 0
	for _, entry := range entries {
		entry := entry
		t.Run(entry.tool+"."+entry.action, func(t *testing.T) {
			p := testPlugin(t)
			// export.export resolves a relative `output` path against the process
			// working directory, so a relative placeholder would write into the
			// REPO. Run each subtest in its own temp dir; the placeholders stay
			// relative and nothing the guard does can touch the checkout.
			t.Chdir(t.TempDir())
			key := entry.tool + "." + entry.action
			if _, ok := p.handlers[key]; !ok {
				t.Errorf("INVENTORY %s <handler> no-handler: GAP (got: no registered handler in testPlugin)", key)
				gaps++
				return
			}
			// Seed rows owned by entities OTHER than the placeholders, so a
			// success on a missing-field request is legible as an unscoped dump.
			seeded := guardSeedStore(t, p)
			for _, f := range entry.fields {
				for _, sc := range guardCasesFor(entry.tool, entry.action, f) {
					cases++
					payload := guardBaselinePayload(entry.fields, entry.action)
					switch {
					case sc.useID != "":
						delete(payload, f.name)
						payload["id"] = sc.useID
					default:
						if _, isMissing := sc.value.(guardMissing); isMissing {
							delete(payload, f.name)
						} else {
							payload[f.name] = sc.value
						}
					}
					raw := mustMarshal(t, payload)
					resp, err := guardCall(p, t.Context(), entry.tool, raw)
					if ok, detail := guardCheckCase(err, resp, seeded, f.name, sc.wantSatisfied); ok {
						t.Logf("INVENTORY %s %s %s: VALIDATED", key, f.name, sc.name)
						continue
					} else {
						gaps++
						t.Errorf("INVENTORY %s %s %s: GAP (got: %s)", key, f.name, sc.name, detail)
					}
				}
			}
		})
	}
	t.Logf("INVENTORY summary: %d case(s), %d GAP(s)", cases, gaps)
}

// guardMissing is the sentinel value for "omit this field from the payload".
type guardMissing struct{}

// guardSubCase is one run of the guard for a single required field.
type guardSubCase struct {
	name  string
	value any // guardMissing means "omit the field"
	// useID, when non-empty, omits the canonical field and supplies the legacy
	// bare `id` with this value instead — the alias case.
	useID string
	// wantSatisfied inverts the PASS condition: the case passes when the field
	// is NOT refused. It exists for the alias cases, where supplying `id` is
	// supposed to satisfy the omitted canonical field. Everything else expects
	// a refusal naming the field.
	wantSatisfied bool
}

var (
	guardCaseMissing    = guardSubCase{name: "missing", value: guardMissing{}}
	guardCaseEmpty      = guardSubCase{name: "empty", value: ""}
	guardCaseWhitespace = guardSubCase{name: "whitespace", value: "   "}
)

// guardSubCaseOverrides replaces the default case set for specific
// (tool.action, field) triples. It is EMPTY: the default — missing for every
// field, plus empty+whitespace for schema-string fields — is the complete and
// correct case set for every required field that ships today, so no field
// needs an exemption.
//
// An entry may only be added when the default is WRONG rather than
// inconvenient, and it MUST carry a reason citing source (file:line) for why
// the omitted case is legitimate. guardValidateOverrides enforces both the
// source citation and that every key matches an enumerated triple.
var guardSubCaseOverrides = map[string]guardOverride{}

// guardOverride is one documented exemption from the default case set.
// reason is mandatory and must cite the source that makes the exemption
// legitimate.
type guardOverride struct {
	reason string
	cases  []guardSubCase
}

// guardValidateOverrides fails the run when a declared override is stale (its
// key matches no enumerated tool.action.field, e.g. after an action was
// renamed) or undocumented. Without this, an exemption could outlive the action
// it was written for and silently stop guarding a real gap.
func guardValidateOverrides(t *testing.T, entries []guardEntry) {
	t.Helper()
	enumerated := make(map[string]bool, len(entries))
	for _, e := range entries {
		for _, f := range e.fields {
			enumerated[e.tool+"."+e.action+"."+f.name] = true
		}
	}
	for key, ov := range guardSubCaseOverrides {
		if !enumerated[key] {
			t.Errorf("guardSubCaseOverrides[%q] matches no schema-required (tool.action.field); remove it or fix the key", key)
		}
		if strings.TrimSpace(ov.reason) == "" {
			t.Errorf("guardSubCaseOverrides[%q] has no reason; every exemption must cite source", key)
		}
		if len(ov.cases) == 0 {
			t.Errorf("guardSubCaseOverrides[%q] has no cases; delete the entry instead", key)
		}
	}
}

// guardCasesFor returns the case set for a required field: the documented
// override when one exists, otherwise missing for every field plus
// empty+whitespace for schema-string fields, plus the derived alias cases for a
// string field the legacy `id` might satisfy.
func guardCasesFor(tool, action string, f guardField) []guardSubCase {
	if ov, ok := guardSubCaseOverrides[tool+"."+action+"."+f.name]; ok {
		return ov.cases
	}
	cases := []guardSubCase{guardCaseMissing}
	if f.typ == "string" {
		cases = append(cases, guardCaseEmpty, guardCaseWhitespace)
		cases = append(cases, guardAliasCases(tool, action, f)...)
	}
	return cases
}

// guardAliasCases derives the legacy-`id` sub-cases for a required string
// field. The EXPECTATION is derived from the same two facts production reads —
// the schema property's x-weft-cli-aliases and consumed.json's `id` entry for
// the action — rather than assumed, so the guard asserts the production rule
// rather than restating it by hand.
//
//   - when BOTH facts hold, `id` satisfies the field, so the case expects NO
//     refusal (`wantSatisfied`);
//   - when either is missing, `id` must NOT satisfy it, so the case expects a
//     refusal naming the canonical field;
//   - a blank `id` must never satisfy it, in every case.
func guardAliasCases(tool, action string, f guardField) []guardSubCase {
	declares := guardDeclaresIDAlias(f.prop)
	consumes := paramcontract.RuntimeContracts()[tool+"."+action]["id"]
	cases := []guardSubCase{
		{name: "id-alias-satisfies", useID: "guard-alias-id", wantSatisfied: declares && consumes},
		{name: "id-alias-blank", useID: "   ", wantSatisfied: false},
	}
	if !declares || !consumes {
		// Label the refutation case only when the two facts disagree, so the
		// inventory distinguishes "id is not an alias here" from "id is" and
		// keeps the satisfies case name for the agreeing actions.
		cases[0].name = "id-alias-refused"
		cases[0].wantSatisfied = false
	}
	return cases
}

// guardDeclaresIDAlias reports whether a schema property declares the legacy
// `id` among its x-weft-cli-aliases.
func guardDeclaresIDAlias(prop map[string]any) bool {
	aliases, _ := prop["x-weft-cli-aliases"].([]any)
	for _, a := range aliases {
		if s, ok := a.(string); ok && s == "id" {
			return true
		}
	}
	return false
}

// guardField is one schema-required field and its declared JSON type.
type guardField struct {
	name string
	typ  string
	prop map[string]any
}

// guardEntry is one schema action with at least one required field.
type guardEntry struct {
	tool   string
	action string
	fields []guardField
}

// guardEnumerateRequiredActions reads every shipped full schema and returns one
// entry per action that requires a field other than "action".
func guardEnumerateRequiredActions(t *testing.T) []guardEntry {
	t.Helper()
	dir := filepath.Join("schemas", "full")
	names, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var out []guardEntry
	for _, de := range names {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		tool := strings.TrimSuffix(de.Name(), ".json")
		path := filepath.Join(dir, de.Name())
		raw, err := os.ReadFile(path) // #nosec G304 -- fixed in-repo test fixture directory
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		rootProps, _ := schema["properties"].(map[string]any)

		variants, hasOneOf := schema["oneOf"].([]any)
		if !hasOneOf || len(variants) == 0 {
			// A leaf schema with no action discriminator (export, import):
			// the tool name IS the action.
			if fields := guardRequiredFields(schema["required"], rootProps); len(fields) > 0 {
				out = append(out, guardEntry{tool: tool, action: tool, fields: fields})
			}
			continue
		}
		for _, v := range variants {
			variant, ok := v.(map[string]any)
			if !ok {
				continue
			}
			props, _ := variant["properties"].(map[string]any)
			action := variantAction(props)
			if action == "" {
				continue // no action const: not attributable to a handler
			}
			merged := map[string]any{}
			for k, pv := range rootProps {
				merged[k] = pv
			}
			for k, pv := range props {
				merged[k] = pv
			}
			if fields := guardRequiredFields(variant["required"], merged); len(fields) > 0 {
				out = append(out, guardEntry{tool: tool, action: action, fields: fields})
			}
		}
	}
	return out
}

// guardRequiredFields turns a schema "required" list into fields, dropping
// "action" and anything without a resolvable property (an undeclared required
// field is a schema bug the decode guard's territory, not this one).
func guardRequiredFields(required any, props map[string]any) []guardField {
	names, ok := required.([]any)
	if !ok {
		return nil
	}
	var out []guardField
	for _, n := range names {
		name, ok := n.(string)
		if !ok || name == "action" {
			continue
		}
		prop, _ := props[name].(map[string]any)
		if prop == nil {
			continue
		}
		typ, _ := prop["type"].(string)
		out = append(out, guardField{name: name, typ: typ, prop: prop})
	}
	return out
}

// guardBaselinePayload supplies every required field with a placeholder, so a
// sub-case that empties one field is refused for THAT field rather than
// tripping over another required field first.
func guardBaselinePayload(fields []guardField, action string) map[string]any {
	payload := map[string]any{"action": action}
	for _, f := range fields {
		payload[f.name] = guardPlaceholder(f.prop)
	}
	return payload
}

// guardPlaceholder returns a type-appropriate non-empty placeholder for a
// schema property.
func guardPlaceholder(prop map[string]any) any {
	if enum, ok := prop["enum"].([]any); ok && len(enum) > 0 {
		if s, ok := enum[0].(string); ok {
			return s
		}
	}
	switch typ, _ := prop["type"].(string); typ {
	case "number", "integer":
		return 1
	case "boolean":
		return true
	case "object":
		return map[string]any{}
	case "array":
		items, _ := prop["items"].(map[string]any)
		switch it, _ := items["type"].(string); it {
		case "number", "integer":
			return []any{1}
		default:
			return []any{"x-placeholder"}
		}
	default:
		switch typ {
		case "", "null":
			// no declared type: a string placeholder is the common case
		}
		return "x-placeholder"
	}
}

// guardCheckCase evaluates one case. A normal case passes when the field is
// refused with INVALID_PARAMS naming it; an alias `wantSatisfied` case passes
// when it is NOT refused. Both return a GAP detail on failure.
func guardCheckCase(err error, resp json.RawMessage, seeded map[string]bool, field string, wantSatisfied bool) (ok bool, detail string) {
	_, refused := guardRefusalNames(err, resp, seeded, field)
	if wantSatisfied {
		if refused {
			var pe *ProtocolError
			if errors.As(err, &pe) {
				return false, "refused although the legacy `id` satisfies this field: " + guardTruncate(pe.Message)
			}
			return false, "refused although the legacy `id` satisfies this field"
		}
		return true, ""
	}
	detail, refused = guardRefusalNames(err, resp, seeded, field)
	return refused, detail
}

// guardCall invokes the handler, converting a panic into an ordinary error so a
// crashing handler is reported as a GAP rather than aborting the run.
func guardCall(p *Plugin, ctx context.Context, tool string, raw json.RawMessage) (resp json.RawMessage, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return p.HandleRequest(ctx, tool, raw)
}

var guardFieldBoundary = regexp.MustCompile(`[a-z0-9_]`)

// guardRefusalNames reports whether err is an INVALID_PARAMS refusal whose
// message names field as a whole token, and returns a short description for a
// GAP line when it is not. resp is the handler's payload: on a SUCCESS it is
// inspected to say whether the answer was a list of rows (and whether those
// rows are seeded foreign ones), a single entity, or something unreadable.
func guardRefusalNames(err error, resp json.RawMessage, seeded map[string]bool, field string) (gapDetail string, ok bool) {
	if err == nil {
		return guardSuccessGapDetail(resp, seeded), false
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		return "non-protocol error: " + guardTruncate(err.Error()), false
	}
	if pe.Code != "INVALID_PARAMS" {
		return "code=" + pe.Code + " msg=" + guardTruncate(pe.Message), false
	}
	if !guardNamesField(pe.Message, field) {
		return "INVALID_PARAMS names another field: " + guardTruncate(pe.Message), false
	}
	return "", true
}

// guardListEnvelopeKeys are the list-bearing fields a list response uses.
// "data" is listEnvelope (handlers_encoding.go:84); "items" is a
// paged/scoped read; "history" is statusHistoryResponse
// (handlers_status_history.go:43); "gate_evaluations" is the gate-evaluation
// response (handlers_gate_evaluations.go:35). Only a LIST is counted as rows:
// labelling a create/echo success as "N rows" would make it look like an
// unscoped dump in the PR inventory.
var guardListEnvelopeKeys = []string{"items", "data", "history", "gate_evaluations"}

// guardSuccessGapDetail classifies a success by what it returned. A list with
// rows means the handler answered a missing-required-field request with an
// UNSCOPED list: the placeholders are non-existent, so any returned row belongs
// to a different entity. That is the defect this guard exists to make legible —
// on an empty store it would read identically to a harmless "success".
//
// The labels are deliberately distinguishable:
//
//   - `success, N rows (M seeded)`: a list with rows, M of which carry a seeded
//     entity id, i.e. rows that demonstrably belong to another entity.
//   - `success, N rows`: a non-empty list, none of whose rows the seed explains.
//   - `success, scoped-empty`: a list-shaped answer with no rows (or null).
//   - `success, entity`: a single-entity object (has an "id"), e.g. create/echo.
//   - `success (no error)`: anything unrecognised.
func guardSuccessGapDetail(resp json.RawMessage, seeded map[string]bool) string {
	trimmed := bytes.TrimSpace(resp)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return "success, scoped-empty"
	}
	switch trimmed[0] {
	case '[':
		var rows []json.RawMessage
		if err := json.Unmarshal(trimmed, &rows); err != nil {
			return "success (no error)"
		}
		return guardRowsDetail(rows, seeded)
	case '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return "success (no error)"
		}
		for _, key := range guardListEnvelopeKeys {
			raw, ok := obj[key]
			if !ok {
				continue
			}
			var rows []json.RawMessage
			if err := json.Unmarshal(raw, &rows); err != nil {
				return "success (no error)"
			}
			return guardRowsDetail(rows, seeded)
		}
		if _, ok := obj["id"]; ok {
			return "success, entity"
		}
		return "success (no error)"
	default:
		return "success (no error)"
	}
}

// guardRowsDetail labels a counted list: empty is scoped-empty, otherwise the
// length plus how many rows carry a seeded entity id (a row whose id, task_id
// or release_id the seed created — cheap, and enough to show the rows are
// somebody else's).
func guardRowsDetail(rows []json.RawMessage, seeded map[string]bool) string {
	if len(rows) == 0 {
		return "success, scoped-empty"
	}
	seededRows := 0
	for _, row := range rows {
		var obj struct {
			ID        string `json:"id"`
			TaskID    string `json:"task_id"`
			ReleaseID string `json:"release_id"`
		}
		if err := json.Unmarshal(row, &obj); err != nil {
			continue
		}
		for _, id := range []string{obj.ID, obj.TaskID, obj.ReleaseID} {
			if id != "" && seeded[id] {
				seededRows++
				break
			}
		}
	}
	if seededRows > 0 {
		return fmt.Sprintf("success, %d rows (%d seeded)", len(rows), seededRows)
	}
	return fmt.Sprintf("success, %d rows", len(rows))
}

// guardSeedStore writes rows owned by entities OTHER than the guard's
// placeholders ("x-placeholder"), through the same handlers a user would drive,
// so the seed can never be mistaken for a request that resolved. Two projects
// and a task/release dependency edge plus work logs are enough for every
// list-shaped required-field action to have foreign rows to leak.
//
// Seeding happens once per (tool.action) subtest, after the handler-existence
// check and before any case runs. It returns the ids it created so the row
// classifier can prove a leaked row belongs to another entity.
func guardSeedStore(t *testing.T, p *Plugin) map[string]bool {
	return guardSeedEntities(t, p).set
}

// guardSeedIDs is the concrete entity set guardSeedEntities created, so a test
// can drive an action against a REAL row id instead of the "x-placeholder" the
// required-field cases use.
type guardSeedIDs struct {
	set       map[string]bool
	projectID string
	taskID    string
	releaseID string
	designID  string
}

func guardSeedEntities(t *testing.T, p *Plugin) guardSeedIDs {
	t.Helper()
	ctx := t.Context()
	seeded := map[string]bool{}
	seed := func(tool string, payload map[string]any) json.RawMessage {
		t.Helper()
		raw, err := p.HandleRequest(ctx, tool, mustMarshal(t, payload))
		if err != nil {
			t.Fatalf("guard seed %s %v: %v", tool, payload, err)
		}
		return raw
	}
	newID := func(raw json.RawMessage) string {
		t.Helper()
		var obj struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil || obj.ID == "" {
			t.Fatalf("guard seed returned no id: %s", raw)
		}
		seeded[obj.ID] = true
		return obj.ID
	}

	primary := newID(seed("projects", map[string]any{"action": "create", "name": "guard-primary"}))
	other := newID(seed("projects", map[string]any{"action": "create", "name": "guard-other"}))

	taskA := newID(seed("tasks", map[string]any{"action": "create", "project_id": primary, "name": "guard-task-a"}))
	taskB := newID(seed("tasks", map[string]any{"action": "create", "project_id": primary, "name": "guard-task-b"}))
	_ = newID(seed("tasks", map[string]any{"action": "create", "project_id": other, "name": "guard-task-foreign"}))
	seed("tasks", map[string]any{"action": "add_dep", "task_id": taskA, "depends_on_task_id": taskB})

	// Work logs are a lifecycle side effect: claim then log progress.
	seed("tasks", map[string]any{"action": "claim", "task_id": taskA, "agent_id": "guard-seed"})
	seed("tasks", map[string]any{"action": "log_progress", "task_id": taskA, "agent_id": "guard-seed", "percentage": 25, "notes": "guard seed"})

	relA := newID(seed("releases", map[string]any{"action": "create", "project_id": primary, "name": "guard-rel-a"}))
	relB := newID(seed("releases", map[string]any{"action": "create", "project_id": primary, "name": "guard-rel-b"}))
	seed("releases", map[string]any{"action": "add_dep", "release_id": relA, "depends_on_release_id": relB})

	// A design for the claimed task, so a lookup by design `id` has a real row
	// (the author resolves to the task claimant, so no agent_id is needed).
	design := newID(seed("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskA}, "guard seed design")))
	return guardSeedIDs{set: seeded, projectID: primary, taskID: taskA, releaseID: relA, designID: design}
}

// guardNamesField reports whether msg mentions field bounded by non-identifier
// characters, so "task_id" is not satisfied by "depends_on_task_id".
func guardNamesField(msg, field string) bool {
	idx := 0
	for {
		i := strings.Index(msg[idx:], field)
		if i < 0 {
			return false
		}
		start := idx + i
		end := start + len(field)
		leftOK := start == 0 || !guardFieldBoundary.MatchString(msg[start-1:start])
		rightOK := end == len(msg) || !guardFieldBoundary.MatchString(msg[end:end+1])
		if leftOK && rightOK {
			return true
		}
		idx = start + 1
	}
}

func guardTruncate(s string) string {
	const max = 160
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}

// --- Alternative-shape cases -------------------------------------------------
//
// The required-field cases above prove that omitting a schema-required field is
// REFUSED. They cannot prove the converse: that a field which has a second
// accepted spelling in the handler is not refused before that spelling can be
// folded in. Three regressions (designs.status, designs.review, code.review)
// were exactly that — the action succeeded through `id`, `task_id`, `files` or
// `session_id`, the schema required only the canonical name, and the dispatch
// check refused the alias before the handler's one-of ran.
//
// guardAlternativeShapes is the closed set of such shapes that ships today.
// Every row supplies its alternative shape and asserts the request is NOT
// refused with "missing required field". Each row cites the BASE handler
// evidence (b3be2543b:<file>:<line>) that makes the alternative legitimate, so
// the table cannot be extended on a hunch.
//
// Like guardSubCaseOverrides, this table is self-policing: guardValidateShapes
// FAILS when a row names an action with no registered handler or a field the
// action's shipped schema no longer declares, so a renamed or removed action
// can never leave a stale row claiming coverage.
var guardAlternativeShapes = []guardShape{
	{
		tool: "code", action: "review", field: "code_files", needsRoot: true,
		build: func(p *Plugin, ids guardSeedIDs) map[string]any {
			// code_files accepts the deprecated comma-separated `files` alias.
			// BASE: handlers_code.go:40-43 (codeFilesStr := req.CodeFiles; if
			// codeFilesStr == "" { codeFilesStr = req.Files }) — code_files
			// itself dropped from the schema by this change. `root` is supplied
			// because a relative entry without one is refused by design
			// (handlers_code.go:130-140).
			return map[string]any{"files": "placeholder.go", "guidance": "guard alternative shape", "root": p.projectRoot}
		},
	},
	{
		tool: "designs", action: "status", field: "session_id",
		build: func(_ *Plugin, ids guardSeedIDs) map[string]any {
			// status accepts a design lookup by task_id when no session_id is
			// given. BASE: handlers_design.go:365 (if req.SessionID != "" &&
			// req.ID == "" && req.TaskID == "") plus the one-of at :390.
			return map[string]any{"task_id": ids.taskID}
		},
	},
	{
		tool: "designs", action: "status", field: "session_id",
		build: func(_ *Plugin, ids guardSeedIDs) map[string]any {
			// ... and by the design's own `id`. BASE: handlers_design.go:354
			// (review one-of) / :365-390 (status branch resolves req.ID).
			return map[string]any{"id": ids.designID}
		},
	},
	{
		tool: "designs", action: "review", field: "task_id",
		build: func(_ *Plugin, ids guardSeedIDs) map[string]any {
			// review accepts the design's own `id` instead of task_id. BASE:
			// handlers_design.go:354 (if req.TaskID == "" && req.ID == "").
			return map[string]any{"id": ids.designID}
		},
	},
	{
		tool: "tasks", action: "batch", field: "update_fields",
		build: func(_ *Plugin, ids guardSeedIDs) map[string]any {
			// batch accepts the legacy nested `update` object instead of
			// update_fields. BASE: handlers_core.go:577 (batchTaskFields(
			// req.Update, req.UpdateFields)); update_fields dropped from the
			// schema by this change.
			return map[string]any{
				"filter": map[string]any{"project_id": ids.projectID},
				"update": map[string]any{"priority": "high"},
			}
		},
	},
	{
		tool: "tasks", action: "batch", field: "update_fields",
		build: func(_ *Plugin, ids guardSeedIDs) map[string]any {
			// ... and the advertised `update_fields` spelling must keep working.
			return map[string]any{
				"filter":        map[string]any{"project_id": ids.projectID},
				"update_fields": map[string]any{"priority": "medium"},
			}
		},
	},
}

// guardShape is one alternative-shape case.
type guardShape struct {
	tool   string
	action string
	field  string
	// needsRoot builds a plugin with a configured project root, for actions
	// that legitimately require one before they can resolve anything (code.review
	// refuses without a root).
	needsRoot bool
	build     func(p *Plugin, ids guardSeedIDs) map[string]any
}

// guardValidateShapes fails the run when a shape row names an action or field
// that no longer EXISTS: an unregistered action, or a field absent from that
// action's shipped schema properties. Without this, a row could outlive the
// surface it guards and silently stop proving anything.
//
// Note the check is existence, not schema-required-ness: these fields are
// deliberately handler-owned (dropped from `required`) precisely because they
// have an alternative, so requiring schema-required here would make every row
// stale by construction.
func guardValidateShapes(t *testing.T, p *Plugin) {
	t.Helper()
	// Re-read every shipped schema branch's declared properties, so a field
	// that is declared but NOT required still counts as existing.
	declared := guardDeclaredProperties(t)
	if len(guardAlternativeShapes) == 0 {
		t.Fatal("guardAlternativeShapes is empty; the alternative-shape guard would be vacuous")
	}
	for i, s := range guardAlternativeShapes {
		key := s.tool + "." + s.action
		if _, ok := p.handlers[key]; !ok {
			t.Errorf("guardAlternativeShapes[%d] = %s: no registered handler; remove the row or fix the action", i, key)
		}
		if !declared[key][s.field] {
			t.Errorf("guardAlternativeShapes[%d] = %s.%s: field is not declared in the shipped schema; remove the row or fix the field", i, key, s.field)
		}
		if s.build == nil {
			t.Errorf("guardAlternativeShapes[%d] = %s: no build func", i, key)
		}
	}
}

// guardDeclaredProperties maps tool.action to the set of property names its
// shipped full schema declares (root properties merged into each oneOf branch,
// or the root properties for a leaf schema).
func guardDeclaredProperties(t *testing.T) map[string]map[string]bool {
	t.Helper()
	out := map[string]map[string]bool{}
	dir := filepath.Join("schemas", "full")
	names, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	for _, de := range names {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		tool := strings.TrimSuffix(de.Name(), ".json")
		raw, err := os.ReadFile(filepath.Join(dir, de.Name())) // #nosec G304 -- fixed in-repo test fixture directory
		if err != nil {
			t.Fatalf("read %s: %v", de.Name(), err)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("parse %s: %v", de.Name(), err)
		}
		rootProps, _ := schema["properties"].(map[string]any)
		variants, hasOneOf := schema["oneOf"].([]any)
		if !hasOneOf || len(variants) == 0 {
			set := map[string]bool{}
			for k := range rootProps {
				set[k] = true
			}
			out[tool+"."+tool] = set
			continue
		}
		for _, v := range variants {
			variant, ok := v.(map[string]any)
			if !ok {
				continue
			}
			bp, _ := variant["properties"].(map[string]any)
			action := variantAction(bp)
			if action == "" {
				continue
			}
			set := map[string]bool{}
			for k := range rootProps {
				set[k] = true
			}
			for k := range bp {
				set[k] = true
			}
			out[tool+"."+action] = set
		}
	}
	return out
}

// TestSchemaRequiredFieldsAcceptAlternativeShapes proves that every action
// whose schema-required field has a second accepted spelling in the handler
// still SUCCEEDS through that spelling — the counter-guard to
// TestSchemaRequiredFieldsAreValidated, which would otherwise pass while the
// dispatch check refused legitimate aliases.
func TestSchemaRequiredFieldsAcceptAlternativeShapes(t *testing.T) {
	p := testPlugin(t)
	guardValidateShapes(t, p)

	for i, shape := range guardAlternativeShapes {
		shape := shape
		name := fmt.Sprintf("%s.%s/%s/%d", shape.tool, shape.action, shape.field, i)
		t.Run(name, func(t *testing.T) {
			p := shapedTestPlugin(t, shape.needsRoot)
			t.Chdir(t.TempDir())
			if shape.needsRoot {
				// code.review reads the file from disk under the review root.
				if err := os.WriteFile(filepath.Join(p.projectRoot, "placeholder.go"), []byte("package placeholder\n"), 0o644); err != nil {
					t.Fatalf("write placeholder: %v", err)
				}
			}
			ids := guardSeedEntities(t, p)
			payload := shape.build(p, ids)
			payload["action"] = shape.action
			resp, err := guardCall(p, t.Context(), shape.tool, mustMarshal(t, payload))
			if err != nil {
				var pe *ProtocolError
				if errors.As(err, &pe) && pe.Code == "INVALID_PARAMS" && strings.Contains(pe.Message, "missing required field") {
					t.Fatalf("alternative shape refused: %s", guardTruncate(pe.Message))
				}
				t.Fatalf("alternative shape failed: %v", err)
			}
			if len(bytes.TrimSpace(resp)) == 0 {
				t.Fatalf("alternative shape returned an empty response")
			}
			sent := make([]string, 0, len(payload))
			for k := range payload {
				if k != "action" {
					sent = append(sent, k)
				}
			}
			sort.Strings(sent)
			t.Logf("ALTERNATIVE %s.%s (%s one-of) sent %v: ACCEPTED", shape.tool, shape.action, shape.field, sent)
		})
	}
}

// shapedTestPlugin builds the plugin an alternative-shape row needs: a plain
// test plugin, or one with a configured project root (code.review refuses
// without one before it can resolve a file).
func shapedTestPlugin(t *testing.T, needsRoot bool) *Plugin {
	t.Helper()
	if !needsRoot {
		return testPlugin(t)
	}
	dir := t.TempDir()
	p, err := New(initializeLazyStoreRoot(t, dir), WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("creating rooted plugin: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}
