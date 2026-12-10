package workflowstate

// dependencyCases pins ordinary implementation entry, independent of claiming.
func dependencyCases() []Case {
	var cases []Case
	source := pluginTests + "workflowstate_conformance_test.go :: TestWeftLocalWorkflowStateConformance"
	for _, producer := range []string{"service", "worker", "lifecycle"} {
		code := "REPORT_REFUSED"
		if producer == "service" {
			code = "INVALID"
		}
		for _, status := range []string{"todo", "cancelled"} {
			c := entryCase("dependency-entry-"+status+"-"+producer, source, stock(), "todo", "in_progress")
			c.Scenario.Dependencies = []Dependency{{ID: "prerequisite-a", Status: status}, {ID: "prerequisite-b", Status: "todo"}}
			c.Scenario.Operations = append(c.Scenario.Operations, Operation{Kind: "progress", Producer: producer})
			c.Want = append(c.Want, Expectation{Result: Result{Status: "claimed", Owner: "owner"}})
			addEntry(&c, producer, "", "in_progress", "claimed", code, nil, "unfinished blocking task ids", "prerequisite-a", "prerequisite-b")
			c.Scenario.Operations = append(c.Scenario.Operations, Operation{Kind: "complete_dependency", DependencyID: "*"})
			c.Want = append(c.Want, Expectation{Result: Result{Status: "claimed", Owner: "owner"}})
			c.Scenario.Operations = append(c.Scenario.Operations, Operation{Kind: "progress", Producer: producer})
			c.Want = append(c.Want, Expectation{Result: Result{Status: "claimed", Owner: "owner"}})
			addEntry(&c, producer, "", "in_progress", "in_progress", "", nil)
			cases = append(cases, c)
		}
		c := entryCase("dependency-design-first-"+producer, source, stock(), "needs_design", "in_progress")
		c.Scenario.Dependencies = []Dependency{{ID: "prerequisite-a", Status: "todo"}}
		addEntry(&c, producer, "", "needs_design", "needs_design", "", nil)
		addEntry(&c, producer, "", "in_progress", "needs_design", code, nil, "design requirement", "Unfinished blocking task ids", "prerequisite-a")
		c.Scenario.Operations = append(c.Scenario.Operations, Operation{Kind: "progress", Producer: producer})
		c.Want = append(c.Want, Expectation{Result: Result{Status: "needs_design", Owner: "owner"}})
		cases = append(cases, c)
	}
	c := entryCase("dependency-custom-work", source, customEntry(), "todo", "in_progress")
	c.Scenario.Dependencies = []Dependency{{ID: "prerequisite-a", Status: "todo"}}
	addEntry(&c, "service", "prepared", "working", "claimed", "INVALID", nil, "prerequisite-a")
	c.Scenario.Operations = append(c.Scenario.Operations, Operation{Kind: "complete_dependency", DependencyID: "*"})
	c.Want = append(c.Want, Expectation{Result: Result{Status: "claimed", Owner: "owner"}})
	addEntry(&c, "service", "prepared", "working", "in_progress", "", nil)
	return append(cases, c)
}
