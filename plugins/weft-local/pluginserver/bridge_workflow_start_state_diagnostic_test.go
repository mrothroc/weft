package pluginserver

import (
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// TestWorkflowStartStateDecline_DiagnosticNamesStatusProcessAndStates pins the
// actionable shape of the DECLINE diagnostic: a reader of a declined dispatch
// must be able to see (a) the offending status/state, (b) the process whose
// states were consulted, and (c) the states a dispatch could legally start at.
//
// It also pins the wire classification: the added prose must not have moved the
// decline into a different reason, so the Details reason value is asserted
// alongside the message.
func TestWorkflowStartStateDecline_DiagnosticNamesStatusProcessAndStates(t *testing.T) {
	t.Parallel()
	def := independentVocabularyDefinition(t)

	// The declared, non-terminal states of the independent-vocabulary
	// definition, sorted: failed, processing, queued. done and cancelled are
	// terminal and must NOT appear.
	const availableStates = "available start states: failed, processing, queued"

	// The fixture's YAML declares `process: name: example`, which wins over the
	// "independent-vocabulary" fallback name passed to ParseAndValidate, so the
	// process the decline must name is "example".
	if def.Name() != "example" {
		t.Fatalf("fixture process name = %q, want %q (the name the decline diagnostic must carry)", def.Name(), "example")
	}

	t.Run("status_unowned names the status, the process and the available states", func(t *testing.T) {
		_, decline := mapWorkflowStartState(def, "not_a_real_status", nil)
		if decline == nil {
			t.Fatal("decline = nil, want a status_unowned decline naming the status, process and available states")
		}

		if !strings.Contains(decline.Message, `"not_a_real_status"`) {
			t.Errorf("decline message is missing the offending status %q; full message: %s", `"not_a_real_status"`, decline.Message)
		}
		if !strings.Contains(decline.Message, `"example"`) {
			t.Errorf("decline message is missing the process name %q; full message: %s", `"example"`, decline.Message)
		}
		if !strings.Contains(decline.Message, availableStates) {
			t.Errorf("decline message is missing the available start states %q; full message: %s", availableStates, decline.Message)
		}

		if reason, _ := decline.Details[daemonproto.DeclineReasonDetailKey].(string); reason != daemonproto.DeclineReasonStatusUnowned {
			t.Errorf("reason = %q, want %q (the diagnostic change must not alter the wire classification)", reason, daemonproto.DeclineReasonStatusUnowned)
		}
	})

	t.Run("no_reachable_entry names the state, the process and the available states", func(t *testing.T) {
		_, decline := mapWorkflowStartState(def, "done", nil)
		if decline == nil {
			t.Fatal("decline = nil, want a no_reachable_entry decline naming the state, process and available states")
		}

		if !strings.Contains(decline.Message, `"done"`) {
			t.Errorf("decline message is missing the offending state %q; full message: %s", `"done"`, decline.Message)
		}
		if !strings.Contains(decline.Message, `"example"`) {
			t.Errorf("decline message is missing the process name %q; full message: %s", `"example"`, decline.Message)
		}
		if !strings.Contains(decline.Message, availableStates) {
			t.Errorf("decline message is missing the available start states %q; full message: %s", availableStates, decline.Message)
		}

		if reason, _ := decline.Details[daemonproto.DeclineReasonDetailKey].(string); reason != daemonproto.DeclineReasonNoReachableEntry {
			t.Errorf("reason = %q, want %q (the diagnostic change must not alter the wire classification)", reason, daemonproto.DeclineReasonNoReachableEntry)
		}
	})
}

// TestWorkflowStartStateDecline_RecordedStateArmStillNamesTheTaskStatus closes
// the gap the state-only message leaves on the REDISPATCH path: when the
// offending name arrived as a recorded_state, the task status is a different
// string, and a refusal naming only the state tells the reader nothing about
// what was dispatched. Both must appear.
func TestWorkflowStartStateDecline_RecordedStateArmStillNamesTheTaskStatus(t *testing.T) {
	t.Parallel()
	def := independentVocabularyDefinition(t)

	recorded := "done" // declared but terminal: not a usable entry
	_, decline := mapWorkflowStartState(def, "in_progress", &recorded)
	if decline == nil {
		t.Fatal("decline = nil, want a no_reachable_entry decline")
	}
	if !strings.Contains(decline.Message, `"done"`) {
		t.Errorf("decline message is missing the offending recorded state %q; full message: %s", "done", decline.Message)
	}
	if !strings.Contains(decline.Message, `task status "in_progress"`) {
		t.Errorf("decline message is missing the task status; the reader cannot tell what was dispatched. full message: %s", decline.Message)
	}
	if !strings.Contains(decline.Message, "available start states: failed, processing, queued") {
		t.Errorf("decline message is missing the available start states; full message: %s", decline.Message)
	}
	if reason, _ := decline.Details[daemonproto.DeclineReasonDetailKey].(string); reason != daemonproto.DeclineReasonNoReachableEntry {
		t.Errorf("reason = %q, want %q", reason, daemonproto.DeclineReasonNoReachableEntry)
	}
}

// TestWorkflowStartStateFailClosed_RefusesOnlyTheRightCondition is the AC2
// pair, asserted TOGETHER so neither arm can be read without the other. The
// over-refusal this release's own history is made of (ADR 0014) and the silent
// fallback it replaced are the two ways to fail, and one test that holds both
// is the only shape that shows a change moved one without moving the other.
func TestWorkflowStartStateFailClosed_RefusesOnlyTheRightCondition(t *testing.T) {
	t.Parallel()
	def := independentVocabularyDefinition(t)

	t.Run("the typo REFUSES", func(t *testing.T) {
		// "in_progres" is a misspelling of a real SDLC status. It names no
		// state, and it is not a status this plugin owns, so there is nothing
		// to map and nothing to silently fall back to.
		got, decline := mapWorkflowStartState(def, "in_progres", nil)
		if decline == nil {
			t.Fatalf("a typo'd status was accepted and mapped to %+v; the silent fallback is back", got)
		}
		if reason, _ := decline.Details[daemonproto.DeclineReasonDetailKey].(string); reason != daemonproto.DeclineReasonStatusUnowned {
			t.Errorf("reason = %q, want %q", reason, daemonproto.DeclineReasonStatusUnowned)
		}
	})

	t.Run("the legitimate custom-workflow dispatch PROCEEDS", func(t *testing.T) {
		// "in_progress" IS a status this plugin owns. The custom workflow
		// declares no state by that name -- which is normal, its vocabulary is
		// independent -- so the answer is the definition's initial state. A
		// refusal here is the ADR 0014 category error.
		got, decline := mapWorkflowStartState(def, "in_progress", nil)
		if decline != nil {
			t.Fatalf("a legitimate custom-workflow dispatch was REFUSED: %v\nthis is the over-refusal that broke seven tests and forced ADR 0014", decline)
		}
		if got.StartState != def.Initial() {
			t.Errorf("StartState = %q, want the definition initial %q", got.StartState, def.Initial())
		}
		if got.Source != daemonproto.WorkflowStartSourceInitial {
			t.Errorf("Source = %q, want %q", got.Source, daemonproto.WorkflowStartSourceInitial)
		}
	})
}

// TestAvailableEntryStates_EmptyRendersNone pins the "(none)" contract: a
// definition with no non-terminal declared states -- and a nil definition --
// render a literal "(none)" rather than an empty string, so a decline message
// never reads as truncated.
func TestAvailableEntryStates_EmptyRendersNone(t *testing.T) {
	t.Parallel()
	def := validatedFixture(t, terminalInitialYAML, "terminal-initial")
	if got := availableEntryStates(def); got != "(none)" {
		t.Errorf("availableEntryStates(terminal-initial) = %q, want %q", got, "(none)")
	}
	if got := availableEntryStates(nil); got != "(none)" {
		t.Errorf("availableEntryStates(nil) = %q, want %q", got, "(none)")
	}
}
