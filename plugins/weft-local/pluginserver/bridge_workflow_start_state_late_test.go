package pluginserver

import (
	"context"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

func lateEntryBundledDefinition(t *testing.T) *service.ValidatedProcessDefinition {
	t.Helper()
	bundled, err := workflows.Bundled()
	if err != nil {
		t.Fatal(err)
	}
	def, err := service.LoadValidatedProcess(context.Background(), "", model.TaskProcessName, coreprocess.NewProcessProviderFromMap(bundled))
	if err != nil {
		t.Fatal(err)
	}
	return def
}

func TestMapWorkflowStartState_LateEntryStockAndPrecedence(t *testing.T) {
	t.Parallel()
	def := lateEntryBundledDefinition(t)
	states := def.States()
	for name, state := range states {
		t.Run(name, func(t *testing.T) {
			mapped, decline := mapWorkflowStartState(def, name, nil)
			refused := state.Terminal || name == "verified" || name == "reviewing"
			if (decline != nil) != refused {
				t.Fatalf("mapping %q = %+v, decline %v, want refused=%v", name, mapped, decline, refused)
			}
			if !refused && (mapped.StartState != name || mapped.Source != daemonproto.WorkflowStartSourceStatusMatch) {
				t.Errorf("work/precursor entry changed: %+v", mapped)
			}
			advertised := false
			for _, entry := range strings.Split(availableEntryStates(def), ", ") {
				if entry == name {
					advertised = true
				}
			}
			if advertised == refused {
				t.Errorf("available entries disagree with admission of %q: %s", name, availableEntryStates(def))
			}
		})
	}
	for _, tc := range []struct {
		name, status, recorded, want, source string
		refused                              bool
	}{
		{name: "recorded_work_wins", status: "verified", recorded: "needs_design", want: "needs_design", source: daemonproto.WorkflowStartSourceRecordedState},
		{name: "recorded_late_refuses", status: "needs_design", recorded: "reviewing", refused: true},
		{name: "unknown_recorded_falls_through", status: "needs_design", recorded: "unknown", want: "needs_design", source: daemonproto.WorkflowStartSourceStatusMatch},
		{name: "empty_uses_initial", want: def.Initial(), source: daemonproto.WorkflowStartSourceInitial},
		{name: "unowned_nonmatch_refuses", status: "foreign", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mapped, decline := mapWorkflowStartState(def, tc.status, &tc.recorded)
			if (decline != nil) != tc.refused {
				t.Fatalf("mapped=%+v decline=%v", mapped, decline)
			}
			if !tc.refused && (mapped.StartState != tc.want || mapped.Source != tc.source) {
				t.Errorf("mapped=%+v want=%s/%s", mapped, tc.want, tc.source)
			}
			if tc.name == "recorded_late_refuses" && (!strings.Contains(decline.Message, `task status "needs_design"`) || !strings.Contains(decline.Message, `state "reviewing"`)) {
				t.Errorf("diagnostic loses carrier: %v", decline)
			}
		})
	}
}

const lateEntryOpaqueYAML = `
process: {name: opaque}
initial: before
states:
 - {name: before}
 - {name: work, executor_action: transform}
 - {name: tail}
 - {name: review}
 - {name: final, terminal: true, terminal_kind: success}
transitions:
 - {from: before, to: [work]}
 - {from: work, to: [tail]}
 - {from: tail, to: [review, work]}
 - {from: review, to: [final, work]}
`

func TestMapWorkflowStartState_LateEntryOpaqueContinuation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, entry string
		late              bool
	}{
		{"backward_edge_does_not_admit", lateEntryOpaqueYAML, "tail", true},
		{"precursor_to_work", lateEntryOpaqueYAML, "before", false},
		{"custom_work_unchanged", lateEntryOpaqueYAML, "work", false},
		{"preferred_terminal_wins", strings.Replace(lateEntryOpaqueYAML, "[final, work]", "[work, final]", 1), "review", true},
		{"swapped_continuation_reaches_work", strings.Replace(lateEntryOpaqueYAML, "[review, work]", "[work, review]", 1), "tail", false},
		{"universal_preferred_wins", lateEntryOpaqueYAML + "\nuniversal_transitions: [final]\n", "before", true},
		{"state_declaration_order_irrelevant", strings.Replace(lateEntryOpaqueYAML, " - {name: before}\n - {name: work, executor_action: transform}", " - {name: work, executor_action: transform}\n - {name: before}", 1), "tail", true},
		{"no_work_unchanged", strings.Replace(lateEntryOpaqueYAML, ", executor_action: transform", "", 1), "tail", false},
		{"preferred_terminal_breaks_cycle", strings.Replace(lateEntryOpaqueYAML, "[final, work]", "[tail, final, work]", 1), "tail", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := validatedFixture(t, tc.body, tc.name)
			_, decline := mapWorkflowStartState(def, tc.entry, nil)
			if (decline != nil) != tc.late {
				t.Fatalf("entry %q decline=%v want late=%v", tc.entry, decline, tc.late)
			}
			if tc.late && !strings.Contains(decline.Message, "non-work entry") {
				t.Errorf("missing late cause: %v", decline)
			}
		})
	}
}

// lateEntryOpaqueRewrittenYAML is the VALID rewrite of the late_initial intent:
// Initial IS the trailing non-work state, and the states it strands are gone.
// The old fixture reached that shape by mutating Initial AFTER validation; the
// validator rejects the result (orphan state "before" is not reachable from
// initial state "tail"), so a mutating fixture can no longer express it. This
// declaration keeps the rule-3-declines-on-a-late-initial case in the suite
// while every definition that reaches the mapping is validated.
const lateEntryOpaqueRewrittenYAML = `
process: {name: opaque}
initial: tail
states:
 - {name: work, executor_action: transform}
 - {name: tail}
 - {name: review}
 - {name: final, terminal: true, terminal_kind: success}
transitions:
 - {from: tail, to: [review, work]}
 - {from: review, to: [final, work]}
`

// TestMapWorkflowStartState_LateEntryMalformedFixturesAreRejected is the AC 4
// arm that replaces the five MALFORMED boundary fixtures. Each one used to be
// built by mutating a *ProcessDefinition returned by ParseAndValidate and fed
// to the mapping anyway — the exact hole this change closes. Under the
// validated carrier that is impossible, so each is now asserted at the
// CONSTRUCTOR: the YAML cannot become a definition at all, with the validator's
// own diagnostic. That is a stronger statement than "the mapping happened to
// answer correctly": the input can never reach the mapping.
func TestMapWorkflowStartState_LateEntryMalformedFixturesAreRejected(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "cycle",
			body:    strings.Replace(lateEntryOpaqueYAML, "[final, work]", "[tail]", 1),
			wantErr: `orphan state "final" is not reachable`,
		},
		{
			name:    "dead_end",
			body:    strings.Replace(lateEntryOpaqueYAML, "\n - {from: tail, to: [review, work]}", "", 1),
			wantErr: `orphan state "review" is not reachable`,
		},
		{
			name:    "missing_target",
			body:    strings.Replace(lateEntryOpaqueYAML, "[review, work]", "[missing]", 1),
			wantErr: `transition to undeclared state "missing"`,
		},
		{
			name:    "no_terminal",
			body:    strings.Replace(lateEntryOpaqueYAML, " - {name: final, terminal: true, terminal_kind: success}\n", "", 1),
			wantErr: "no terminal state declared",
		},
		{
			name:    "late_initial",
			body:    strings.Replace(lateEntryOpaqueYAML, "initial: before", "initial: tail", 1),
			wantErr: `orphan state "before" is not reachable from initial state "tail"`,
		},
		{
			name:    "missing_initial",
			body:    strings.Replace(lateEntryOpaqueYAML, "initial: before", "initial: missing", 1),
			wantErr: `initial state "missing" is not declared`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def, err := service.ParseValidatedProcess([]byte(tc.body), tc.name)
			if err == nil {
				t.Fatalf("ParseValidatedProcess accepted a malformed definition (carrier %p); it must be rejected so it can never reach the mapping", def)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestMapWorkflowStartState_LateEntryBoundaryConditions keeps the boundary
// fixtures whose definitions are VALID, plus the valid late-initial rewrite.
// Each body is declared and validated, never mutated after validation.
func TestMapWorkflowStartState_LateEntryBoundaryConditions(t *testing.T) {
	t.Parallel()
	terminalActionBody := strings.Replace(lateEntryOpaqueYAML,
		"{name: final, terminal: true, terminal_kind: success}",
		"{name: final, terminal: true, terminal_kind: success, executor_action: transform}", 1)

	for _, tc := range []struct {
		name    string
		body    string
		entry   string
		refused bool
	}{
		// A terminal state made to look like work is still refused: terminality
		// wins over executor_action, and the validator accepts this definition.
		{"terminal_action_still_refused", terminalActionBody, "final", true},
		// The unmodified opaque graph: an unowned status that names no state falls
		// through to the usable initial state, so this dispatch PROCEEDS. (The
		// definition is valid; the fixture pins the fallback, not a refusal.)
		{"owned_nonmatch_initial", lateEntryOpaqueYAML, "needs_design", false},
		// The rewritten late-initial intent (see the const doc).
		{"late_initial_rewritten", lateEntryOpaqueRewrittenYAML, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := validatedFixture(t, tc.body, tc.name)
			_, decline := mapWorkflowStartState(def, tc.entry, nil)
			if (decline != nil) != tc.refused {
				t.Fatalf("decline=%v want refused=%v", decline, tc.refused)
			}
		})
	}
	if _, decline := mapWorkflowStartState(nil, "", nil); decline == nil {
		t.Fatal("nil definition admitted")
	}
	// Any package can write a zero-value carrier. It wraps no definition and
	// must decline like a nil one rather than dereference nil.
	if _, decline := mapWorkflowStartState(&service.ValidatedProcessDefinition{}, "todo", nil); decline == nil ||
		decline.Details[daemonproto.DeclineReasonDetailKey] != daemonproto.DeclineReasonWorkflowUnresolved {
		t.Fatalf("zero-value carrier: decline=%v, want a workflow_unresolved decline", decline)
	}
}
