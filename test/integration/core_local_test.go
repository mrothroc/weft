package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/config"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// testPlugin creates a Plugin backed by a temporary SQLite database.
func testPlugin(t *testing.T) *weftlocal.Plugin {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	p, err := weftlocal.New(dbPath)
	if err != nil {
		t.Fatalf("creating plugin: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// sendRequest dispatches a tool request and returns the parsed response.
func sendRequest(t *testing.T, p *weftlocal.Plugin, tool, action string, extra map[string]any) map[string]any {
	t.Helper()
	params := map[string]any{"action": action}
	for k, v := range extra {
		params[k] = v
	}
	data, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	resp, err := p.HandleRequest(context.Background(), tool, data)
	if err != nil {
		t.Fatalf("HandleRequest(%s, %s): %v", tool, action, err)
	}
	var result map[string]any
	if err := json.Unmarshal(resp, &result); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	return result
}

func TestCoreWithWeftLocal(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	var projectID, releaseID, taskID string

	t.Run("Config", func(t *testing.T) {
		cfg := config.Default()
		if cfg.Process != "" {
			t.Fatalf("expected default process to be empty, got %q", cfg.Process)
		}
		cfg.Plugins = map[string]config.PluginConfig{
			"weft-local": {"gates": true},
		}
		pc := cfg.Plugins["weft-local"]
		if !pc["gates"] {
			t.Fatal("expected gates enabled in plugin config")
		}
	})

	t.Run("CreateProject", func(t *testing.T) {
		result := sendRequest(t, p, "projects", "create", map[string]any{
			"name":        "Integration Test Project",
			"description": "End-to-end lifecycle test",
		})
		id, ok := result["id"].(string)
		if !ok || id == "" {
			t.Fatal("expected non-empty project id")
		}
		projectID = id

		if name, _ := result["name"].(string); name != "Integration Test Project" {
			t.Errorf("expected project name %q, got %q", "Integration Test Project", name)
		}
	})

	t.Run("CreateRelease", func(t *testing.T) {
		if projectID == "" {
			t.Fatal("no project_id from previous step")
		}
		result := sendRequest(t, p, "releases", "create", map[string]any{
			"project_id":  projectID,
			"name":        "v1.0.0",
			"description": "First release",
		})
		id, ok := result["id"].(string)
		if !ok || id == "" {
			t.Fatal("expected non-empty release id")
		}
		releaseID = id

		if name, _ := result["name"].(string); name != "v1.0.0" {
			t.Errorf("expected release name %q, got %q", "v1.0.0", name)
		}
	})

	t.Run("CreateTask", func(t *testing.T) {
		if projectID == "" {
			t.Fatal("no project_id from previous step")
		}
		result := sendRequest(t, p, "tasks", "create", map[string]any{
			"project_id":  projectID,
			"release_id":  releaseID,
			"name":        "Implement feature X",
			"description": "Full implementation of feature X",
			"priority":    "high",
		})
		id, ok := result["id"].(string)
		if !ok || id == "" {
			t.Fatal("expected non-empty task id")
		}
		taskID = id

		if status, _ := result["status"].(string); status != "todo" {
			t.Errorf("expected initial status %q, got %q", "todo", status)
		}
	})

	t.Run("TaskLifecycle", func(t *testing.T) {
		if taskID == "" {
			t.Fatal("no task_id from previous step")
		}

		sendRequest(t, p, "releases", "update", map[string]any{
			"release_id": releaseID,
			"status":     "in_progress",
		})

		// Claim task.
		claimed := sendRequest(t, p, "tasks", "claim", map[string]any{
			"id":       taskID,
			"agent_id": "integration-agent",
		})
		if status, _ := claimed["status"].(string); status != "claimed" {
			t.Errorf("expected status %q after claim, got %q", "claimed", status)
		}

		// Log progress.
		progressed := sendRequest(t, p, "tasks", "log_progress", map[string]any{
			"id":         taskID,
			"agent_id":   "integration-agent",
			"percentage": 50,
			"notes":      "halfway done",
		})
		if status, _ := progressed["status"].(string); status != "claimed" {
			t.Errorf("expected status %q after progress, got %q", "claimed", status)
		}

		working := sendRequest(t, p, "tasks", "update", map[string]any{
			"id":     taskID,
			"status": "in_progress",
		})
		if status, _ := working["status"].(string); status != "in_progress" {
			t.Fatalf("expected status %q after work entry, got %q", "in_progress", status)
		}

		// Complete task.
		completed := sendRequest(t, p, "tasks", "complete", map[string]any{
			"id":       taskID,
			"agent_id": "integration-agent",
			"summary":  "Feature X fully implemented",
		})
		if status, _ := completed["status"].(string); status != "completed" {
			t.Errorf("expected status %q after complete, got %q", "completed", status)
		}

		// Verify completion via get.
		got := sendRequest(t, p, "tasks", "get", map[string]any{
			"id": taskID,
		})
		if status, _ := got["status"].(string); status != "completed" {
			t.Errorf("expected status %q on get, got %q", "completed", status)
		}
	})

	t.Run("GateExecution", func(t *testing.T) {
		runner := gate.NewGateRunner(nil)

		// Create a plan structure gate family matching the weft-local structural
		// gate pattern: checks that a design doc has the three required sections
		// (problem_analysis, proposed_solution, implementation_plan).
		planFamily := &singleGateFamily{
			name:  "plan-structure",
			stage: "verification",
			gates: []gate.Gate{&planStructureGate{}},
		}

		// Valid design document with all required sections.
		validDoc := map[string]any{
			"problem_analysis": map[string]any{
				"context":      "We need a feature for X",
				"requirements": map[string]any{"must": "do Y"},
				"constraints":  []string{"time", "budget"},
			},
			"proposed_solution": map[string]any{
				"approach":     "Implement using pattern Z with detailed architecture",
				"architecture": map[string]any{"layers": []string{"api", "service", "storage"}},
				"alternatives": []string{"considered A", "considered B"},
			},
			"implementation_plan": map[string]any{
				"phases": []map[string]any{
					{"name": "phase 1", "tasks": []string{"setup", "scaffold"}},
					{"name": "phase 2", "tasks": []string{"implement", "test"}},
				},
			},
		}

		output := gate.StageOutput{Stage: "verification", Data: validDoc}
		result, err := runner.Run(ctx, planFamily, output)
		if err != nil {
			t.Fatalf("gate Run: %v", err)
		}
		if !result.Accepted {
			t.Errorf("expected valid design to pass gate; violations: %v", result.Violations)
		}
		if result.GateFamilyName != "plan-structure" {
			t.Errorf("expected family name %q, got %q", "plan-structure", result.GateFamilyName)
		}

		// Invalid design document: missing required sections.
		invalidDoc := map[string]any{
			"problem_analysis": "exists",
			// missing proposed_solution and implementation_plan
		}
		invalidOutput := gate.StageOutput{Stage: "verification", Data: invalidDoc}
		invalidResult, err := runner.Run(ctx, planFamily, invalidOutput)
		if err != nil {
			t.Fatalf("gate Run (invalid): %v", err)
		}
		if invalidResult.Accepted {
			t.Error("expected invalid design to be rejected")
		}
		if len(invalidResult.Violations) < 2 {
			t.Errorf("expected at least 2 violations for missing sections, got %d", len(invalidResult.Violations))
		}
	})

}

// singleGateFamily is a helper that wraps a subset of gates into a GateFamily.
type singleGateFamily struct {
	name  string
	stage string
	gates []gate.Gate
}

func (f *singleGateFamily) Name() string       { return f.name }
func (f *singleGateFamily) Stage() string      { return f.stage }
func (f *singleGateFamily) Gates() []gate.Gate { return f.gates }

// planStructureGate mirrors the weft-local PlanStructureGate: it checks that
// a design document (map[string]any) contains the three required sections.
type planStructureGate struct{}

var requiredSections = []string{"problem_analysis", "proposed_solution", "implementation_plan"}

func (g *planStructureGate) Name() string        { return "PlanStructureGate" }
func (g *planStructureGate) Type() gate.GateType { return gate.Deterministic }

func (g *planStructureGate) Check(_ context.Context, output gate.StageOutput) (gate.GateResult, error) {
	doc, ok := output.Data.(map[string]any)
	if !ok {
		return gate.GateResult{}, fmt.Errorf("PlanStructureGate: expected map[string]any, got %T", output.Data)
	}

	var violations []gate.Violation
	for _, section := range requiredSections {
		val, exists := doc[section]
		if !exists {
			violations = append(violations, gate.Violation{
				Type:        "completeness",
				Description: fmt.Sprintf("missing required section %q", section),
				Severity:    "critical",
			})
			continue
		}
		if val == nil || val == "" {
			violations = append(violations, gate.Violation{
				Type:        "completeness",
				Description: fmt.Sprintf("section %q is present but empty", section),
				Severity:    "high",
			})
		}
	}

	return gate.GateResult{
		Passed:     len(violations) == 0,
		GateName:   g.Name(),
		Violations: violations,
	}, nil
}
