package weftlocal_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/schemas"
	"wefthq.dev/weft/sdlc-contract/plangate"
)

var planChecks = []string{"plan-completeness", "plan-design-coverage", "plan-advisories", "plan-seams"}
var textChecks = []string{"file-integrity", "secret-patterns", "marker-patterns"}

func TestStructuralPlanReviewContract(t *testing.T) {
	p, store, _, project, _ := scopedFixture(t)
	release, err := store.CreateRelease(t.Context(), model.CreateRelease{
		ProjectID: project, Name: "structural plan", Status: "planned", Labels: []string{"train:structural"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var taskIDs []string
	for _, title := range []string{"Define a task", "Verify the behavior"} {
		description := "A task"
		if len(taskIDs) == 1 {
			description = "[[plan-role: integration]]"
		}
		task, err := store.CreateTask(t.Context(), model.CreateTask{
			ProjectID: project, ReleaseID: release.ID, Title: title, Description: description,
			AcceptanceCriteria: "Verify the output", EstimatedHours: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		taskIDs = append(taskIDs, task.ID)
	}
	component, integration := taskIDs[0], taskIDs[1]
	slices.Sort(taskIDs)
	for _, async := range []bool{false, true} {
		t.Run(fmt.Sprintf("async=%t", async), func(t *testing.T) {
			obj := reviewCall(t, p, "releases", map[string]any{"action": "review", "release_id": release.ID, "async": async})
			assertStructuralReview(t, obj, planChecks, nil)
			if obj["disposition"] != "APPROVED" || obj["passed"] != true || obj["task_scores"] == nil {
				t.Errorf("plan decision or WSJF roster changed: %v", obj)
			}
			scores, ok := obj["task_scores"].([]any)
			if !ok || len(scores) != len(taskIDs) {
				t.Errorf("task_scores = %v, want scores for both reviewed tasks", obj["task_scores"])
			}
			findings, ok := obj["findings"].([]any)
			if !ok {
				t.Fatalf("missing findings: %v", obj)
			}
			matches, integrationMatches := 0, 0
			for _, raw := range findings {
				finding, ok := raw.(map[string]any)
				if ok && finding["rule_id"] == string(plangate.RuleIntegrationUnwired) {
					integrationMatches++
					wantMessage := "Integration task " + integration + " is missing a direct dependency link for " + component + "."
					if finding["source"] != "deterministic" || finding["severity"] != "INFO" || finding["category"] != "Dependencies" ||
						finding["action_class"] != nil || finding["task_id"] != integration || finding["message"] != wantMessage {
						t.Errorf("integration finding = %v", finding)
					}
				}
				if !ok || finding["rule_id"] != string(plangate.RuleZeroEdgeRelease) {
					continue
				}
				matches++
				message, _ := finding["message"].(string)
				if finding["source"] != "deterministic" || finding["severity"] != "INFO" ||
					finding["task_id"] != nil || finding["subject_task_ids"] != nil ||
					!strings.Contains(message, strings.Join(taskIDs, ", ")) {
					t.Errorf("zero-edge finding = %v", finding)
				}
			}
			if matches != 1 {
				t.Errorf("want one zero-edge finding, got %v", findings)
			}
			if integrationMatches != 1 {
				t.Errorf("want one integration finding, got %v", findings)
			}
			if async {
				assertReviewSession(t, obj, "plan_review")
			}
			assertDeclaredReviewResponse(t, "releases", "review", obj)
		})
	}
	t.Run("train", func(t *testing.T) {
		train := reviewCall(t, p, "releases", map[string]any{"action": "review_train", "train_label": "structural"})
		assertStructuralScope(t, train, planChecks)
		rows, ok := train["results"].([]any)
		if !ok || len(rows) != 1 {
			t.Fatalf("want one train result: %v", train)
		}
		row := rows[0].(map[string]any)
		assertStructuralReview(t, row, planChecks, nil)
		if row["outcome"] != "APPROVED" || row["can_transition"] != true ||
			row["blocking_findings"] != float64(0) || row["advisory_findings"] != float64(3) {
			t.Errorf("train readiness changed: %v", row)
		}
		assertDeclaredReviewResponse(t, "releases", "review_train", train)
	})
	t.Run("empty train", func(t *testing.T) {
		train := reviewCall(t, p, "releases", map[string]any{"action": "review_train", "train_label": "missing"})
		assertStructuralScope(t, train, []string{})
		assertDeclaredReviewResponse(t, "releases", "review_train", train)
	})
	current, err := store.GetRelease(t.Context(), release.ID)
	if err != nil || current.Status != "planned" {
		t.Fatalf("review changed the release lifecycle: %v, %v", current, err)
	}
}

func TestStructuralCodeReviewContract(t *testing.T) {
	p, store, root, project, release := scopedFixture(t)
	t.Run("unscoped incomplete parse", func(t *testing.T) {
		path := filepath.Join(root, "broken.go")
		if err := os.WriteFile(path, []byte("package {"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
		})
		obj := reviewCall(t, p, "code", map[string]any{"action": "review", "code_files": path, "root": root, "guidance": "inspect", "async": true})
		checks := append(append([]string{}, textChecks...), "go-syntax-and-function-length", "go-companion-test-presence")
		assertStructuralReview(t, obj, checks, []string{"go-syntax-and-function-length"})
		if !strings.Contains(strings.ToLower(fmt.Sprint(obj["summary"])), "incomplete") {
			t.Errorf("incomplete coverage missing from summary: %v", obj["summary"])
		}
		assertReviewSession(t, obj, "code_review")
		assertDeclaredReviewResponse(t, "code", "review", obj)
	})
	t.Run("unscoped Go test file", func(t *testing.T) {
		path := filepath.Join(root, "example_test.go")
		if err := os.WriteFile(path, []byte("package example\n"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
		})
		obj := reviewCall(t, p, "code", map[string]any{"action": "review", "code_files": path, "root": root, "guidance": "inspect"})
		assertStructuralReview(t, obj, []string{"file-integrity", "marker-patterns", "go-syntax-and-function-length"}, nil)
		assertDeclaredReviewResponse(t, "code", "review", obj)
	})
	for _, async := range []bool{false, true} {
		t.Run(fmt.Sprintf("scoped async=%t", async), func(t *testing.T) {
			obj := reviewCall(t, p, "code", map[string]any{
				"action": "review", "code_files": "review.txt", "root": root, "guidance": "inspect",
				"project_id": project, "release_id": release, "async": async, "base_ref": "HEAD^",
			})
			assertStructuralReview(t, obj, textChecks, nil)
			if obj["disposition"] != "APPROVED" || obj["status"] != "approved" {
				t.Errorf("scoped verdict changed: %v", obj)
			}
			evidence, ok := obj["evidence"].(map[string]any)
			if !ok || evidence["complete"] != true || evidence["reviewed_commit_sha"] == nil {
				t.Fatalf("missing public evidence: %v", obj)
			}
			if _, ok := evidence["score"]; ok {
				t.Error("public evidence contains score")
			}
			latest, err := store.GetLatestReviewResult(t.Context(), release, model.ReviewTypeCode)
			if err != nil || latest == nil || latest.Verdict != "structural_precondition_passed" {
				t.Fatalf("approved deploy evidence was not stored: %v, %v", latest, err)
			}
			var stored map[string]any
			if err := json.Unmarshal([]byte(latest.EvidenceJSON), &stored); err != nil {
				t.Fatal(err)
			}
			if stored["evidence_version"] != float64(2) || stored["coverage"] == nil {
				t.Error("missing stored V2 coverage")
			}
			if async {
				assertReviewSession(t, obj, "code_review")
			}
			assertDeclaredReviewResponse(t, "code", "review", obj)
		})
	}
}

func reviewCall(t *testing.T, p *weftlocal.Plugin, tool string, args map[string]any) map[string]any {
	t.Helper()
	request, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if tool == "code" && args["release_id"] != nil {
		ctx = scopedReviewContext(t)
	}
	raw, err := p.HandleRequest(ctx, tool, request)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func assertStructuralScope(t *testing.T, obj map[string]any, checks []string) {
	t.Helper()
	for key, want := range map[string]any{"review_scope": "structural", "review_method": "rule_based", "content_evaluated": false} {
		if obj[key] != want {
			t.Errorf("%s = %v, want %v", key, obj[key], want)
		}
	}
	if _, ok := obj["score"]; ok {
		t.Error("public review contains score")
	}
	if limitations, ok := obj["limitations"].([]any); !ok || len(limitations) == 0 {
		t.Error("missing review limitations")
	}
	want := make([]any, len(checks))
	for i, check := range checks {
		want[i] = check
	}
	if !reflect.DeepEqual(obj["checks_run"], want) {
		t.Errorf("checks_run = %v, want %v", obj["checks_run"], want)
	}
}

func assertStructuralReview(t *testing.T, obj map[string]any, checks, incomplete []string) {
	t.Helper()
	assertStructuralScope(t, obj, checks)
	if summary, ok := obj["summary"].(string); !ok || !strings.Contains(strings.ToLower(summary), "structural") {
		t.Errorf("missing scope-qualified summary: %v", obj["summary"])
	}
	results, ok := obj["check_results"].([]any)
	if !ok || len(results) != len(checks) {
		t.Errorf("check_results = %v, want one result per invoked check", obj["check_results"])
		return
	}
	for i, check := range checks {
		result, ok := results[i].(map[string]any)
		wantComplete := true
		for _, name := range incomplete {
			if name == check {
				wantComplete = false
			}
		}
		if !ok || result["name"] != check || result["completed"] != wantComplete {
			t.Errorf("check_results[%d] = %v, want %s completed=%t", i, results[i], check, wantComplete)
		}
		if !wantComplete && (result["error"] == nil || result["error"] == "") {
			t.Errorf("check_results[%d] omitted incomplete reason", i)
		}
	}
}

func assertReviewSession(t *testing.T, obj map[string]any, gate string) {
	t.Helper()
	if obj["done"] != true || obj["state"] != "completed" || obj["gate_name"] != gate || obj["session_id"] == nil || obj["session_id"] == "" {
		t.Errorf("invalid inline async result: %v", obj)
	}
}

// The declared output schemas use a small Draft 7 subset. Compare the live
// response against those field constraints without adding a validator dependency.
type reviewResponseSchema struct {
	Type       string                          `json:"type"`
	Const      any                             `json:"const"`
	Required   []string                        `json:"required"`
	Properties map[string]reviewResponseSchema `json:"properties"`
	Items      *reviewResponseSchema           `json:"items"`
	MinItems   int                             `json:"minItems"`
	Not        *reviewResponseSchema           `json:"not"`
}

func (s reviewResponseSchema) validate(value any) bool {
	if s.Const != nil && !reflect.DeepEqual(s.Const, value) {
		return false
	}
	if s.Not != nil && s.Not.validate(value) {
		return false
	}
	if s.Type == "" && len(s.Required) == 0 && len(s.Properties) == 0 {
		return true
	}
	switch s.Type {
	case "", "object":
		obj, ok := value.(map[string]any)
		if !ok {
			return false
		}
		for _, key := range s.Required {
			if _, ok := obj[key]; !ok {
				return false
			}
		}
		for key, schema := range s.Properties {
			if field, ok := obj[key]; ok && !schema.validate(field) {
				return false
			}
		}
		return true
	case "array":
		items, ok := value.([]any)
		if !ok || len(items) < s.MinItems {
			return false
		}
		for _, item := range items {
			if s.Items != nil && !s.Items.validate(item) {
				return false
			}
		}
		return true
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	default:
		return false
	}
}

func assertDeclaredReviewResponse(t *testing.T, tool, action string, obj map[string]any) {
	t.Helper()
	var declarations []reviewResponseSchema
	advertised, err := schemas.Read(tool)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := os.ReadFile(filepath.Join("schemas", "full", tool+".json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{advertised, canonical} {
		var schema struct {
			Responses map[string]reviewResponseSchema `json:"x-weft-response-schemas"`
		}
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		declaration, ok := schema.Responses[action]
		if !ok {
			t.Errorf("%s.%s has no response schema", tool, action)
			return
		}
		declarations = append(declarations, declaration)
	}
	if !reflect.DeepEqual(declarations[0], declarations[1]) {
		t.Errorf("%s.%s canonical and advertised response schemas differ", tool, action)
	}
	declared := declarations[0]
	if !declared.validate(obj) {
		t.Errorf("%s.%s result violates declared schema: %v", tool, action, obj)
	}
	for key, invalid := range map[string]any{"review_scope": nil, "checks_run": nil, "content_evaluated": true, "score": 0.0} {
		mutant := make(map[string]any, len(obj)+1)
		for k, v := range obj {
			mutant[k] = v
		}
		if invalid == nil {
			delete(mutant, key)
		} else {
			mutant[key] = invalid
		}
		if declared.validate(mutant) {
			t.Errorf("%s.%s schema accepted a mutation of %s", tool, action, key)
		}
	}
}

func TestStructuralReviewDiscoveryDescriptions(t *testing.T) {
	raw, err := os.ReadFile("plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type manifestTool struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	var manifest struct {
		Tools  []manifestTool `yaml:"tools"`
		Bundle struct {
			Tools []manifestTool `yaml:"tools"`
		} `yaml:"bundle"`
	}
	if err := yaml.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"code", "releases"} {
		raw, err := os.ReadFile(filepath.Join("schemas", "full", tool+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var canonical struct {
			Description string `json:"description"`
		}
		if err := json.Unmarshal(raw, &canonical); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(canonical.Description, "review_scope") || !strings.Contains(canonical.Description, "checks_run") {
			t.Errorf("%s canonical description omits review scope or checks", tool)
		}
		for _, list := range [][]manifestTool{manifest.Tools, manifest.Bundle.Tools} {
			matches := 0
			for _, entry := range list {
				if entry.Name == tool {
					matches++
					if entry.Description != canonical.Description {
						t.Errorf("%s manifest description differs from the canonical schema", tool)
					}
				}
			}
			if matches != 1 {
				t.Errorf("found %d manifest descriptions for %s, want 1", matches, tool)
			}
		}
	}
}

func TestStructuralCrossReleasePlanReviewContract(t *testing.T) {
	p, store, _, project, _ := scopedFixture(t)
	prerequisite, err := store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: project, Name: "prerequisite release"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(t.Context(), model.CreateRelease{
		ProjectID: project, Name: "cross-release plan", Labels: []string{"train:cross-release"},
	})
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.CreateTask(t.Context(), model.CreateTask{
		ProjectID: project, ReleaseID: prerequisite.ID, Title: "Prerequisite",
	})
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.CreateTask(t.Context(), model.CreateTask{
		ProjectID: project, ReleaseID: release.ID, Title: "Implementation", Description: "Backlog",
		AcceptanceCriteria: "Verify the output", EstimatedHours: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTaskDependency(t.Context(), model.CreateTaskDependency{TaskID: source.ID, DependsOnTaskID: target.ID}); err != nil {
		t.Fatal(err)
	}

	for _, async := range []bool{false, true} {
		t.Run(fmt.Sprintf("async=%t", async), func(t *testing.T) {
			obj := reviewCall(t, p, "releases", map[string]any{"action": "review", "release_id": release.ID, "async": async})
			assertStructuralReview(t, obj, planChecks, nil)
			if obj["disposition"] != "APPROVED" || obj["passed"] != true {
				t.Errorf("advisories changed plan disposition: %v", obj)
			}
			seen := make(map[plangate.RuleID]bool)
			for _, raw := range obj["findings"].([]any) {
				finding := raw.(map[string]any)
				id, _ := finding["rule_id"].(string)
				if id == "" {
					continue
				}
				rule := plangate.RuleID(id)
				message, _ := finding["message"].(string)
				recommendation, _ := finding["recommendation"].(string)
				if finding["task_id"] != source.ID || finding["severity"] != "INFO" || finding["source"] != "deterministic" ||
					finding["action_class"] != nil || recommendation == "" || seen[rule] {
					t.Errorf("invalid advisory projection: %v", finding)
				}
				if rule == plangate.RuleCrossReleaseDependencyMissing && !strings.Contains(message, target.ID) {
					t.Errorf("missing prerequisite task in advisory: %v", finding)
				}
				seen[rule] = true
			}
			if len(seen) != 2 || !seen[plangate.RuleCrossReleaseDependencyMissing] || !seen[plangate.RuleStaleMembershipText] {
				t.Errorf("missing cross-release or membership advisory: %v", obj)
			}
			if async {
				assertReviewSession(t, obj, "plan_review")
			}
			assertDeclaredReviewResponse(t, "releases", "review", obj)
		})
	}

	train := reviewCall(t, p, "releases", map[string]any{"action": "review_train", "train_label": "cross-release"})
	assertStructuralScope(t, train, planChecks)
	rows, ok := train["results"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("want one train release: %v", train)
	}
	row := rows[0].(map[string]any)
	assertStructuralReview(t, row, planChecks, nil)
	if row["outcome"] != "APPROVED" || row["can_transition"] != true ||
		row["blocking_findings"] != float64(0) || row["advisory_findings"] != float64(3) {
		t.Errorf("expected two additional advisories and unchanged train readiness: %v", row)
	}
	assertDeclaredReviewResponse(t, "releases", "review_train", train)
	current, err := store.GetRelease(t.Context(), release.ID)
	if err != nil || current.Status != "planned" {
		t.Fatalf("review changed the release lifecycle: %v, %v", current, err)
	}
}
