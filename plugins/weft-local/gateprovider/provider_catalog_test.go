package gateprovider

import (
	"bytes"
	"encoding/json"
	"reflect"
	"sort"
	"testing"

	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/process"
	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	plangate "wefthq.dev/weft/plugins/weft-local/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/review"
)

func TestSDLCGateProviderCatalogExactSpec(t *testing.T) {
	provider := SDLCGateProvider{}

	designGates := provider.DesignGates()
	assertMapKeys(t, "DesignGates", designGates, []string{"structural"})
	assertJSONGateSpec[designgate.DesignInput](t, "DesignGates[structural]", designGates["structural"], jsonGateSpecWant{
		name:             "StructuralGate",
		dimensions:       designgate.DesignDimensions,
		thresholdConst:   designgate.DefaultThreshold,
		thresholdLiteral: 70.0,
	})

	designAggregateGates := provider.DesignAggregateGates()
	assertMapKeys(t, "DesignAggregateGates", designAggregateGates, []string{"design_review"})
	if _, ok := designAggregateGates["design_review"]().(structuralDesignGate); !ok {
		t.Fatal("design_review must use structural evaluator")
	}

	codeGates := provider.CodeGates()
	assertMapKeys(t, "CodeGates", codeGates, []string{"generated-client", "static"})
	assertJSONGateSpec[codegate.CodeInput](t, "CodeGates[static]", codeGates["static"], jsonGateSpecWant{
		name:             "code-static",
		dimensions:       codegate.CodeDimensions,
		thresholdConst:   codegate.DefaultThreshold,
		thresholdLiteral: 70.0,
	})
	assertJSONGateSpec[codegate.CodeInput](t, "CodeGates[generated-client]", codeGates["generated-client"], jsonGateSpecWant{
		name:             "code-generated-client",
		dimensions:       codegate.CodeDimensions,
		thresholdConst:   codegate.DefaultThreshold,
		thresholdLiteral: 70.0,
	})

	codeAggregateGates := provider.CodeAggregateGates()
	assertMapKeys(t, "CodeAggregateGates", codeAggregateGates, []string{"code_review"})
	codeReview := assertAggregateGateSpec[codegate.CodeInput](t, "CodeAggregateGates[code_review]", codeAggregateGates["code_review"], aggregateGateSpecWant{
		name:             "code_review",
		source:           "local",
		componentNames:   []string{"code-static", "code-generated-client"},
		dimensions:       codegate.CodeDimensions,
		thresholdConst:   codegate.DefaultThreshold,
		thresholdLiteral: 70.0,
	})
	if codeReview.blockFinding != nil {
		t.Fatal("CodeAggregateGates[code_review].blockFinding != nil, want nil")
	}
	if codeReview.thresholdForInput != nil {
		t.Fatal("CodeAggregateGates[code_review].thresholdForInput != nil, want nil")
	}
	if codeReview.decode != nil {
		t.Fatal("CodeAggregateGates[code_review].decode != nil, want nil")
	}

	planGates := provider.PlanGates()
	assertMapKeys(t, "PlanGates", planGates, []string{"completeness", "design-coverage"})
	assertJSONGateSpec[plangate.PlanInput](t, "PlanGates[completeness]", planGates["completeness"], jsonGateSpecWant{
		name:             "plan-completeness",
		dimensions:       plangate.PlanDimensions,
		thresholdConst:   plangate.DefaultThreshold,
		thresholdLiteral: 6.0,
	})
	assertJSONGateSpec[plangate.PlanInput](t, "PlanGates[design-coverage]", planGates["design-coverage"], jsonGateSpecWant{
		name:             "plan-design-coverage",
		dimensions:       plangate.PlanDimensions,
		thresholdConst:   plangate.DefaultThreshold,
		thresholdLiteral: 6.0,
	})

	planAggregateGates := provider.PlanAggregateGates()
	assertMapKeys(t, "PlanAggregateGates", planAggregateGates, []string{"plan_review"})
	planReview := assertAggregateGateSpec[plangate.PlanInput](t, "PlanAggregateGates[plan_review]", planAggregateGates["plan_review"], aggregateGateSpecWant{
		name:             "plan_review",
		source:           "local",
		componentNames:   []string{"plan-completeness", "plan-design-coverage", "plan-advisories"},
		dimensions:       plangate.PlanDimensions,
		thresholdConst:   plangate.DefaultThreshold,
		thresholdLiteral: 6.0,
	})
	if planReview.blockFinding != nil {
		t.Fatal("PlanAggregateGates[plan_review].blockFinding != nil, want nil")
	}
	if planReview.thresholdForInput == nil {
		t.Fatal("PlanAggregateGates[plan_review].thresholdForInput = nil, want plangate.AdvisoryBudgetForInput behavior")
	}
	for _, input := range []plangate.PlanInput{
		{},
		{Tasks: planTasks(30)},
	} {
		if got, want := planReview.thresholdForInput(input), plangate.AdvisoryBudgetForInput(input); got != want {
			t.Fatalf("PlanAggregateGates[plan_review].thresholdForInput(%+v) = %v, want %v", input, got, want)
		}
	}
	if planReview.decode == nil {
		t.Fatal("PlanAggregateGates[plan_review].decode = nil, want custom plan_review decoder")
	}

	verificationGates := provider.VerificationGates()
	assertMapKeys(t, "VerificationGates", verificationGates, []string{"build-test"})
	verification, ok := verificationGates["build-test"]().(*verificationJSONGate)
	if !ok {
		t.Fatal("build-test must preserve applicability and launch failures")
	}
	if verification.Name() != "build-test" || verification.Type() != coregate.Deterministic ||
		verification.threshold != 70 || !reflect.DeepEqual(verification.dimensions, []review.Dimension{{Name: "Verification", Weight: 1}}) {
		t.Fatalf("unexpected build-test spec: %+v", verification)
	}
}

func TestDecodePlanReviewInput_WireShape(t *testing.T) {
	raw := json.RawMessage(`{
		"project": {
			"id": "project-1",
			"epics": [{
				"user_journeys": [{
					"tasks": [
						{
							"id": "task-name-only",
							"name": "Name Fallback",
							"status": "todo",
							"priority": "medium",
							"description": "name-only task",
							"acceptance_criteria": "done when named",
							"estimated_hours": 2.5
						},
						{
							"id": "task-title-wins",
							"name": "Ignored Name",
							"title": "Title Wins",
							"status": "needs_design",
							"priority": "critical",
							"description": "title task",
							"acceptance_criteria": "done when titled",
							"estimated_hours": 4
						}
					]
				}]
			}]
		},
		"release_info": {
			"current_release": {
				"id": "release-1",
				"name": "Release One",
				"status": "planned",
				"description": "release description"
			}
		},
		"task_dependencies": [
			{"blocking_task_id": "task-name-only", "dependent_task_id": "task-title-wins"},
			{"blocking_task_id": "", "dependent_task_id": "ignored-empty-blocker"},
			{"blocking_task_id": "ignored-empty-dependent", "dependent_task_id": ""}
		]
	}`)

	got, err := decodePlanReviewInput(raw)
	if err != nil {
		t.Fatalf("decodePlanReviewInput(wire): %v", err)
	}

	want := plangate.PlanInput{
		Release: model.Release{
			ID:          "release-1",
			ProjectID:   "project-1",
			Name:        "Release One",
			Description: "release description",
			Status:      "planned",
		},
		Tasks: []plangate.PlanTask{
			{
				ID:                 "task-name-only",
				Title:              "Name Fallback",
				AcceptanceCriteria: "done when named",
				EstimatedHours:     2.5,
				Status:             "todo",
				Description:        "name-only task",
				Priority:           "medium",
			},
			{
				ID:                 "task-title-wins",
				Title:              "Title Wins",
				AcceptanceCriteria: "done when titled",
				EstimatedHours:     4,
				DependsOn:          []string{"task-name-only"},
				Status:             "needs_design",
				Description:        "title task",
				Priority:           "critical",
			},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decodePlanReviewInput(wire) mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

func TestDecodePlanReviewInput_NativeFastPathRoundTrips(t *testing.T) {
	input := plangate.PlanInput{
		Release: model.Release{
			ID:          "release-native",
			ProjectID:   "project-native",
			Name:        "Native Release",
			Description: "native description",
			Status:      "planned",
		},
		Tasks: []plangate.PlanTask{{
			ID:                 "native-task",
			Title:              "Native Task",
			AcceptanceCriteria: "native ac",
			EstimatedHours:     1,
			DependsOn:          []string{"dependency"},
			Status:             "todo",
			Description:        "native task description",
			Priority:           "high",
		}},
	}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("json.Marshal(native input): %v", err)
	}

	got, err := decodePlanReviewInput(raw)
	if err != nil {
		t.Fatalf("decodePlanReviewInput(native): %v", err)
	}
	if !reflect.DeepEqual(got, input) {
		t.Fatalf("decodePlanReviewInput(native) mismatch\n got: %#v\nwant: %#v", got, input)
	}
}

func TestDecodePlanReviewInput_NativeFastPathWithTasksAndEmptyReleaseID(t *testing.T) {
	input := plangate.PlanInput{
		Tasks: []plangate.PlanTask{{
			ID:                 "task-only",
			Title:              "Task Only",
			AcceptanceCriteria: "task ac",
			EstimatedHours:     3,
			Status:             "todo",
			Description:        "task-only description",
			Priority:           "low",
		}},
	}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("json.Marshal(native task-only input): %v", err)
	}

	got, err := decodePlanReviewInput(raw)
	if err != nil {
		t.Fatalf("decodePlanReviewInput(native task-only): %v", err)
	}
	if !reflect.DeepEqual(got, input) {
		t.Fatalf("decodePlanReviewInput(native task-only) mismatch\n got: %#v\nwant: %#v", got, input)
	}
}

func TestDecodePlanReviewInput_MalformedJSON(t *testing.T) {
	if _, err := decodePlanReviewInput(json.RawMessage(`{"project":`)); err == nil {
		t.Fatal("decodePlanReviewInput(malformed JSON) error = nil, want error")
	}
}

func TestDecodePlanReviewInput_EmptyObject(t *testing.T) {
	got, err := decodePlanReviewInput(json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("decodePlanReviewInput({}): %v", err)
	}
	want := plangate.PlanInput{}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decodePlanReviewInput({}) mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

func TestRegisterProcessGates(t *testing.T) {
	provider := SDLCGateProvider{}

	err := provider.RegisterProcessGates(nil, "p")
	if err == nil || err.Error() != "gate registry is required" {
		t.Fatalf("RegisterProcessGates(nil, p) error = %v, want gate registry is required", err)
	}

	registry := process.NewGateRegistry()
	err = provider.RegisterProcessGates(registry, "")
	if err == nil || err.Error() != "process name is required" {
		t.Fatalf("RegisterProcessGates(registry, empty) error = %v, want process name is required", err)
	}

	if err := provider.RegisterProcessGates(registry, "p"); err != nil {
		t.Fatalf("RegisterProcessGates(registry, p): %v", err)
	}
	want := []string{
		"build-test",
		"code_review",
		"completeness",
		"design-coverage",
		"design_review",
		"generated-client",
		"plan_review",
		"static",
		"structural",
	}
	got := registry.AvailableGatesForProcess("p")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("AvailableGatesForProcess(p) = %v, want %v", got, want)
	}
	for _, name := range want {
		if !registry.HasGate("p", name) {
			t.Fatalf("HasGate(p, %q) = false, want true", name)
		}
	}
}

type jsonGateSpecWant struct {
	name             string
	dimensions       []review.Dimension
	thresholdConst   float64
	thresholdLiteral float64
}

type aggregateGateSpecWant struct {
	name             string
	source           string
	componentNames   []string
	dimensions       []review.Dimension
	thresholdConst   float64
	thresholdLiteral float64
}

func assertJSONGateSpec[T any](t *testing.T, label string, factory process.GateFactory, want jsonGateSpecWant) *jsonTypedGate[T] {
	t.Helper()
	if want.thresholdConst != want.thresholdLiteral {
		t.Fatalf("%s canonical threshold = %v, want literal %v", label, want.thresholdConst, want.thresholdLiteral)
	}
	gate := factory()
	typed, ok := gate.(*jsonTypedGate[T])
	if !ok {
		t.Fatalf("%s factory returned %T, want *jsonTypedGate[%T]", label, gate, zeroOf[T]())
	}
	if got := typed.name; got != want.name {
		t.Fatalf("%s.name = %q, want %q", label, got, want.name)
	}
	if got := typed.Type(); got != coregate.Deterministic {
		t.Fatalf("%s.Type() = %v, want %v", label, got, coregate.Deterministic)
	}
	if !reflect.DeepEqual(typed.dimensions, want.dimensions) {
		t.Fatalf("%s.dimensions = %#v, want %#v", label, typed.dimensions, want.dimensions)
	}
	if got := typed.threshold; got != want.thresholdConst {
		t.Fatalf("%s.threshold = %v, want canonical threshold %v", label, got, want.thresholdConst)
	}
	if got := typed.threshold; got != want.thresholdLiteral {
		t.Fatalf("%s.threshold = %v, want literal %v", label, got, want.thresholdLiteral)
	}
	return typed
}

func assertAggregateGateSpec[T any](t *testing.T, label string, factory process.GateFactory, want aggregateGateSpecWant) *aggregateJSONGate[T] {
	t.Helper()
	if want.thresholdConst != want.thresholdLiteral {
		t.Fatalf("%s canonical threshold = %v, want literal %v", label, want.thresholdConst, want.thresholdLiteral)
	}
	gate := factory()
	typed, ok := gate.(*aggregateJSONGate[T])
	if !ok {
		t.Fatalf("%s factory returned %T, want *aggregateJSONGate[%T]", label, gate, zeroOf[T]())
	}
	if got := typed.name; got != want.name {
		t.Fatalf("%s.name = %q, want %q", label, got, want.name)
	}
	if got := typed.source; got != want.source {
		t.Fatalf("%s.source = %q, want %q", label, got, want.source)
	}
	if got := typed.Type(); got != coregate.Deterministic {
		t.Fatalf("%s.Type() = %v, want %v", label, got, coregate.Deterministic)
	}
	if got := reviewGateNames(typed.newGates); !reflect.DeepEqual(got, want.componentNames) {
		t.Fatalf("%s component gate names = %v, want %v", label, got, want.componentNames)
	}
	if !reflect.DeepEqual(typed.dimensions, want.dimensions) {
		t.Fatalf("%s.dimensions = %#v, want %#v", label, typed.dimensions, want.dimensions)
	}
	if got := typed.threshold; got != want.thresholdConst {
		t.Fatalf("%s.threshold = %v, want canonical threshold %v", label, got, want.thresholdConst)
	}
	if got := typed.threshold; got != want.thresholdLiteral {
		t.Fatalf("%s.threshold = %v, want literal %v", label, got, want.thresholdLiteral)
	}
	return typed
}

func assertMapKeys(t *testing.T, label string, gates map[string]process.GateFactory, want []string) {
	t.Helper()
	got := make([]string, 0, len(gates))
	for key := range gates {
		got = append(got, key)
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s keys = %v, want %v", label, got, want)
	}
	for _, key := range want {
		if gates[key] == nil {
			t.Fatalf("%s[%q] factory = nil", label, key)
		}
	}
}

func reviewGateNames[T any](factories []ReviewGateFactory[T]) []string {
	names := make([]string, 0, len(factories))
	for _, factory := range factories {
		if factory == nil {
			names = append(names, "<nil>")
			continue
		}
		names = append(names, factory().Name())
	}
	return names
}

func planTasks(count int) []plangate.PlanTask {
	tasks := make([]plangate.PlanTask, count)
	for i := range tasks {
		tasks[i] = plangate.PlanTask{ID: "task"}
	}
	return tasks
}

func zeroOf[T any]() T {
	var zero T
	return zero
}

func TestDecodePlanReviewPreservesWSJFFactors(t *testing.T) {
	const factors = `"wsjf_user_value":2,"wsjf_time_criticality":3,"wsjf_risk_reduction":4,"wsjf_job_size":8`
	for _, shape := range []string{
		`{"Tasks":[{"ID":"a","DependsOn":["b"],` + factors + `},{"ID":"b"}]}`,
		`{"project":{"epics":[{"user_journeys":[{"tasks":[{"id":"a",` + factors + `},{"id":"b"}]}]}]},"task_dependencies":[{"blocking_task_id":"b","dependent_task_id":"a"}]}`,
	} {
		got, err := decodePlanReviewInput(json.RawMessage(shape))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(got.Tasks)
		if err != nil || !bytes.Contains(raw, []byte(`"wsjf_job_size":8`)) || len(got.Tasks) != 2 || got.Tasks[0].ID != "a" || !reflect.DeepEqual(got.Tasks[0].DependsOn, []string{"b"}) {
			t.Fatalf("plan evidence changed: %s, err=%v", raw, err)
		}
	}
	for _, invalid := range []string{
		`{"Tasks":[{"ID":"a","wsjf_job_size":8}]}`,
		`{"project":{"epics":[{"user_journeys":[{"tasks":[{"id":"a","wsjf_job_size":11}]}]}]}}`,
	} {
		if _, err := decodePlanReviewInput(json.RawMessage(invalid)); err == nil {
			t.Errorf("malformed scorecard accepted: %s", invalid)
		}
	}
}

func TestAggregatePlanReviewOrderAdviceAcrossEvidenceShapes(t *testing.T) {
	gate := (SDLCGateProvider{}).PlanAggregateGates()["plan_review"]()
	for _, forced := range []bool{false, true} {
		low := model.WSJFFactors{UserValue: 4, TimeCriticality: 4, RiskReduction: 4, JobSize: 3}
		high := model.WSJFFactors{UserValue: 10, TimeCriticality: 10, RiskReduction: 10, JobSize: 3}
		native := plangate.PlanInput{
			Release: model.Release{ID: "release"},
			Tasks: []plangate.PlanTask{
				{ID: "low", Title: "Low", AcceptanceCriteria: "Verified", Description: "Work", WSJFFactors: &low},
				{ID: "high", Title: "High", AcceptanceCriteria: "Verified", Description: "Work", WSJFFactors: &high},
			},
		}
		var project planReviewProjectData
		project.ReleaseInfo.CurrentRelease.ID = "release"
		project.Project.Epics = []planReviewEpic{{UserJourneys: []planReviewJourney{{Tasks: []planReviewTask{
			{ID: "low", Title: "Low", AcceptanceCriteria: "Verified", Description: "Work", WSJFFactors: &low},
			{ID: "high", Title: "High", AcceptanceCriteria: "Verified", Description: "Work", WSJFFactors: &high},
		}}}}}
		if forced {
			native.Tasks[1].DependsOn = []string{"low"}
			project.TaskDependencies = []planReviewDependency{{BlockingTaskID: "low", DependentTaskID: "high"}}
		}
		for name, input := range map[string]any{"native": native, "project": project} {
			raw, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			result, err := gate.Check(t.Context(), coregate.StageOutput{Data: raw})
			if err != nil || !result.Passed {
				t.Fatalf("%s forced=%v: result=%+v err=%v", name, forced, result, err)
			}
			var orders int
			for _, violation := range result.Violations {
				if violation.Description == "task high (WSJF 10.00) appears after task low (WSJF 4.00) in the reviewed sequence" {
					orders++
					if violation.Severity != "INFO" {
						t.Errorf("%s: wrong order finding: %+v", name, violation)
					}
				}
			}
			if orders > 1 || (orders == 1) == forced {
				t.Errorf("%s forced=%v: order findings=%d", name, forced, orders)
			}
		}
	}
}
