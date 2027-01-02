package workflowstate

const pluginTests = "plugins/weft-local/pluginserver/"
const runtimeTests = "plugins/weft-local/internal/runtimeinit/"

// Cases returns independently allocated fixtures, including all nested slices
// and pointer values. Editing a fixture must never affect a subsequent run.
func Cases() []Case {
	return append(append(append(append(startCases(), entryCases()...), dependencyCases()...), completionCases()...), releaseAdmissionCases()...)
}

func stock() DefinitionRef         { return DefinitionRef{Canonical: "software-engineering"} }
func stringValue(s string) *string { return &s }
func explicit(s string) From       { return From{Present: true, Value: stringValue(s)} }

func startCase(id, source string, def DefinitionRef, stored, status string, recorded *string, state, via, reason string) Case {
	requested := def.Canonical
	if requested == "" {
		requested = "default"
	}
	name := def.Canonical
	if def.Inline != nil {
		name = def.Inline.Name
	}
	want := Expectation{Result: Result{Status: stored}}
	if reason == "" {
		want.Result.StartState, want.Result.Source, want.Result.ProcessName = state, via, name
	} else {
		want.Result.Code, want.Result.ErrorKind, want.Result.Reason = "WORKFLOW_START_DECLINED", "workflow_start_declined", reason
		want.MessageContains = []string{name, status}
	}
	return Case{
		ID: id, Why: source, SourceTests: []string{source},
		Scenario: Scenario{Definition: def, RequestedProcess: requested, InitialStatus: stored, ReleaseStatus: "in_progress", Operations: []Operation{{Kind: "start", Status: status, RecordedState: recorded}}},
		Want:     []Expectation{want},
	}
}

func startCases() []Case {
	base := pluginTests + "bridge_workflow_start_state_test.go :: "
	late := pluginTests + "bridge_workflow_start_state_late_test.go :: "
	integration := pluginTests + "bridge_workflow_start_state_late_integration_test.go :: "
	cases := []Case{startCase("start-design", base+"TestMapWorkflowStartState_RealBundledSoftwareEngineering", stock(), "needs_design", "needs_design", nil, "needs_design", "status_match", "")}
	recovery := startCase("start-adhoc-review-crash-resume", pluginTests+"independent_design_dispatch_test.go :: TestAdhocReviewResumeCrashLimit/review-crash-repeat", stock(), "blocked", "blocked", nil, "design_ready", "provider_resume", "")
	recovery.Scenario.Operations[0].Producer = "adhoc_review_crash"
	cases = append(cases, recovery)
	for _, status := range []string{"verified", "reviewing", "completed", "cancelled"} {
		source := integration + "TestDaemonWorkflowStartState_LateStageDeclined/" + status
		if status == "completed" || status == "cancelled" {
			source = integration + "TestDaemonWorkflowStartState_TerminalAndRecordedControls/" + status
		}
		c := startCase("start-"+status, source, stock(), status, status, nil, "", "", "no_reachable_entry")
		c.Want[0].MessageContains = append(c.Want[0].MessageContains, `state "`+status+`"`, `task status "`+status+`"`)
		cases = append(cases, c)
	}
	recordedLate := startCase("start-recorded-late-refused", integration+"TestDaemonWorkflowStartState_TerminalAndRecordedControls/recorded_late_entry", stock(), "needs_design", "needs_design", stringValue("reviewing"), "", "", "no_reachable_entry")
	recordedLate.Want[0].MessageContains = append(recordedLate.Want[0].MessageContains, `state "reviewing"`, `task status "needs_design"`)
	recordedTerminal := startCase("start-recorded-terminal-refused", base+"TestMapWorkflowStartState_IndependentVocabulary/recorded_state naming a terminal state declines no_reachable_entry", independent(), "todo", "todo", stringValue("done"), "", "", "no_reachable_entry")
	recordedTerminal.Want[0].MessageContains = append(recordedTerminal.Want[0].MessageContains, "done")
	cases = append(cases,
		startCase("start-recorded-work-wins", late+"TestMapWorkflowStartState_LateEntryStockAndPrecedence/recorded_work_wins", stock(), "verified", "verified", stringValue("needs_design"), "needs_design", "recorded_state", ""),
		recordedLate,
		recordedTerminal,
		startCase("start-unknown-recorded-falls-through", late+"TestMapWorkflowStartState_LateEntryStockAndPrecedence/unknown_recorded_falls_through", stock(), "needs_design", "needs_design", stringValue("unknown"), "needs_design", "status_match", ""),
	)
	for _, row := range []struct{ id, source, status, recorded, state, via, reason string }{
		{"start-owned-nonmatch", "owned status naming no state falls back to initial", "todo", "", "queued", "initial", ""},
		{"start-definition-match", "status naming a state maps by definition lookup", "processing", "", "processing", "status_match", ""},
		{"start-recorded-precedence", "recorded state wins over status", "todo", "processing", "processing", "recorded_state", ""},
		{"start-empty-status", "present-but-empty status is the initial state, not an error", "", "", "queued", "initial", ""},
		{"start-unowned", "status the plugin does not own and the process does not recognise declines status_unowned", "not_a_real_status", "", "", "", "status_unowned"},
	} {
		var recorded *string
		if row.recorded != "" {
			recorded = stringValue(row.recorded)
		}
		cases = append(cases, startCase(row.id, base+"TestMapWorkflowStartState_IndependentVocabulary/"+row.source, independent(), "todo", row.status, recorded, row.state, row.via, row.reason))
	}
	terminal := DefinitionRef{Inline: &Definition{Name: "terminal-initial", Initial: "finished", States: []State{{Name: "finished", Terminal: true, TerminalKind: "success"}}}}
	resolved := DefinitionRef{Inline: &Definition{Name: "as-plugin-file-process", Initial: "needs_design", States: []State{{Name: "needs_design"}, {Name: "enrichment", Terminal: true, TerminalKind: "success"}}, Transitions: []Transition{{From: "needs_design", To: []string{"enrichment"}}}}}
	cases = append(cases,
		startCase("start-terminal-initial", base+"TestMapWorkflowStartState_TerminalInitialDeclines", terminal, "todo", "todo", nil, "", "", "no_reachable_entry"),
		startCase("start-resolved-process", pluginTests+"bridge_workflow_start_state_process_test.go :: TestDaemonDispatchMCP_WorkflowStartStateReportsTheResolvedProcess", resolved, "needs_design", "needs_design", nil, "needs_design", "status_match", ""),
	)
	return append(cases, opaqueCases()...)
}

func independent() DefinitionRef {
	return DefinitionRef{Inline: &Definition{
		Name: "example", Initial: "queued",
		States:               []State{{Name: "queued", Claimable: true, ClaimTarget: "processing"}, {Name: "processing"}, {Name: "done", Terminal: true, TerminalKind: "success"}, {Name: "failed"}, {Name: "cancelled", Terminal: true, TerminalKind: "failure"}},
		Transitions:          []Transition{{From: "queued", To: []string{"processing", "cancelled"}}, {From: "processing", To: []string{"done", "failed"}}, {From: "failed", To: []string{"queued"}}},
		UniversalTransitions: []string{"cancelled"},
	}}
}

func opaque() *Definition {
	return &Definition{Name: "opaque", Initial: "before",
		States:      []State{{Name: "before"}, {Name: "work", ExecutorAction: "transform"}, {Name: "tail"}, {Name: "review"}, {Name: "final", Terminal: true, TerminalKind: "success"}},
		Transitions: []Transition{{From: "before", To: []string{"work"}}, {From: "work", To: []string{"tail"}}, {From: "tail", To: []string{"review", "work"}}, {From: "review", To: []string{"final", "work"}}},
	}
}

func opaqueCases() []Case {
	var cases []Case
	for _, row := range []struct {
		id, source, entry string
		refused           bool
	}{
		{"backward-edge", "backward_edge_does_not_admit", "tail", true},
		{"precursor", "precursor_to_work", "before", false},
		{"work", "custom_work_unchanged", "work", false},
		{"terminal-preference", "preferred_terminal_wins", "review", true},
		{"swapped-targets", "swapped_continuation_reaches_work", "tail", false},
		{"universal-terminal", "universal_preferred_wins", "before", true},
		{"state-order", "state_declaration_order_irrelevant", "tail", true},
		{"no-work", "no_work_unchanged", "tail", false},
		{"cycle-terminal", "preferred_terminal_breaks_cycle", "tail", true},
	} {
		d := opaque()
		switch row.id {
		case "terminal-preference":
			d.Transitions[3].To = []string{"work", "final"}
		case "swapped-targets":
			d.Transitions[2].To = []string{"work", "review"}
		case "universal-terminal":
			d.UniversalTransitions = []string{"final"}
		case "state-order":
			d.States[0], d.States[1] = d.States[1], d.States[0]
		case "no-work":
			d.States[1].ExecutorAction = ""
		case "cycle-terminal":
			d.Transitions[3].To = []string{"tail", "final", "work"}
		}
		reason := ""
		if row.refused {
			reason = "no_reachable_entry"
		}
		c := startCase("start-opaque-"+row.id, pluginTests+"bridge_workflow_start_state_late_test.go :: TestMapWorkflowStartState_LateEntryOpaqueContinuation/"+row.source, DefinitionRef{Inline: d}, "todo", row.entry, nil, row.entry, "status_match", reason)
		if row.refused {
			c.Want[0].MessageContains = append(c.Want[0].MessageContains, "non-work entry")
		}
		cases = append(cases, c)
	}
	return cases
}
