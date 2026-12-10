package workflowstate

// Completion cases describe the operation contract, not an implementation of it.
func completionDefinition(source string, targets ...string) DefinitionRef {
	return DefinitionRef{Inline: &Definition{Name: "delivery", Initial: "queued",
		States: []State{
			{Name: "queued", Claimable: true, ClaimTarget: source}, {Name: source, ExecutorAction: "implement"},
			{Name: "checking", StorageProjection: "reviewing"}, {Name: "parked", StorageProjection: "waiting_for_human"},
			{Name: "delivered", Terminal: true, TerminalKind: "success", TerminalOrder: 9},
			{Name: "shipped", Terminal: true, TerminalKind: "success", TerminalOrder: 1},
			{Name: "aborted", Terminal: true, TerminalKind: "failure"},
		},
		Transitions: []Transition{{From: "queued", To: []string{source, "checking", "parked", "delivered", "shipped", "aborted"}}, {From: source, To: targets}, {From: "checking", To: []string{"shipped"}}},
	}}
}

func completionCase(id string, def DefinitionRef, source string, target *string, status, reason string, candidates, entries []string) Case {
	name := def.Canonical
	if def.Inline != nil {
		name = def.Inline.Name
	}
	if def.ProjectCopy != nil {
		name = def.ProjectCopy.Name
	}
	effects := &CompletionEffects{HistoryDelta: 1, WorkDelta: 1, CounterDelta: 1, Completed: true}
	want := Expectation{Result: Result{Status: status, ProcessName: name, Completion: effects}}
	if reason != "" {
		want.Result.Code = "INVALID_PARAMS"
		want.Result.ErrorKind = "completion_refused"
		want.Result.Reason = reason
		want.Result.Status = source
		want.Result.Owner = "owner"
		effects.HistoryDelta, effects.WorkDelta, effects.CounterDelta = 0, 0, 0
		effects.Completed = false
		effects.Unchanged = true
		effects.Candidates = candidates
		effects.LegalEntryStates = entries
		want.MessageContains = []string{name, source}
	}
	want.Result.RecordedState = want.Result.Status
	return Case{ID: id, Why: "Complete resolves only legal success terminals and preserves the SDLC operation contract",
		SourceTests: []string{pluginTests + "workflowstate_conformance_test.go :: TestWeftLocalWorkflowStateConformance/" + id},
		Scenario:    Scenario{Definition: def, InitialStatus: source, Claimed: true, Operations: []Operation{{Kind: "complete", TargetStatus: target}}}, Want: []Expectation{want}}
}

func completionCases() []Case {
	var cases []Case
	for _, source := range []string{"claimed", "in_progress"} {
		suffix := "claimed"
		if source == "in_progress" {
			suffix = "in-progress"
		}
		cases = append(cases, completionCase("complete-stock-"+suffix, stock(), source, nil, "completed", "", nil, nil))
		copy := DefinitionRef{ProjectCopy: &CanonicalProjectCopy{Canonical: "software-engineering", Name: "stage-copy", Execution: map[string]ExecutionSettings{"in_progress": {Engine: "codex", Model: "fixture-model", Options: map[string]string{"reasoning_effort": "high"}}}}}
		cases = append(cases, completionCase("complete-copy-stage-"+suffix, copy, source, nil, "completed", "", nil, nil))
	}
	cases = append(cases,
		completionCase("complete-custom-claimed", completionDefinition("claimed", "delivered"), "claimed", nil, "delivered", "", nil, nil),
		completionCase("complete-custom-processing", completionDefinition("processing", "shipped"), "processing", nil, "shipped", "", nil, nil),
		completionCase("complete-failure-only", completionDefinition("processing", "aborted"), "processing", nil, "", "no_legal_success_terminal", nil, []string{"processing"}),
		completionCase("complete-no-direct-success", completionDefinition("processing", "checking"), "processing", nil, "", "no_legal_success_terminal", nil, []string{"processing"}),
		completionCase("complete-ambiguous", completionDefinition("processing", "shipped", "aborted", "delivered"), "processing", nil, "", "ambiguous_success_terminal", []string{"delivered", "shipped"}, []string{"processing"}),
	)
	for _, target := range []string{"delivered", "shipped"} {
		cases = append(cases, completionCase("complete-select-"+target, completionDefinition("processing", "shipped", "delivered"), "processing", stringValue(target), target, "", nil, nil))
	}
	for _, row := range []struct{ suffix, target string }{{"failure", "aborted"}, {"nonterminal", "checking"}, {"unknown", "unknown"}, {"unreachable", "shipped"}} {
		cases = append(cases, completionCase("complete-invalid-"+row.suffix, completionDefinition("processing", "delivered", "aborted"), "processing", stringValue(row.target), "", "invalid_completion_target", []string{"delivered"}, []string{"processing"}))
	}
	advice := completionCase("complete-custom-entry-advice", completionDefinition("processing", "shipped"), "parked", nil, "", "invalid_completion_source", nil, []string{"processing"})
	advice.Want[0].MessageContains = append(advice.Want[0].MessageContains, "processing")
	cases = append(cases, advice, completionCase("complete-unknown-source", completionDefinition("processing", "shipped"), "unknown", nil, "", "unknown_completion_source", nil, []string{"processing"}))
	for _, variant := range []string{"missing-work", "projected-work", "failure-completed", "extra-success"} {
		def := completionDefinition("claimed", "checking")
		def.Inline.States = append(def.Inline.States, State{Name: "completed", Terminal: true, TerminalKind: "success"})
		def.Inline.Transitions[0].To = append(def.Inline.Transitions[0].To, "completed")
		if variant != "missing-work" {
			state := State{Name: "in_progress"}
			if variant == "projected-work" {
				// Routes cannot use public status names. A projected work route
				// does not supply the literal in_progress role of the stock shape.
				state.Name = "implement_route"
				state.StatusProjection = "in_progress"
			}
			def.Inline.States = append(def.Inline.States, state)
			def.Inline.Transitions[0].To = append(def.Inline.Transitions[0].To, state.Name)
		}
		reason := "no_legal_success_terminal"
		var candidates []string
		entries := []string{"claimed"}
		if variant == "failure-completed" {
			def.Inline.States[len(def.Inline.States)-2].TerminalKind = "failure"
			entries = append(entries, "in_progress")
		}
		if variant == "extra-success" {
			def.Inline.Transitions[1].To = []string{"shipped"}
			reason = "ambiguous_success_terminal"
			candidates = []string{"completed", "shipped"}
			entries = append(entries, "in_progress")
		}
		c := completionCase("complete-shape-"+variant, def, "claimed", nil, "", reason, candidates, entries)
		if variant == "extra-success" {
			for _, target := range []string{"completed", "shipped"} {
				c.Scenario.Operations = append(c.Scenario.Operations, Operation{Kind: "complete", TargetStatus: stringValue(target), FreshTask: true})
				c.Want = append(c.Want, Expectation{Result: Result{Status: target, ProcessName: "delivery", Completion: &CompletionEffects{HistoryDelta: 1, WorkDelta: 1, CounterDelta: 1, Completed: true}}})
			}
		}
		cases = append(cases, c)
	}
	for _, kind := range []string{"stock", "custom"} {
		for _, explicit := range []bool{false, true} {
			def := stock()
			source, target := "claimed", "completed"
			if kind == "custom" {
				def = completionDefinition("processing", "delivered", "shipped")
				source, target = "processing", "delivered"
			}
			suffix := "omitted"
			var requested *string
			if explicit {
				suffix = "equal"
				requested = stringValue(target)
			}
			c := completionCase("complete-retry-"+kind+"-"+suffix, def, source, stringValue(target), target, "", nil, nil)
			c.Scenario.Operations = append(c.Scenario.Operations, Operation{Kind: "complete", TargetStatus: requested})
			c.Want = append(c.Want, Expectation{Result: Result{Status: target, ProcessName: c.Want[0].Result.ProcessName, Completion: &CompletionEffects{Completed: true, Unchanged: true}}})
			cases = append(cases, c)
		}
	}
	for _, kind := range []string{"success", "failure"} {
		target := "shipped"
		if kind == "failure" {
			target = "aborted"
		}
		c := completionCase("complete-terminal-different-"+kind, completionDefinition("processing", "delivered", "shipped", "aborted"), "processing", stringValue("delivered"), "delivered", "", nil, nil)
		c.Scenario.Operations = append(c.Scenario.Operations, Operation{Kind: "complete", TargetStatus: stringValue(target)})
		c.Want = append(c.Want, Expectation{Result: Result{Code: "INVALID_PARAMS", ErrorKind: "completion_refused", Reason: "terminal_target_conflict", ProcessName: "delivery", Status: "delivered", Completion: &CompletionEffects{Completed: true, Unchanged: true, LegalEntryStates: []string{"processing"}}}, MessageContains: []string{"delivery", "delivered"}})
		cases = append(cases, c)
	}
	c := completionCase("complete-failure-terminal-retry", completionDefinition("processing", "aborted"), "aborted", nil, "", "no_legal_success_terminal", nil, []string{"processing"})
	c.Scenario.Operations = append(c.Scenario.Operations, Operation{Kind: "complete", TargetStatus: stringValue("aborted")})
	c.Want = append(c.Want, c.Want[0])
	cases = append(cases, c)
	for i := range cases {
		for j := range cases[i].Want {
			cases[i].Want[j].Result.RecordedState = cases[i].Want[j].Result.Status
		}
	}
	return cases
}
