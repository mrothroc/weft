package plan

import (
	"context"
	"fmt"
	"strings"
	"testing"

	model "wefthq.dev/weft/plugins/weft-local/internal/model"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// wellFormedPlan returns a PlanInput with no quality issues: all tasks have
// acceptance criteria, estimates and acyclic dependencies.
func wellFormedPlan() PlanInput {
	return PlanInput{
		Release: model.Release{
			ID:   "rel-1",
			Name: "v1.0",
		},
		Tasks: []PlanTask{
			{
				ID:                 "t1",
				Title:              "Build walking skeleton",
				AcceptanceCriteria: "End-to-end request flows through all layers",
				EstimatedHours:     4,
				Status:             "in_progress",
				Description:        "Create minimal end-to-end scaffold connecting API, service, and storage layers",
				Priority:           "critical",
			},
			{
				ID:                 "t2",
				Title:              "Implement auth service",
				AcceptanceCriteria: "JWT tokens issued and validated",
				EstimatedHours:     8,
				DependsOn:          []string{"t1"},
				Status:             "todo",
				Description:        "Build JWT-based authentication with login, token refresh, and validation",
				Priority:           "high",
			},
			{
				ID:                 "t3",
				Title:              "Implement data service",
				AcceptanceCriteria: "CRUD operations for all entities",
				EstimatedHours:     8,
				DependsOn:          []string{"t1"},
				Status:             "todo",
				Description:        "Implement repository layer with CRUD operations for all domain entities",
				Priority:           "high",
			},
			{
				ID:                 "t4",
				Title:              "Implement notification service",
				AcceptanceCriteria: "Email and push notifications sent",
				EstimatedHours:     6,
				DependsOn:          []string{"t1"},
				Status:             "todo",
				Description:        "Add email and push notification delivery via event-driven triggers",
				Priority:           "medium",
			},
			{
				ID:                 "t5",
				Title:              "Integration wiring for all services",
				AcceptanceCriteria: "All services communicate via event bus",
				EstimatedHours:     4,
				DependsOn:          []string{"t2", "t3", "t4"},
				Status:             "todo",
				Description:        "Wire all services together via event bus and verify end-to-end communication",
				Priority:           "high",
			},
		},
	}
}

func TestCompletenessGate_Name(t *testing.T) {
	g := NewCompletenessGate()
	if got := g.Name(); got != "plan-completeness" {
		t.Errorf("Name() = %q, want %q", got, "plan-completeness")
	}
}

func TestCompletenessGate_ImplementsGateInterface(t *testing.T) {
	// Verify at test time that CompletenessGate satisfies gate.Gate[PlanInput].
	var _ gate.Gate[PlanInput] = (*CompletenessGate)(nil)
}

func TestPlanDimensions_WeightsSumToOne(t *testing.T) {
	if len(PlanDimensions) == 0 {
		t.Fatal("PlanDimensions should not be empty")
	}
	var total float64
	for _, d := range PlanDimensions {
		total += d.Weight
	}
	if total < 0.99 || total > 1.01 {
		t.Errorf("PlanDimensions weights sum to %f, want ~1.0", total)
	}
}

// --- Task Definition ---

func TestCompletenessGate_MissingAcceptanceCriteria_HighTaskDefinition(t *testing.T) {
	// 3 tasks, 1 missing acceptance criteria → 1 HIGH Task Definition finding.
	input := PlanInput{
		Release: model.Release{ID: "rel-1", Name: "v1.0"},
		Tasks: []PlanTask{
			{ID: "t1", Title: "Build skeleton", AcceptanceCriteria: "E2E works", EstimatedHours: 4, Status: "in_progress", Description: "Create initial project scaffold", Priority: "critical"},
			{ID: "t2", Title: "Implement feature A", AcceptanceCriteria: "", EstimatedHours: 8, Status: "todo", Description: "Add feature A functionality", Priority: "high"},
			{ID: "t3", Title: "Implement feature B", AcceptanceCriteria: "Feature B works", EstimatedHours: 6, Status: "todo", Description: "Add feature B functionality", Priority: "medium"},
		},
	}

	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	count := 0
	for _, f := range findings {
		if f.Severity == "HIGH" && f.Category == "Task Definition" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("expected 1 HIGH Task Definition finding, got %d; findings: %v", count, findings)
	}
}

// TestCompletenessGate_SkipsCompletedAndInProgressTasks proves that AC and
// effort-estimate checks ignore tasks that are past planning. Without this,
// `releases update --status in_progress` is permanently blocked once any
// task has been claimed/completed.
func TestCompletenessGate_SkipsCompletedAndInProgressTasks(t *testing.T) {
	input := PlanInput{
		Release: model.Release{ID: "rel-1", Name: "v1.0"},
		Tasks: []PlanTask{
			{ID: "t1", Title: "Done thing", AcceptanceCriteria: "", EstimatedHours: 0, Status: "completed", Description: "This work is shipped", Priority: "high"},
			{ID: "t2", Title: "Active thing", AcceptanceCriteria: "", EstimatedHours: 0, Status: "in_progress", Description: "Mid-work", Priority: "high"},
			{ID: "t3", Title: "Claimed thing", AcceptanceCriteria: "", EstimatedHours: 0, Status: "claimed", Description: "Picked up", Priority: "high"},
			{ID: "t4", Title: "Cancelled thing", AcceptanceCriteria: "", EstimatedHours: 0, Status: "cancelled", Description: "Dropped", Priority: "high"},
			{ID: "t5", Title: "Blocked thing", AcceptanceCriteria: "", EstimatedHours: 0, Status: "blocked", Description: "Waiting", Priority: "high"},
		},
	}
	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, f := range findings {
		if f.Category == "Task Definition" || f.Category == "Work Breakdown" {
			t.Errorf("expected no plan-completeness findings for past-planning tasks, got: %+v", f)
		}
	}
}

// --- Work Breakdown ---

func TestCompletenessGate_NoEstimates_InfoWorkBreakdown(t *testing.T) {
	// 5 tasks, none with estimates -> 1 INFO Work Breakdown finding (aggregated).
	input := PlanInput{
		Release: model.Release{ID: "rel-1", Name: "v1.0"},
		Tasks: []PlanTask{
			{ID: "t1", Title: "Build skeleton", AcceptanceCriteria: "E2E works", Status: "in_progress", Description: "Set up initial project scaffold", Priority: "critical"},
			{ID: "t2", Title: "Feature A", AcceptanceCriteria: "Works", Status: "todo", Description: "Implement feature A logic", Priority: "high"},
			{ID: "t3", Title: "Feature B", AcceptanceCriteria: "Works", Status: "todo", Description: "Implement feature B logic", Priority: "high"},
			{ID: "t4", Title: "Feature C", AcceptanceCriteria: "Works", Status: "todo", Description: "Implement feature C logic", Priority: "medium"},
			{ID: "t5", Title: "Feature D", AcceptanceCriteria: "Works", Status: "todo", Description: "Implement feature D logic", Priority: "low"},
		},
	}

	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	count := 0
	for _, f := range findings {
		if f.Severity == "INFO" && f.Category == "Work Breakdown" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("expected exactly 1 INFO Work Breakdown finding (aggregated), got %d; findings: %v", count, findings)
	}
}

// TestCompletenessGate_AllTasksEstimated_NoWorkBreakdownFinding is a
// regression test: when every plannable task carries a non-zero EstimatedHours,
// the gate must emit zero "Work Breakdown" findings. Previously the task model
// had no EstimatedHours field so the gate fired on every release.
func TestCompletenessGate_AllTasksEstimated_NoWorkBreakdownFinding(t *testing.T) {
	input := PlanInput{
		Release: model.Release{ID: "rel-1", Name: "v1.0"},
		Tasks: []PlanTask{
			{ID: "t1", Title: "Build skeleton", AcceptanceCriteria: "E2E works", EstimatedHours: 4, Status: "in_progress", Description: "Create initial scaffold", Priority: "critical"},
			{ID: "t2", Title: "Feature A", AcceptanceCriteria: "Works", EstimatedHours: 8, Status: "todo", Description: "Implement feature A", Priority: "high"},
			{ID: "t3", Title: "Feature B", AcceptanceCriteria: "Works", EstimatedHours: 6, Status: "todo", Description: "Implement feature B", Priority: "medium"},
		},
	}

	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, f := range findings {
		if f.Category == "Work Breakdown" {
			t.Errorf("expected zero Work Breakdown findings when all tasks have EstimatedHours > 0, got: %+v", f)
		}
	}
}

// TestCompletenessGate_PartialEstimates_OneAggregatedFinding ensures the gate
// still flags missing estimates when only some plannable tasks have them, with
// one aggregated INFO finding (not one per task).
func TestCompletenessGate_PartialEstimates_OneAggregatedFinding(t *testing.T) {
	input := PlanInput{
		Release: model.Release{ID: "rel-1", Name: "v1.0"},
		Tasks: []PlanTask{
			// All plannable (todo); one has estimate, two don't → 2 of 3 unestimated.
			{ID: "t1", Title: "Build skeleton", AcceptanceCriteria: "E2E works", EstimatedHours: 4, Status: "todo", Description: "Set up scaffold", Priority: "critical"},
			{ID: "t2", Title: "Feature A", AcceptanceCriteria: "Works", EstimatedHours: 0, Status: "todo", Description: "Implement feature A", Priority: "high"},
			{ID: "t3", Title: "Feature B", AcceptanceCriteria: "Works", EstimatedHours: 0, Status: "todo", Description: "Implement feature B", Priority: "medium"},
		},
	}

	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var wbFindings []gate.Finding
	for _, f := range findings {
		if f.Category == "Work Breakdown" {
			wbFindings = append(wbFindings, f)
		}
	}
	if len(wbFindings) != 1 {
		t.Fatalf("expected exactly 1 aggregated Work Breakdown finding, got %d: %v", len(wbFindings), wbFindings)
	}
	if wbFindings[0].Severity != "INFO" {
		t.Errorf("expected INFO severity, got %q", wbFindings[0].Severity)
	}
	if !strings.Contains(wbFindings[0].Message, "2 of 3") {
		t.Errorf("expected message to mention '2 of 3' plannable tasks missing estimate, got: %q", wbFindings[0].Message)
	}
}

// --- Dependencies: Circular ---

func TestCompletenessGate_TwoTaskCircularDependency_CriticalDependencies(t *testing.T) {
	// A depends on B, B depends on A → circular.
	input := PlanInput{
		Release: model.Release{ID: "rel-1", Name: "v1.0"},
		Tasks: []PlanTask{
			{ID: "a", Title: "Build scaffold", AcceptanceCriteria: "Works", EstimatedHours: 4, DependsOn: []string{"b"}, Status: "todo", Description: "Create project scaffold with base configuration", Priority: "critical"},
			{ID: "b", Title: "Feature X", AcceptanceCriteria: "Works", EstimatedHours: 4, DependsOn: []string{"a"}, Status: "todo", Description: "Implement feature X business logic", Priority: "high"},
		},
	}

	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	found := false
	for _, f := range findings {
		if f.Severity == "CRITICAL" && f.Category == "Dependencies" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected CRITICAL Dependencies finding for 2-task cycle; findings: %v", findings)
	}
}

func TestCompletenessGate_ThreeTaskCircularDependency_CriticalDependencies(t *testing.T) {
	// A→B→C→A circular dependency.
	input := PlanInput{
		Release: model.Release{ID: "rel-1", Name: "v1.0"},
		Tasks: []PlanTask{
			{ID: "a", Title: "Build scaffold", AcceptanceCriteria: "Works", EstimatedHours: 4, DependsOn: []string{"c"}, Status: "todo", Description: "Create project scaffold", Priority: "critical"},
			{ID: "b", Title: "Feature Y", AcceptanceCriteria: "Works", EstimatedHours: 4, DependsOn: []string{"a"}, Status: "todo", Description: "Implement feature Y", Priority: "high"},
			{ID: "c", Title: "Feature Z", AcceptanceCriteria: "Works", EstimatedHours: 4, DependsOn: []string{"b"}, Status: "todo", Description: "Implement feature Z", Priority: "medium"},
		},
	}

	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	found := false
	for _, f := range findings {
		if f.Severity == "CRITICAL" && f.Category == "Dependencies" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected CRITICAL Dependencies finding for 3-task cycle; findings: %v", findings)
	}
}

func TestCompletenessGate_SelfReferencingTask_CriticalDependencies(t *testing.T) {
	// Task A depends on itself → cycle of 1.
	input := PlanInput{
		Release: model.Release{ID: "rel-1", Name: "v1.0"},
		Tasks: []PlanTask{
			{ID: "a", Title: "Build scaffold", AcceptanceCriteria: "Works", EstimatedHours: 4, DependsOn: []string{"a"}, Status: "todo", Description: "Create initial project scaffold", Priority: "critical"},
		},
	}

	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	found := false
	for _, f := range findings {
		if f.Severity == "CRITICAL" && f.Category == "Dependencies" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected CRITICAL Dependencies finding for self-referencing task; findings: %v", findings)
	}
}

func TestCompletenessGate_NoCycles_NoCriticalDependencies(t *testing.T) {
	// Valid DAG: t1 → t2 → t3 (no cycles).
	input := PlanInput{
		Release: model.Release{ID: "rel-1", Name: "v1.0"},
		Tasks: []PlanTask{
			{ID: "t1", Title: "Build scaffold", AcceptanceCriteria: "Works", EstimatedHours: 4, Status: "completed", Description: "Create initial project scaffold", Priority: "critical"},
			{ID: "t2", Title: "Feature A", AcceptanceCriteria: "Works", EstimatedHours: 4, DependsOn: []string{"t1"}, Status: "in_progress", Description: "Implement feature A business logic", Priority: "high"},
			{ID: "t3", Title: "Feature B", AcceptanceCriteria: "Works", EstimatedHours: 4, DependsOn: []string{"t2"}, Status: "todo", Description: "Implement feature B business logic", Priority: "medium"},
		},
	}

	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, f := range findings {
		if f.Severity == "CRITICAL" && f.Category == "Dependencies" {
			t.Errorf("expected no CRITICAL Dependencies findings for valid DAG, got: %+v", f)
		}
	}
}

// --- Well-formed plan ---

func TestCompletenessGate_WellFormedPlan_ZeroFindings(t *testing.T) {
	input := wellFormedPlan()

	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(findings) != 0 {
		t.Errorf("expected zero findings for well-formed plan, got %d: %v", len(findings), findings)
	}
}

func TestCompletenessGate_WellFormedPlan_SeverityCapScoreZero(t *testing.T) {
	input := wellFormedPlan()

	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	score := gate.Score(findings, PlanDimensions)
	if score != 0 {
		t.Errorf("expected severity-cap score 0 for well-formed plan, got %.1f", score)
	}
}

// --- Scoring ---

func TestCompletenessGate_AllIssues_BlocksBySeverityCap(t *testing.T) {
	// Plan with missing acceptance criteria, missing estimates and a dependency cycle.
	input := PlanInput{
		Release: model.Release{ID: "rel-1", Name: "v1.0"},
		Tasks: []PlanTask{
			{ID: "a", Title: "Auth service", AcceptanceCriteria: "", DependsOn: []string{"b"}, Status: "todo", Description: "Implement authentication service", Priority: "high"},
			{ID: "b", Title: "Data service", AcceptanceCriteria: "Works", DependsOn: []string{"a"}, Status: "todo", Description: "Implement data persistence service", Priority: "high"},
			{ID: "c", Title: "Notification service", AcceptanceCriteria: "", Status: "todo", Description: "Implement notification service", Priority: "medium"},
		},
	}

	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	score := gate.Score(findings, PlanDimensions)
	if score <= DefaultThreshold {
		t.Errorf("expected score > %.1f for plan with blocking issues, got %.1f (findings: %v)",
			DefaultThreshold, score, findings)
	}

	disposition := gate.DeriveDispositionWithPolicy(score, gate.ScoringPolicyFromDimensions(PlanDimensions, DefaultThreshold))
	if disposition != gate.DispositionNeedsRevision {
		t.Errorf("expected NEEDS_REVISION, got %s", disposition)
	}
}

// --- Severity cap scoring ---

func TestCompletenessGate_InfoWorkBreakdown_DoesNotCountTowardSeverityCap(t *testing.T) {
	input := PlanInput{
		Release: model.Release{ID: "rel-1", Name: "v1.0"},
		Tasks: []PlanTask{
			{ID: "t1", Title: "Build walking skeleton", AcceptanceCriteria: "E2E works", Status: "in_progress", Description: "Create minimal end-to-end scaffold", Priority: "critical"},
			{ID: "t2", Title: "Feature A", AcceptanceCriteria: "Works", Status: "todo", Description: "Implement feature A", Priority: "high"},
		},
	}

	g := NewCompletenessGate()
	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Verify we only get the expected Work Breakdown finding.
	if len(findings) != 1 {
		t.Fatalf("expected exactly 1 finding (Work Breakdown), got %d: %v", len(findings), findings)
	}
	if findings[0].Category != "Work Breakdown" || findings[0].Severity != "INFO" {
		t.Fatalf("expected INFO Work Breakdown finding, got: %+v", findings[0])
	}

	score := gate.Score(findings, PlanDimensions)
	if score != 0 {
		t.Errorf("expected INFO finding to score 0 under severity cap, got %.1f", score)
	}
	disposition := gate.DeriveDispositionWithPolicy(score, gate.ScoringPolicyFromDimensions(PlanDimensions, DefaultThreshold))
	if disposition != gate.DispositionApproved {
		t.Errorf("expected INFO-only plan to be APPROVED, got %s", disposition)
	}
}

// --- Plan Review scoring mode ---

func TestPlanDimensionsUseSeverityCapMode(t *testing.T) {
	if len(PlanDimensions) != 1 {
		t.Fatalf("PlanDimensions length = %d, want 1", len(PlanDimensions))
	}
	if PlanDimensions[0].Mode != gate.ScoreModeSeverityCap {
		t.Fatalf("PlanDimensions[0].Mode = %q, want %q", PlanDimensions[0].Mode, gate.ScoreModeSeverityCap)
	}
	if DefaultThreshold != float64(AdvisoryBudgetMin) {
		t.Fatalf("DefaultThreshold = %.1f, want advisory budget floor %.1f", DefaultThreshold, float64(AdvisoryBudgetMin))
	}
}

func TestAdvisoryBudgetForTaskCountScalesWithReleaseSize(t *testing.T) {
	tests := []struct {
		plannableTasks int
		want           int
	}{
		{plannableTasks: 0, want: 6},
		{plannableTasks: 1, want: 6},
		{plannableTasks: 20, want: 6},
		{plannableTasks: 21, want: 7},
		{plannableTasks: 40, want: 12},
		{plannableTasks: 80, want: 24},
		{plannableTasks: 100, want: 24},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprintf("%d_tasks", tc.plannableTasks), func(t *testing.T) {
			if got := AdvisoryBudgetForTaskCount(tc.plannableTasks); got != tc.want {
				t.Fatalf("budget = %d, want %d", got, tc.want)
			}
		})
	}
}

// --- detectCycles regression tests ---

func TestDetectCycles_LinearChain_NoCycle(t *testing.T) {
	// A depends on B, B depends on C — a linear chain, not a cycle.
	tasks := []PlanTask{
		{ID: "A", Title: "Task A", DependsOn: []string{"B"}},
		{ID: "B", Title: "Task B", DependsOn: []string{"C"}},
		{ID: "C", Title: "Task C"},
	}

	findings := detectCycles(tasks)
	if len(findings) != 0 {
		t.Fatalf("expected no findings for linear chain, got %d: %v", len(findings), findings)
	}
}

func TestDetectCycles_TwoTrees_NoCycle(t *testing.T) {
	// Two independent trees with no back-edges.
	tasks := []PlanTask{
		{ID: "A", Title: "Task A", DependsOn: []string{"B"}},
		{ID: "B", Title: "Task B", DependsOn: []string{"C"}},
		{ID: "C", Title: "Task C"},
		{ID: "D", Title: "Task D", DependsOn: []string{"E"}},
		{ID: "E", Title: "Task E", DependsOn: []string{"F"}},
		{ID: "F", Title: "Task F"},
	}

	findings := detectCycles(tasks)
	if len(findings) != 0 {
		t.Fatalf("expected no findings for two acyclic trees, got %d: %v", len(findings), findings)
	}
}

func TestDetectCycles_DiamondDAG_NoCycle(t *testing.T) {
	// Diamond: A depends on B and C, both depend on D.
	tasks := []PlanTask{
		{ID: "A", Title: "Task A", DependsOn: []string{"B", "C"}},
		{ID: "B", Title: "Task B", DependsOn: []string{"D"}},
		{ID: "C", Title: "Task C", DependsOn: []string{"D"}},
		{ID: "D", Title: "Task D"},
	}

	findings := detectCycles(tasks)
	if len(findings) != 0 {
		t.Fatalf("expected no findings for diamond DAG, got %d: %v", len(findings), findings)
	}
}

func TestDetectCycles_ExternalDeps_Ignored(t *testing.T) {
	// A depends on B (in plan) and X (external). X should not cause issues.
	tasks := []PlanTask{
		{ID: "A", Title: "Task A", DependsOn: []string{"B", "X"}},
		{ID: "B", Title: "Task B"},
	}

	findings := detectCycles(tasks)
	if len(findings) != 0 {
		t.Fatalf("expected no findings (external dep ignored), got %d: %v", len(findings), findings)
	}
}

func TestDetectCycles_DuplicateDeps_NoCycle(t *testing.T) {
	// A depends on B twice (duplicate). Should not cause false positive.
	tasks := []PlanTask{
		{ID: "A", Title: "Task A", DependsOn: []string{"B", "B"}},
		{ID: "B", Title: "Task B"},
	}

	findings := detectCycles(tasks)
	if len(findings) != 0 {
		t.Fatalf("expected no findings for duplicate deps, got %d: %v", len(findings), findings)
	}
}

func TestDetectCycles_RealCycle_Detected(t *testing.T) {
	// A→B→C→A — actual cycle.
	tasks := []PlanTask{
		{ID: "A", Title: "Task A", DependsOn: []string{"B"}},
		{ID: "B", Title: "Task B", DependsOn: []string{"C"}},
		{ID: "C", Title: "Task C", DependsOn: []string{"A"}},
	}

	findings := detectCycles(tasks)
	if len(findings) != 1 {
		t.Fatalf("expected 1 finding for real cycle, got %d", len(findings))
	}
	if findings[0].Severity != "CRITICAL" {
		t.Errorf("expected CRITICAL severity, got %q", findings[0].Severity)
	}
	if findings[0].Category != "Dependencies" {
		t.Errorf("expected Dependencies category, got %q", findings[0].Category)
	}
}

func TestDetectCycles_SelfReference_Detected(t *testing.T) {
	// A depends on itself.
	tasks := []PlanTask{
		{ID: "A", Title: "Task A", DependsOn: []string{"A"}},
	}

	findings := detectCycles(tasks)
	if len(findings) != 1 {
		t.Fatalf("expected 1 finding for self-reference, got %d", len(findings))
	}
	if findings[0].Severity != "CRITICAL" {
		t.Errorf("expected CRITICAL severity, got %q", findings[0].Severity)
	}
}

func TestDetectCycles_NoDeps_NoCycle(t *testing.T) {
	tasks := []PlanTask{
		{ID: "A", Title: "Task A"},
		{ID: "B", Title: "Task B"},
		{ID: "C", Title: "Task C"},
	}

	findings := detectCycles(tasks)
	if len(findings) != 0 {
		t.Fatalf("expected no findings for tasks with no deps, got %d", len(findings))
	}
}

func TestDetectCycles_MessageFormat_NoArrow(t *testing.T) {
	// Verify cycle message uses ", " separator (not " -> " which implies directed path).
	tasks := []PlanTask{
		{ID: "A", Title: "Task A", DependsOn: []string{"B"}},
		{ID: "B", Title: "Task B", DependsOn: []string{"A"}},
	}

	findings := detectCycles(tasks)
	if len(findings) != 1 {
		t.Fatalf("expected 1 finding, got %d", len(findings))
	}
	if strings.Contains(findings[0].Message, " -> ") {
		t.Errorf("cycle message should not use ' -> ' (implies directed path): %s", findings[0].Message)
	}
	if !strings.Contains(findings[0].Message, ", ") {
		t.Errorf("cycle message should use ', ' separator: %s", findings[0].Message)
	}
}

func TestPlanDimensionWeightsSum(t *testing.T) {
	var total float64
	for _, d := range PlanDimensions {
		total += d.Weight
	}
	// Use tight tolerance: must be exactly 1.0 within floating point precision.
	if total < 0.999 || total > 1.001 {
		t.Errorf("PlanDimensions weights sum to %f, want 1.0", total)
	}
}
