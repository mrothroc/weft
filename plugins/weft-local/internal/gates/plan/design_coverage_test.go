package plan

import (
	"context"
	"testing"
)

func TestDesignCoverageGateName(t *testing.T) {
	g := NewDesignCoverageGate()
	if got := g.Name(); got != "plan-design-coverage" {
		t.Errorf("Name() = %q, want %q", got, "plan-design-coverage")
	}
}

func TestDesignCoverageGateCheck_EmptyPlan(t *testing.T) {
	g := NewDesignCoverageGate()
	findings, err := g.Check(context.Background(), PlanInput{})
	if err != nil {
		t.Fatalf("Check() returned error: %v", err)
	}
	if len(findings) != 0 {
		t.Errorf("Check() returned %d findings, want 0", len(findings))
	}
}

func TestDesignCoverageHighDependents(t *testing.T) {
	// Task "core-lib" is depended on by 4 other tasks -> LOW advisory finding.
	tasks := []PlanTask{
		{ID: "core-lib", Title: "Core library", Status: "todo"},
		{ID: "a", Title: "Task A", Status: "todo", DependsOn: []string{"core-lib"}},
		{ID: "b", Title: "Task B", Status: "todo", DependsOn: []string{"core-lib"}},
		{ID: "c", Title: "Task C", Status: "todo", DependsOn: []string{"core-lib"}},
		{ID: "d", Title: "Task D", Status: "todo", DependsOn: []string{"core-lib"}},
	}

	g := NewDesignCoverageGate()
	findings, err := g.Check(context.Background(), PlanInput{Tasks: tasks})
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}

	var found bool
	for _, f := range findings {
		if f.Severity == "LOW" && f.Category == "Design Coverage" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected LOW finding in 'Design Coverage' category, got findings: %+v", findings)
	}
}

func TestDesignCoverageSkipsAlreadyFlagged(t *testing.T) {
	// Task "core-lib" has 4 dependents but is already in needs_design → no finding.
	tasks := []PlanTask{
		{ID: "core-lib", Title: "Core library", Status: StatusNeedsDesign},
		{ID: "a", Title: "Task A", Status: "todo", DependsOn: []string{"core-lib"}},
		{ID: "b", Title: "Task B", Status: "todo", DependsOn: []string{"core-lib"}},
		{ID: "c", Title: "Task C", Status: "todo", DependsOn: []string{"core-lib"}},
		{ID: "d", Title: "Task D", Status: "todo", DependsOn: []string{"core-lib"}},
	}

	g := NewDesignCoverageGate()
	findings, err := g.Check(context.Background(), PlanInput{Tasks: tasks})
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}

	for _, f := range findings {
		if f.Severity == "LOW" && f.Category == "Design Coverage" {
			t.Errorf("should not produce LOW Design Coverage finding for needs_design task, got: %+v", f)
		}
	}
}

func TestDesignCoverageSkipsDesignReady(t *testing.T) {
	tasks := []PlanTask{
		{ID: "core-lib", Title: "Core library", Status: StatusDesignReady},
		{ID: "a", Title: "Task A", Status: "todo", DependsOn: []string{"core-lib"}},
		{ID: "b", Title: "Task B", Status: "todo", DependsOn: []string{"core-lib"}},
		{ID: "c", Title: "Task C", Status: "todo", DependsOn: []string{"core-lib"}},
		{ID: "d", Title: "Task D", Status: "todo", DependsOn: []string{"core-lib"}},
	}

	g := NewDesignCoverageGate()
	findings, err := g.Check(context.Background(), PlanInput{Tasks: tasks})
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}
	for _, f := range findings {
		if f.Severity == "LOW" && f.Category == "Design Coverage" {
			t.Errorf("should not produce finding for design_ready task, got: %+v", f)
		}
	}
}

func TestDesignCoverageSkipsReadyForImplementation(t *testing.T) {
	tasks := []PlanTask{
		{ID: "core-lib", Title: "Core library", Status: StatusReadyForImplementation},
		{ID: "a", Title: "Task A", Status: "todo", DependsOn: []string{"core-lib"}},
		{ID: "b", Title: "Task B", Status: "todo", DependsOn: []string{"core-lib"}},
		{ID: "c", Title: "Task C", Status: "todo", DependsOn: []string{"core-lib"}},
		{ID: "d", Title: "Task D", Status: "todo", DependsOn: []string{"core-lib"}},
	}

	g := NewDesignCoverageGate()
	findings, err := g.Check(context.Background(), PlanInput{Tasks: tasks})
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}
	for _, f := range findings {
		if f.Severity == "LOW" && f.Category == "Design Coverage" {
			t.Errorf("should not produce finding for ready_for_implementation task, got: %+v", f)
		}
	}
}

func TestDesignCoverageKeywordsAreDeferredToLLM(t *testing.T) {
	tests := []struct {
		title string
		desc  string
	}{
		{title: "Migrate auth to OAuth2", desc: "Move auth providers"},
		{title: "Some task", desc: "Need to refactor the module"},
		{title: "Redesign the UI", desc: "Refresh UI structure"},
		{title: "Architecture overhaul", desc: "Rework boundaries"},
		{title: "Infrastructure setup", desc: "Provision runtime"},
	}

	for _, tc := range tests {
		t.Run(tc.title, func(t *testing.T) {
			tasks := []PlanTask{
				{ID: "1", Title: tc.title, Description: tc.desc, Status: "todo"},
			}
			g := NewDesignCoverageGate()
			findings, err := g.Check(context.Background(), PlanInput{Tasks: tasks})
			if err != nil {
				t.Fatalf("Check() error: %v", err)
			}
			for _, f := range findings {
				if f.Category == "Design Coverage" {
					t.Fatalf("complexity keywords should not produce deterministic design findings, got %+v", f)
				}
			}
		})
	}
}

func TestDesignCoverageHighPriorityIsDeferredToLLM(t *testing.T) {
	for _, prio := range []string{"high", "critical"} {
		t.Run(prio, func(t *testing.T) {
			tasks := []PlanTask{
				{ID: "1", Title: "Some task", Status: "todo", Priority: prio, Description: "Defined task"},
			}
			g := NewDesignCoverageGate()
			findings, err := g.Check(context.Background(), PlanInput{Tasks: tasks})
			if err != nil {
				t.Fatalf("Check() error: %v", err)
			}
			for _, f := range findings {
				if f.Category == "Design Coverage" {
					t.Fatalf("priority should not produce deterministic design findings, got %+v", f)
				}
			}
		})
	}
}

func designCoverageStressTasks(status string) []PlanTask {
	return []PlanTask{
		{
			ID:          "core-lib",
			Title:       "Refactor core architecture",
			Description: "Structural work with broad downstream impact",
			Status:      status,
			Priority:    PriorityCritical,
		},
		{ID: "a", Title: "Task A", Description: "Depends on core", Status: "todo", Priority: PriorityLow, DependsOn: []string{"core-lib"}},
		{ID: "b", Title: "Task B", Description: "Depends on core", Status: "todo", Priority: PriorityLow, DependsOn: []string{"core-lib"}},
		{ID: "c", Title: "Task C", Description: "Depends on core", Status: "todo", Priority: PriorityLow, DependsOn: []string{"core-lib"}},
	}
}

func TestDesignCoverageSkipsReadyForImplementationTask(t *testing.T) {
	g := NewDesignCoverageGate()
	findings, err := g.Check(context.Background(), PlanInput{
		Tasks: designCoverageStressTasks(StatusReadyForImplementation),
	})
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}

	for _, f := range findings {
		if f.Category == "Design Coverage" {
			t.Fatalf("expected approved design to suppress design coverage findings, got %+v", f)
		}
	}
}

func TestDesignCoverageTodoTaskStillFindsRisk(t *testing.T) {
	g := NewDesignCoverageGate()
	findings, err := g.Check(context.Background(), PlanInput{
		Tasks: designCoverageStressTasks("todo"),
	})
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}

	var count int
	for _, f := range findings {
		if f.Category == "Design Coverage" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("Design Coverage finding count = %d, want 1; findings: %+v", count, findings)
	}
}

func TestDesignCoverageNeedsDesignStillSkips(t *testing.T) {
	g := NewDesignCoverageGate()
	findings, err := g.Check(context.Background(), PlanInput{
		Tasks: designCoverageStressTasks(StatusNeedsDesign),
	})
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}

	for _, f := range findings {
		if f.Category == "Design Coverage" {
			t.Fatalf("expected needs_design status to suppress design coverage findings, got %+v", f)
		}
	}
}

// TestDesignCoverageSkipsPastPlanningStatuses proves that design-coverage
// recommendations are silenced for tasks that are claimed/in_progress/
// completed/cancelled/blocked. Without this skip, completed tasks block the
// release_review gate every time the plan-review runs.
func TestDesignCoverageSkipsPastPlanningStatuses(t *testing.T) {
	tasks := []PlanTask{
		{ID: "t1", Title: "Refactor auth layer", Status: "completed", Priority: "high", Description: "Already done"},
		{ID: "t2", Title: "Migrate to new infrastructure", Status: "in_progress", Priority: "critical", Description: "Mid-flight"},
		{ID: "t3", Title: "Redesign API", Status: "claimed", Priority: "high", Description: "Picked up"},
		{ID: "t4", Title: "Architecture overhaul", Status: "cancelled", Priority: "high", Description: "Dropped"},
		{ID: "t5", Title: "Refactor module X", Status: "blocked", Priority: "high", Description: "Waiting"},
	}
	g := NewDesignCoverageGate()
	findings, err := g.Check(context.Background(), PlanInput{Tasks: tasks})
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}
	if len(findings) != 0 {
		t.Errorf("expected 0 design-coverage findings for past-planning tasks, got %d: %+v", len(findings), findings)
	}
}

func TestDesignCoverageMissingDescription(t *testing.T) {
	tasks := []PlanTask{
		{ID: "1", Title: "Some task", Status: "todo", Description: ""},
	}
	g := NewDesignCoverageGate()
	findings, err := g.Check(context.Background(), PlanInput{Tasks: tasks})
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}
	var found bool
	for _, f := range findings {
		if f.Severity == "INFO" && f.Category == "Design Coverage" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected INFO Design Coverage finding for empty description, got: %+v", findings)
	}
}

func TestDesignCoverageMissingDescriptionWithContent(t *testing.T) {
	tasks := []PlanTask{
		{ID: "1", Title: "Some task", Status: "todo", Description: "Has a description"},
	}
	g := NewDesignCoverageGate()
	findings, err := g.Check(context.Background(), PlanInput{Tasks: tasks})
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}
	for _, f := range findings {
		if f.Severity == "INFO" && f.Category == "Design Coverage" {
			t.Errorf("should not flag task with description, got: %+v", f)
		}
	}
}
