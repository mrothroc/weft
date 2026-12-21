package runtimeinit

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	coregate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/process"
	plangate "wefthq.dev/weft/plugins/weft-local/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/review"
	plancontract "wefthq.dev/weft/sdlc-contract/plangate"
)

const gateCatalogProcess = "software-engineering"

type jsonEvaluatableGate interface {
	EvaluateJSON(context.Context, json.RawMessage) (*coreresult.Result, error)
}

func TestGateCatalogAvailableGatesForProcess(t *testing.T) {
	registry := newGateCatalogRegistry(t)

	tests := []struct {
		processName string
		want        []string
	}{
		{
			processName: gateCatalogProcess,
			want: []string{
				"structural",
				"design_review",
				"static",
				"generated-client",
				"code_review",
				"completeness",
				"design-coverage",
				"plan_review",
				"build-test",
			},
		},
		{
			processName: "design-lifecycle",
			want:        []string{"design_review_clean"},
		},
		{
			processName: "release-lifecycle",
			want:        []string{"release_shipped"},
		},
		{
			processName: "escalation-lifecycle",
			want:        []string{"escalation_resolution_complete"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.processName, func(t *testing.T) {
			want := sortedStrings(tt.want...)
			got := registry.AvailableGatesForProcess(tt.processName)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("AvailableGatesForProcess(%q) = %v, want %v", tt.processName, got, want)
			}
			for _, gateName := range want {
				if !registry.HasGate(tt.processName, gateName) {
					t.Fatalf("HasGate(%q, %q) = false, want true", tt.processName, gateName)
				}
			}
		})
	}
}

func TestGateCatalogFactoriesExposeCurrentNamesAndTypes(t *testing.T) {
	registry := newGateCatalogRegistry(t)

	tests := []struct {
		family      string
		processName string
		registryKey string
		wantName    string
	}{
		{family: "design", processName: gateCatalogProcess, registryKey: "structural", wantName: "StructuralGate"},
		{family: "design", processName: gateCatalogProcess, registryKey: "design_review", wantName: "design_review"},
		{family: "code", processName: gateCatalogProcess, registryKey: "static", wantName: "code-static"},
		{family: "code", processName: gateCatalogProcess, registryKey: "generated-client", wantName: "code-generated-client"},
		{family: "code", processName: gateCatalogProcess, registryKey: "code_review", wantName: "code_review"},
		{family: "plan", processName: gateCatalogProcess, registryKey: "completeness", wantName: "plan-completeness"},
		{family: "plan", processName: gateCatalogProcess, registryKey: "design-coverage", wantName: "plan-design-coverage"},
		{family: "plan", processName: gateCatalogProcess, registryKey: "plan_review", wantName: "plan_review"},
		{family: "verification", processName: gateCatalogProcess, registryKey: "build-test", wantName: "build-test"},
		{family: "design", processName: "design-lifecycle", registryKey: "design_review_clean", wantName: "design_review_clean"},
		{family: "release", processName: "release-lifecycle", registryKey: "release_shipped", wantName: "release_shipped"},
		{family: "escalation", processName: "escalation-lifecycle", registryKey: "escalation_resolution_complete", wantName: "escalation_resolution_complete"},
	}

	for _, tt := range tests {
		t.Run(tt.family+"/"+tt.processName+"/"+tt.registryKey, func(t *testing.T) {
			gate := lookupGateInCatalog(t, registry, tt.family, tt.processName, tt.registryKey)
			if got := gate.Name(); got != tt.wantName {
				t.Fatalf("gate.Name() = %q, want %q", got, tt.wantName)
			}
			if got := gate.Type(); got != coregate.Deterministic {
				t.Fatalf("gate.Type() = %q, want %q", got, coregate.Deterministic)
			}
		})
	}
}

func TestGateCatalogPlanReviewEvaluateJSONDecodesWireAndNativeShapes(t *testing.T) {
	registry := newGateCatalogRegistry(t)
	gate := lookupGateInCatalog(t, registry, "plan", gateCatalogProcess, "plan_review")

	wireShape := json.RawMessage(`{
		"project": {
			"id": "p1",
			"epics": [{
				"user_journeys": [{
					"tasks": [
						{
							"id": "task-complete",
							"name": "task-complete",
							"status": "todo",
							"priority": "high",
							"description": "Complete task description",
							"acceptance_criteria": "done when complete",
							"estimated_hours": 2,
							"wsjf_user_value": 3,
							"wsjf_time_criticality": 3,
							"wsjf_risk_reduction": 3,
							"wsjf_job_size": 3
						},
						{
							"id": "task-missing",
							"name": "task-missing",
							"status": "todo",
							"priority": "medium",
							"description": "Missing task description",
							"wsjf_user_value": 3,
							"wsjf_time_criticality": 3,
							"wsjf_risk_reduction": 3,
							"wsjf_job_size": 3
						}
					]
				}]
			}]
		},
		"release_info": {
			"current_release": {
				"id": "r1",
				"name": "R",
				"status": "planned",
				"description": "d"
			}
		},
		"task_dependencies": [{
			"blocking_task_id": "task-complete",
			"dependent_task_id": "task-missing"
		}]
	}`)
	assertPlanReviewNeedsRevisionForIncompleteTask(t, evaluateReviewGate(t, gate, wireShape))

	factors := &model.WSJFFactors{UserValue: 3, TimeCriticality: 3, RiskReduction: 3, JobSize: 3}
	nativeShape := plangate.PlanInput{
		Tasks: []plangate.PlanTask{
			{
				WSJFFactors:        factors,
				ID:                 "task-complete",
				Title:              "task-complete",
				AcceptanceCriteria: "done when complete",
				EstimatedHours:     2,
				Status:             "todo",
				Description:        "Complete task description",
				Priority:           "high",
			},
			{
				WSJFFactors: factors,
				ID:          "task-missing",
				Title:       "task-missing",
				DependsOn:   []string{"task-complete"},
				Status:      "todo",
				Description: "Missing task description",
				Priority:    "medium",
			},
		},
	}
	nativeShape.Release.ID = "r1"
	nativeRaw := mustMarshalJSON(t, nativeShape)
	assertPlanReviewNeedsRevisionForIncompleteTask(t, evaluateReviewGate(t, gate, nativeRaw))
}

func TestGateCatalogBuildTestEvaluateJSONApprovesPassingProject(t *testing.T) {
	registry := newGateCatalogRegistry(t)
	gate := lookupGateInCatalog(t, registry, "verification", gateCatalogProcess, "build-test")
	root := writePassingGoModule(t)

	rr := evaluateReviewGate(t, gate, mustMarshalJSON(t, map[string]string{"Root": root}))
	if rr.Source != "build-test" {
		t.Fatalf("Source = %q, want %q", rr.Source, "build-test")
	}
	if rr.Disposition != review.DispositionApproved {
		t.Fatalf("Disposition = %q, want %q; findings: %+v", rr.Disposition, review.DispositionApproved, rr.Findings)
	}
	if rr.Score != 100.0 {
		t.Fatalf("Score = %f, want 100.0", rr.Score)
	}
	if len(rr.Findings) != 0 {
		t.Fatalf("Findings = %+v, want none", rr.Findings)
	}
}

func newGateCatalogRegistry(t *testing.T) *process.GateRegistry {
	t.Helper()

	registry := process.NewGateRegistry()
	if err := initRuntimeGates(registry, gateCatalogProcess); err != nil {
		t.Fatalf("initRuntimeGates: %v", err)
	}
	return registry
}

func lookupGateInCatalog(t *testing.T, registry *process.GateRegistry, family, processName, registryKey string) coregate.Gate {
	t.Helper()

	factory, err := registry.LookupGateInFamily(family, processName, registryKey)
	if err != nil {
		t.Fatalf("LookupGateInFamily(%q, %q, %q): %v", family, processName, registryKey, err)
	}
	gate := factory()
	if gate == nil {
		t.Fatalf("LookupGateInFamily(%q, %q, %q) returned a nil gate", family, processName, registryKey)
	}
	return gate
}

func evaluateReviewGate(t *testing.T, gate coregate.Gate, raw json.RawMessage) review.ReviewResult {
	t.Helper()

	evaluatable, ok := gate.(jsonEvaluatableGate)
	if !ok {
		t.Fatalf("gate %q does not implement EvaluateJSON", gate.Name())
	}
	cr, err := evaluatable.EvaluateJSON(context.Background(), raw)
	if err != nil {
		t.Fatalf("%s EvaluateJSON: %v", gate.Name(), err)
	}
	if cr == nil {
		t.Fatalf("%s EvaluateJSON returned nil result", gate.Name())
	}
	rr, err := review.FromCoreResult(*cr)
	if err != nil {
		t.Fatalf("review.FromCoreResult(%s): %v", gate.Name(), err)
	}
	return rr
}

func assertPlanReviewNeedsRevisionForIncompleteTask(t *testing.T, rr review.ReviewResult) {
	t.Helper()

	if rr.Source != "local" {
		t.Fatalf("Source = %q, want %q", rr.Source, "local")
	}
	if rr.Disposition != review.DispositionNeedsRevision {
		t.Fatalf("Disposition = %q, want %q; findings: %+v", rr.Disposition, review.DispositionNeedsRevision, rr.Findings)
	}
	wantFindings := []review.Finding{
		{
			Severity:       "HIGH",
			Category:       "Task Definition",
			Message:        `task "task-missing" has no acceptance criteria`,
			Recommendation: new("Add acceptance criteria defining measurable completion conditions"),
			TaskID:         "task-missing",
			Remedy:         remedy.Agent("weft tasks update --task-id task-missing --acceptance-criteria '<measurable completion criteria>'"),
		},
		{
			Severity:       "INFO",
			Category:       "Work Breakdown",
			Message:        "1 of 2 plannable tasks have no effort estimate",
			Recommendation: new("Add estimated_hours to tasks for better planning and tracking"),
			Remedy:         remedy.Agent("weft tasks update --task-id <task-id> --estimated-hours '<hours>'"),
			Source:         "deterministic",
			RuleID:         string(plancontract.RuleEffortEstimateMissing),
		},
	}
	if !reflect.DeepEqual(rr.Findings, wantFindings) {
		t.Fatalf("Findings = %+v, want %+v", rr.Findings, wantFindings)
	}
}

func mustMarshalJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()

	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("json.Marshal(%T): %v", value, err)
	}
	return raw
}

func sortedStrings(values ...string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func writePassingGoModule(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	writeTextFile(t, filepath.Join(root, "go.mod"), "module example.com/gatecatalog\n\ngo 1.24.0\n")
	writeTextFile(t, filepath.Join(root, "gatecatalog.go"), "package gatecatalog\n\nfunc Value() int { return 1 }\n")
	writeTextFile(t, filepath.Join(root, "gatecatalog_test.go"), "package gatecatalog\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) {\n\tif Value() != 1 {\n\t\tt.Fatalf(\"Value() = %d, want 1\", Value())\n\t}\n}\n")
	return root
}

func writeTextFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("os.MkdirAll(%q): %v", path, err)
	}
	if err := os.WriteFile(path, []byte(strings.TrimLeft(content, "\n")), 0o644); err != nil {
		t.Fatalf("os.WriteFile(%q): %v", path, err)
	}
}
