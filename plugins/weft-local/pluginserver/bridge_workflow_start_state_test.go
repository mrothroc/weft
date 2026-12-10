package pluginserver

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

// validatedFixture parses fixture YAML into the validated carrier the mapping
// accepts. Every fixture reaches the mapping through the SAME validating
// constructor the lookup's loader path validates with; no test can hand-build a
// definition, which is the point of the type.
func validatedFixture(t *testing.T, yaml, name string) *service.ValidatedProcessDefinition {
	t.Helper()
	def, err := service.ParseValidatedProcess([]byte(yaml), name)
	if err != nil {
		t.Fatalf("parse %s definition: %v", name, err)
	}
	return def
}

// independentVocabularyYAML is the shape of
// examples/weft-example/workflows/example.yaml (verified at source): states
// queued / processing / done / failed / cancelled, initial: queued, done and
// cancelled terminal. Its state names were authored independently of the
// status-to-start-state mapping — NOTHING here is an SDLC status except when a
// test deliberately passes one in.
const independentVocabularyYAML = `
process:
  name: example
  version: "1.0"
  description: "Simple 3-state processing workflow"

states:
  - name: queued
    claimable: true
    claim_target: processing
  - name: processing
  - name: done
    terminal: true
    terminal_kind: success
    terminal_order: 0
  - name: failed
  - name: cancelled
    terminal: true
    terminal_kind: failure
    terminal_order: 0

initial: queued

transitions:
  - from: queued
    to: [processing, cancelled]
  - from: processing
    to: [done, failed]
  - from: failed
    to: [queued]

universal_transitions: [cancelled]
`

func independentVocabularyDefinition(t *testing.T) *service.ValidatedProcessDefinition {
	t.Helper()
	return validatedFixture(t, independentVocabularyYAML, "independent-vocabulary")
}

// TestMapWorkflowStartState_IndependentVocabulary is the AC1 proof: the mapping
// reads state names out of whatever the RESOLVED definition declares. A process
// whose vocabulary is disjoint from the SDLC statuses (except where a test
// feeds a real status in deliberately) must map by definition lookup alone —
// there is no status table, no name switch, no SDLC status list in the mapping.
func TestMapWorkflowStartState_IndependentVocabulary(t *testing.T) {
	t.Parallel()
	def := independentVocabularyDefinition(t)

	t.Run("owned status naming no state falls back to initial", func(t *testing.T) {
		// "todo" is a REAL SDLC status, but the definition declares no state
		// by that name. This is the legitimate custom-workflow case: the plugin
		// owns the status, so it answers with the definition's initial state
		// rather than declining.
		got, decline := mapWorkflowStartState(def, "todo", nil)
		if decline != nil {
			t.Fatalf("decline = %v, want a mapped answer", decline)
		}
		if got.StartState != "queued" {
			t.Errorf("StartState = %q, want %q (the definition's initial state)", got.StartState, "queued")
		}
		if got.Source != daemonproto.WorkflowStartSourceInitial {
			t.Errorf("Source = %q, want %q", got.Source, daemonproto.WorkflowStartSourceInitial)
		}
	})

	t.Run("status naming a state maps by definition lookup", func(t *testing.T) {
		// "processing" is NOT an SDLC status. It is a state name in this
		// definition, and that alone is why it maps — rule 2 is a
		// def.States lookup, not a status whitelist.
		got, decline := mapWorkflowStartState(def, "processing", nil)
		if decline != nil {
			t.Fatalf("decline = %v, want a mapped answer", decline)
		}
		if got.StartState != "processing" {
			t.Errorf("StartState = %q, want %q", got.StartState, "processing")
		}
		if got.Source != daemonproto.WorkflowStartSourceStatusMatch {
			t.Errorf("Source = %q, want %q", got.Source, daemonproto.WorkflowStartSourceStatusMatch)
		}
	})

	t.Run("status naming a terminal state declines no_reachable_entry", func(t *testing.T) {
		got, decline := mapWorkflowStartState(def, "done", nil)
		if decline == nil {
			t.Fatalf("decline = nil, want a no_reachable_entry decline (got %+v)", got)
		}
		if decline.Code != daemonproto.CodeWorkflowStartDeclined {
			t.Errorf("Code = %q, want %q", decline.Code, daemonproto.CodeWorkflowStartDeclined)
		}
		if kind, _ := decline.Details[daemonproto.ErrorKindDetailKey].(string); kind != daemonproto.ErrorKindWorkflowStartDeclined {
			t.Errorf("error_kind = %q, want %q", kind, daemonproto.ErrorKindWorkflowStartDeclined)
		}
		if reason, _ := decline.Details[daemonproto.DeclineReasonDetailKey].(string); reason != daemonproto.DeclineReasonNoReachableEntry {
			t.Errorf("reason = %q, want %q", reason, daemonproto.DeclineReasonNoReachableEntry)
		}
	})

	t.Run("recorded_state naming a terminal state declines no_reachable_entry", func(t *testing.T) {
		// The ruling does not distinguish the two carriers: a recorded state
		// that names a terminal state is equally not a meaningful place to
		// start, so it declines rather than winning by name alone.
		recorded := "done"
		got, decline := mapWorkflowStartState(def, "todo", &recorded)
		if decline == nil {
			t.Fatalf("decline = nil, want a no_reachable_entry decline (got %+v)", got)
		}
		if decline.Code != daemonproto.CodeWorkflowStartDeclined {
			t.Errorf("Code = %q, want %q", decline.Code, daemonproto.CodeWorkflowStartDeclined)
		}
		if kind, _ := decline.Details[daemonproto.ErrorKindDetailKey].(string); kind != daemonproto.ErrorKindWorkflowStartDeclined {
			t.Errorf("error_kind = %q, want %q", kind, daemonproto.ErrorKindWorkflowStartDeclined)
		}
		if reason, _ := decline.Details[daemonproto.DeclineReasonDetailKey].(string); reason != daemonproto.DeclineReasonNoReachableEntry {
			t.Errorf("reason = %q, want %q", reason, daemonproto.DeclineReasonNoReachableEntry)
		}
	})

	t.Run("recorded state wins over status", func(t *testing.T) {
		recorded := "processing"
		got, decline := mapWorkflowStartState(def, "todo", &recorded)
		if decline != nil {
			t.Fatalf("decline = %v, want a mapped answer", decline)
		}
		if got.StartState != "processing" {
			t.Errorf("StartState = %q, want %q", got.StartState, "processing")
		}
		if got.Source != daemonproto.WorkflowStartSourceRecordedState {
			t.Errorf("Source = %q, want %q", got.Source, daemonproto.WorkflowStartSourceRecordedState)
		}
	})

	t.Run("present-but-empty status is the initial state, not an error", func(t *testing.T) {
		got, decline := mapWorkflowStartState(def, "", nil)
		if decline != nil {
			t.Fatalf("decline = %v, want a mapped answer", decline)
		}
		if got.StartState != "queued" {
			t.Errorf("StartState = %q, want %q", got.StartState, "queued")
		}
		if got.Source != daemonproto.WorkflowStartSourceInitial {
			t.Errorf("Source = %q, want %q", got.Source, daemonproto.WorkflowStartSourceInitial)
		}
	})

	t.Run("status the plugin does not own and the process does not recognise declines status_unowned", func(t *testing.T) {
		got, decline := mapWorkflowStartState(def, "not_a_real_status", nil)
		if decline == nil {
			t.Fatalf("decline = nil, want a status_unowned decline (got %+v)", got)
		}
		if decline.Code != daemonproto.CodeWorkflowStartDeclined {
			t.Errorf("Code = %q, want %q", decline.Code, daemonproto.CodeWorkflowStartDeclined)
		}
		if kind, _ := decline.Details[daemonproto.ErrorKindDetailKey].(string); kind != daemonproto.ErrorKindWorkflowStartDeclined {
			t.Errorf("error_kind = %q, want %q", kind, daemonproto.ErrorKindWorkflowStartDeclined)
		}
		if reason, _ := decline.Details[daemonproto.DeclineReasonDetailKey].(string); reason != daemonproto.DeclineReasonStatusUnowned {
			t.Errorf("reason = %q, want %q", reason, daemonproto.DeclineReasonStatusUnowned)
		}
	})
	t.Run("a nil definition declines workflow_unresolved", func(t *testing.T) {
		// The handler already declines workflow_unresolved before reaching the
		// mapping, but the mapping is total: it must never panic on a nil
		// definition and must return the same distinguishable reason.
		got, decline := mapWorkflowStartState(nil, "todo", nil)
		if decline == nil {
			t.Fatalf("decline = nil, want workflow_unresolved (got %+v)", got)
		}
		if kind, _ := decline.Details[daemonproto.ErrorKindDetailKey].(string); kind != daemonproto.ErrorKindWorkflowStartDeclined {
			t.Errorf("error_kind = %q, want %q", kind, daemonproto.ErrorKindWorkflowStartDeclined)
		}
		if reason, _ := decline.Details[daemonproto.DeclineReasonDetailKey].(string); reason != daemonproto.DeclineReasonWorkflowUnresolved {
			t.Errorf("reason = %q, want %q", reason, daemonproto.DeclineReasonWorkflowUnresolved)
		}
	})
}

// terminalInitialYAML is a definition whose INITIAL state is itself terminal.
// ParseAndValidate accepts it (a terminal initial is legal), but rule 3 has no
// meaningful entry to fall back to: starting the workflow at a terminal state
// would not enter it.
const terminalInitialYAML = `
process:
  name: terminal-initial
  version: "1.0"
  description: "A definition whose only (initial) state is terminal"

states:
  - name: finished
    terminal: true
    terminal_kind: success
    terminal_order: 0

initial: finished

transitions: []
`

// TestMapWorkflowStartState_TerminalInitialDeclines is the edge case the ruling
// forces: when def.Initial is itself terminal (or unreachable), rule 3 has no
// meaningful answer either. Returning the initial state would hand the worker a
// state it must refuse, so the mapping declines instead.
func TestMapWorkflowStartState_TerminalInitialDeclines(t *testing.T) {
	t.Parallel()
	def := validatedFixture(t, terminalInitialYAML, "terminal-initial")

	// An owned status naming no state would normally fall back to def.Initial;
	// here that fallback is refused.
	got, decline := mapWorkflowStartState(def, "todo", nil)
	if decline == nil {
		t.Fatalf("decline = nil, want a no_reachable_entry decline (got %+v)", got)
	}
	if decline.Code != daemonproto.CodeWorkflowStartDeclined {
		t.Errorf("Code = %q, want %q", decline.Code, daemonproto.CodeWorkflowStartDeclined)
	}
	if kind, _ := decline.Details[daemonproto.ErrorKindDetailKey].(string); kind != daemonproto.ErrorKindWorkflowStartDeclined {
		t.Errorf("error_kind = %q, want %q", kind, daemonproto.ErrorKindWorkflowStartDeclined)
	}
	if reason, _ := decline.Details[daemonproto.DeclineReasonDetailKey].(string); reason != daemonproto.DeclineReasonNoReachableEntry {
		t.Errorf("reason = %q, want %q", reason, daemonproto.DeclineReasonNoReachableEntry)
	}
}

// TestMapWorkflowStartState_RealBundledSoftwareEngineering is the AC3 proof:
// the design-stage path against the REAL bundled definition, loaded the way the
// lookup loads it. A status of needs_design must name the needs_design state
// and that state must still carry its design prompt template.
func TestMapWorkflowStartState_RealBundledSoftwareEngineering(t *testing.T) {
	t.Parallel()
	bundled, err := workflows.Bundled()
	if err != nil {
		t.Fatalf("workflows.Bundled: %v", err)
	}
	def, err := service.LoadValidatedProcess(context.Background(), "",
		model.TaskProcessName, coreprocess.NewProcessProviderFromMap(bundled))
	if err != nil {
		t.Fatalf("load bundled %q definition: %v", model.TaskProcessName, err)
	}

	got, decline := mapWorkflowStartState(def, string(model.TaskStatusNeedsDesign), nil)
	if decline != nil {
		t.Fatalf("decline = %v, want a mapped answer for needs_design", decline)
	}
	if got.StartState != string(model.TaskStatusNeedsDesign) {
		t.Errorf("StartState = %q, want %q", got.StartState, model.TaskStatusNeedsDesign)
	}
	if got.Source != daemonproto.WorkflowStartSourceStatusMatch {
		t.Errorf("Source = %q, want %q", got.Source, daemonproto.WorkflowStartSourceStatusMatch)
	}

	state, ok := def.State(string(model.TaskStatusNeedsDesign))
	if !ok {
		t.Fatalf("bundled definition declares no %q state", model.TaskStatusNeedsDesign)
	}
	if state.PromptTemplate == "" {
		t.Fatal("the needs_design state lost its prompt_template; the design prompt is no longer attached")
	}
}

func TestMapWorkflowStartState_PublicStatusCoverage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	def := validatedFixture(t, string(workflows.MustRead("software-engineering")), "software-engineering")
	for _, status := range model.TaskStatuses() {
		t.Run(status, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			state, ok := def.State(status)
			if !ok {
				t.Fatalf("public status %q lost its canonical mapping state", status)
			}
			result, decline := mapWorkflowStartState(def, status, nil)
			// Preserve ADR 0015's deliberate terminal/late-observation refusals.
			refused := state.Terminal || status == "verified" || status == "reviewing"
			if refused {
				if decline == nil || decline.Code != daemonproto.CodeWorkflowStartDeclined {
					t.Fatalf("late/terminal status silently admitted: %+v %v", result, decline)
				}
				return
			}
			if decline != nil || result.StartState != status || result.Source != daemonproto.WorkflowStartSourceStatusMatch {
				t.Fatalf("public status mapping changed: %+v %v", result, decline)
			}
		})
	}
}
