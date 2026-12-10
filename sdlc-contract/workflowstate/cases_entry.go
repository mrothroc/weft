package workflowstate

func entryCase(id, source string, def DefinitionRef, initial, release string) Case {
	return Case{ID: id, Why: source, SourceTests: []string{source}, Scenario: Scenario{Definition: def, RequestedProcess: def.Canonical, InitialStatus: initial, ReleaseStatus: release, Claimed: true}}
}

func addEntry(c *Case, producer, from, state, status, code string, counts *Counts, fragments ...string) {
	c.Scenario.Operations = append(c.Scenario.Operations, Operation{Kind: "entry", Producer: producer, From: explicit(from), State: state})
	w := Expectation{Result: Result{Code: code, Status: status, Owner: "owner"}, MessageContains: fragments}
	if producer != "service" && code == "" {
		w.Result.Echo = state
	}
	if counts != nil {
		w.CheckCounts, w.Result.Counts = true, *counts
	}
	c.Want = append(c.Want, w)
}

func approve(c *Case, status string) {
	c.Scenario.Operations = append(c.Scenario.Operations, Operation{Kind: "approve"})
	c.Want = append(c.Want, Expectation{Result: Result{Status: status, Owner: "owner"}})
}

func designPrefix(c *Case, producer string) {
	from := ""
	for _, state := range []string{"needs_design", "design_ready", "ready_for_implementation", "claimed"} {
		addEntry(c, producer, from, state, state, "", nil)
		from = state
	}
}

func entryCases() []Case {
	bridge := pluginTests + "bridge_workflow_state_test.go :: "
	design := entryCase("design-run-no-approval", bridge+"TestWorkflowState_DesignOriginNoApproval_DaemonRun", stock(), "needs_design", "in_progress")
	addEntry(&design, "worker", "", "needs_design", "needs_design", "", nil)
	design.Scenario.Operations = append(design.Scenario.Operations, Operation{Kind: "progress", Producer: "worker"})
	design.Want = append(design.Want, Expectation{Result: Result{Status: "needs_design", Owner: "owner"}})
	cases := []Case{design}
	for _, row := range []struct {
		id, source, producer string
		approved, retry      bool
	}{
		{"implementation-no-approval", "TestWorkflowState_ImplementationEntryWithoutApprovalRefused", "worker", false, false},
		{"implementation-approved", "TestWorkflowState_ApprovedReviewProceeds", "worker", true, false},
		{"lifecycle-approval-pair", "TestWorkflowState_LifecycleProducerEnforcesApproval", "lifecycle", false, true},
	} {
		c := entryCase(row.id, bridge+row.source, stock(), "needs_design", "in_progress")
		designPrefix(&c, row.producer)
		if row.approved {
			approve(&c, "claimed")
		}
		if row.approved {
			addEntry(&c, row.producer, "claimed", "in_progress", "in_progress", "", nil)
		} else {
			addEntry(&c, row.producer, "claimed", "in_progress", "claimed", "REPORT_REFUSED", nil, "approved design")
		}
		if row.retry {
			approve(&c, "claimed")
			addEntry(&c, row.producer, "claimed", "in_progress", "in_progress", "", nil)
		}
		cases = append(cases, c)
	}
	for _, approved := range []bool{false, true} {
		id, test := "entry-audited-clear-refused", "TestApprovedDesignIfRequired_AuditedClearUpdateRefused"
		if approved {
			id, test = "entry-audited-clear-approved", "TestApprovedDesignIfRequired_AuditedClearApprovedReviewProceeds"
		}
		c := entryCase(id, runtimeTests+"preconditions_integration_test.go :: "+test, stock(), "needs_design", "in_progress")
		c.SourceTests = append(c.SourceTests, bridge+"TestWorkflowState_LifecycleProducerEnforcesApproval")
		c.Scenario.AuditedClear = true
		if approved {
			approve(&c, "claimed")
			addEntry(&c, "lifecycle", "claimed", "in_progress", "in_progress", "", nil)
		} else {
			c.SourceTests = append(c.SourceTests, runtimeTests+"preconditions_design_clear_test.go :: TestApprovedDesignIfRequired_AuditEvidence/transition-clear-oldest-first")
			addEntry(&c, "lifecycle", "claimed", "in_progress", "claimed", "REPORT_REFUSED", nil, "approved design", "audited design clear", "handoff", "designs review", "audited operator override approval")
		}
		cases = append(cases, c)
	}
	cases = append(cases, serviceCases()...)
	for _, producer := range []string{"worker", "lifecycle"} {
		for _, shape := range []string{"missing", "null"} {
			c := entryCase("from-"+shape+"-"+producer, pluginTests+"bridge_workflow_state_params_test.go :: TestWorkflowStateRequiresExplicitFrom/"+shape+" from/"+producer, stock(), "todo", "in_progress")
			addEntry(&c, producer, "", "in_progress", "claimed", "INVALID_PARAMS", nil, "requires from")
			c.Scenario.Operations[0].From = From{Present: shape == "null"}
			cases = append(cases, c)
		}
	}
	return cases
}

func customEntry() DefinitionRef {
	return DefinitionRef{Inline: &Definition{Name: "custom-entry", Initial: "prepared",
		States:        []State{{Name: "prepared"}, {Name: "working", ExecutorAction: "execute"}, {Name: "checked", Terminal: true, TerminalKind: "success"}},
		Transitions:   []Transition{{From: "prepared", To: []string{"working"}}, {From: "working", To: []string{"checked"}}},
		Preconditions: []Binding{{From: "prepared", To: "working", Check: "release_in_progress"}},
	}}
}

func serviceCases() []Case {
	file := runtimeTests + "preconditions_workflow_entry_test.go :: "
	var cases []Case
	for _, edge := range [][2]string{{"unknown", "working"}, {"checked", "working"}, {"working", "prepared"}} {
		c := entryCase("entry-undeclared-"+edge[0]+"-"+edge[1], file+"TestWorkflowState_UndeclaredExecutionEdgeRefused/"+edge[0]+"_"+edge[1], customEntry(), "todo", "planned")
		addEntry(&c, "service", edge[0], edge[1], "claimed", "INVALID", &Counts{}, "undeclared workflow edge")
		cases = append(cases, c)
	}
	c := entryCase("entry-declared-predicate-once", file+"TestWorkflowState_CustomExecutionPreconditionRefuses", customEntry(), "todo", "planned")
	addEntry(&c, "service", "", "prepared", "claimed", "", &Counts{})
	addEntry(&c, "service", "prepared", "working", "claimed", "INVALID", &Counts{Execution: 1, Release: 1}, `still in "planned"`)
	cases = append(cases, c)
	def := customEntry()
	def.Inline.States = append(def.Inline.States[:2], State{Name: "polished", ExecutorAction: "transform"}, def.Inline.States[2])
	def.Inline.Transitions[1].To = []string{"polished"}
	def.Inline.Transitions = append(def.Inline.Transitions, Transition{From: "polished", To: []string{"checked"}})
	def.Inline.Preconditions = append(def.Inline.Preconditions, Binding{From: "working", To: "polished", Check: "approved_design_if_required"})
	c = entryCase("entry-declared-storage-noop", file+"TestWorkflowState_ExecutionPreconditionsAcrossStorageNoop", def, "needs_design", "in_progress")
	c.Scenario.DesignHistory = true
	addEntry(&c, "service", "prepared", "working", "in_progress", "", &Counts{Execution: 1, Release: 1})
	addEntry(&c, "service", "working", "polished", "in_progress", "INVALID", &Counts{Execution: 1, Design: 1}, "approved design")
	approve(&c, "in_progress")
	addEntry(&c, "service", "working", "polished", "in_progress", "", &Counts{Execution: 1, Design: 1})
	cases = append(cases, c)
	for _, from := range []string{"", "claimed"} {
		id, count := "entry-stock-empty-from", Counts{Storage: 1, Release: 1, Design: 1}
		if from != "" {
			id, count = "entry-stock-explicit-from", Counts{Execution: 1, Release: 1, Design: 1}
		}
		c = entryCase(id, file+"TestWorkflowState_StockEntryEvaluatesOnce/from_"+from, stock(), "todo", "in_progress")
		addEntry(&c, "service", from, "in_progress", "in_progress", "", &count)
		addEntry(&c, "service", "", "in_progress", "in_progress", "", &Counts{})
		cases = append(cases, c)
	}
	def = customEntry()
	def.Inline.Transitions[1].To = []string{"working", "checked"}
	def.Inline.Preconditions = append(def.Inline.Preconditions, Binding{From: "working", To: "working", Check: "release_in_progress"})
	c = entryCase("entry-self-loop-once", file+"TestWorkflowState_ExplicitSelfLoopEvaluatesOnce", def, "todo", "in_progress")
	addEntry(&c, "service", "prepared", "working", "in_progress", "", &Counts{Execution: 1, Release: 1})
	addEntry(&c, "service", "working", "working", "in_progress", "", &Counts{Execution: 1, Release: 1})
	cases = append(cases, c)
	c = entryCase("entry-direct-update-then-start", "plugins/weft-local/task_workflow_state_test.go :: TestBootstrapWorkflowStateAndDirectUpdate", stock(), "todo", "in_progress")
	c.Scenario.Operations = []Operation{{Kind: "transition", State: "in_progress"}}
	c.Want = []Expectation{{Result: Result{Status: "in_progress", Owner: "owner", Counts: Counts{Storage: 1, Release: 1, Design: 1}}, CheckCounts: true}}
	addEntry(&c, "service", "", "in_progress", "in_progress", "", &Counts{})
	cases = append(cases, c)
	for _, action := range []string{"execute", "implement"} {
		def = DefinitionRef{Inline: &Definition{Name: "availability", Initial: "working", States: []State{{Name: "working", ExecutorAction: action}, {Name: "checked", Terminal: true, TerminalKind: "success"}}, Transitions: []Transition{{From: "working", To: []string{"checked"}}}}}
		c = entryCase("entry-custom-"+action, "plugins/weft-local/internal/service/tasks_workflow_state_test.go :: TestWorkflowStateEntry_CustomActionUsesStorageLifecycle/"+action, def, "todo", "in_progress")
		addEntry(&c, "service", "", "working", "in_progress", "", &Counts{Storage: 1})
		addEntry(&c, "service", "", "working", "in_progress", "", &Counts{})
		addEntry(&c, "service", "", "checked", "in_progress", "", &Counts{})
		cases = append(cases, c)
	}
	// An ungated design state keeps its design role: entering it derives no
	// design_ready/ready_for_implementation role, and the normal design path out
	// of needs_design is still the only one. A work edge is refused as out of
	// order and the task stays at needs_design.
	def = DefinitionRef{Inline: &Definition{Name: "ungated-design", Initial: "designing", States: []State{{Name: "designing", ExecutorAction: "design"}, {Name: "working", ExecutorAction: "execute"}, {Name: "checked", Terminal: true, TerminalKind: "success"}}, Transitions: []Transition{{From: "designing", To: []string{"working"}}, {From: "working", To: []string{"checked"}}}}}
	c = entryCase("entry-custom-ungated-design", "plugins/weft-local/internal/service/tasks_workflow_state_test.go :: TestWorkflowStateEntry_UngatedCustomDesignStateEntryAdmitted", def, "todo", "in_progress")
	addEntry(&c, "service", "", "designing", "needs_design", "", &Counts{Storage: 1})
	addEntry(&c, "service", "designing", "working", "needs_design", "INVALID", &Counts{}, "out of order")
	cases = append(cases, c)
	return cases
}
