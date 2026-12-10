// Package weftlocal — SDLC gate protocol integration tests.
//
// These tests verify that the full SDLC gate set (design/structural,
// code/static, plan/completeness, plan/design-coverage) evaluates correctly
// via the internal/plugin protocol, including finding content, scoring, and
// disposition. They were moved here from internal/plugin/register_gates_test.go
// and internal/plugin/gate_parity_test.go as part of the R2 core-purity
// lockdown, because verifying plugin-owned gate
// output belongs in the plugin package.
package weftlocal

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/gateprovider"
	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	plangate "wefthq.dev/weft/plugins/weft-local/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/review"
)

// sdlcRegistryForTest builds a GateRegistry with the full SDLC provider set.
func sdlcRegistryForTest(t *testing.T) *process.GateRegistry {
	t.Helper()
	registry := process.NewGateRegistry()
	provider := gateprovider.SDLCGateProvider{}
	registry.RegisterGates("design", process.CommonProcess, provider.DesignGates())
	registry.RegisterGates("code", process.CommonProcess, provider.CodeGates())
	registry.RegisterGates("plan", process.CommonProcess, provider.PlanGates())
	return registry
}

// gateProtocolParams is the JSON structure the gate handler expects.
type gateProtocolParams struct {
	GateName string          `json:"gate_name"`
	Input    json.RawMessage `json:"input"`
}

// gateProtocolResult is the gate handler's response shape.
type gateProtocolResult struct {
	GateName    string           `json:"gate_name"`
	Findings    []map[string]any `json:"findings"`
	Score       float64          `json:"score"`
	Disposition string           `json:"disposition"`
}

func findingField(f map[string]any, key string) string {
	v, _ := f[key].(string)
	return v
}

// evaluateViaGateProtocol runs a gate evaluation through the full plugin protocol
// (RegisterBuiltinGates → EmbeddedTransport.Send).
func evaluateViaGateProtocol(t *testing.T, gateName string, input any) gateProtocolResult {
	t.Helper()

	transport := plugin.NewEmbeddedTransport()
	if err := plugin.RegisterBuiltinGates(transport, sdlcRegistryForTest(t)); err != nil {
		t.Fatalf("RegisterBuiltinGates: %v", err)
	}

	inputJSON, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	paramsJSON, err := json.Marshal(gateProtocolParams{GateName: gateName, Input: inputJSON})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}

	req := &plugin.Request{
		Type:      plugin.TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		Params:    paramsJSON,
		RequestID: "test-" + gateName,
	}
	resp, err := transport.Send(context.Background(), req)
	if err != nil {
		t.Fatalf("transport.Send error: %v", err)
	}

	var result gateProtocolResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	return result
}

// ---------------------------------------------------------------------------
// TestBuiltinGateRegistration: gate-name routing, finding presence,
// disposition, and score (including severity-cap for completeness gate).
// ---------------------------------------------------------------------------

func TestBuiltinGateRegistration(t *testing.T) {
	tests := []struct {
		name     string
		gateName string
		input    any
		wantGate string
	}{
		{
			name:     "design/structural",
			gateName: "structural",
			input: designgate.DesignInput{
				Document: map[string]interface{}{
					"problem_analysis": "some analysis",
					// missing proposed_solution and implementation_plan
				},
				TaskID: "task-1",
			},
			wantGate: "StructuralGate",
		},
		{
			name:     "code/static",
			gateName: "static",
			input: codegate.CodeInput{
				Files: []codegate.CodeFile{
					{
						Path:    "/nonexistent/test-file.go",
						Content: "package main\n// TODO: fix this\n",
					},
				},
			},
			wantGate: "code-static",
		},
		{
			name:     "plan/completeness",
			gateName: "completeness",
			input: plangate.PlanInput{
				Tasks: []plangate.PlanTask{
					{
						ID:                 "t1",
						Title:              "Task without AC",
						AcceptanceCriteria: "",
					},
				},
			},
			wantGate: "plan-completeness",
		},
		{
			name:     "plan/design-coverage",
			gateName: "design-coverage",
			input: plangate.PlanInput{
				Tasks: []plangate.PlanTask{
					{
						ID:          "t1",
						Title:       "Shared migration foundation",
						Description: "High fan-out task",
						Status:      "todo",
					},
					{ID: "t2", Title: "Dependent 1", Status: "todo", DependsOn: []string{"t1"}},
					{ID: "t3", Title: "Dependent 2", Status: "todo", DependsOn: []string{"t1"}},
					{ID: "t4", Title: "Dependent 3", Status: "todo", DependsOn: []string{"t1"}},
				},
			},
			wantGate: "plan-design-coverage",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := evaluateViaGateProtocol(t, tt.gateName, tt.input)

			if result.GateName != tt.wantGate {
				t.Errorf("gate_name = %q, want %q", result.GateName, tt.wantGate)
			}

			if len(result.Findings) == 0 {
				t.Error("expected findings from gate evaluation, got none")
			}

			if result.Disposition != "APPROVED" && result.Disposition != "NEEDS_REVISION" {
				t.Errorf("unexpected disposition %q", result.Disposition)
			}

			if tt.gateName == "completeness" {
				// completeness gate uses severity-cap scoring — CRITICAL/HIGH findings
				// produce score 999.0 (SeverityCapBlockingScore).
				if result.Score != review.SeverityCapBlockingScore {
					t.Errorf("score %f, want severity-cap blocking score %f", result.Score, review.SeverityCapBlockingScore)
				}
			} else if result.Score < 0 || result.Score > 100 {
				t.Errorf("score %f out of range [0, 100]", result.Score)
			}
		})
	}
}

// TestBuiltinGateRegistration_AllFourGatesRegistered verifies that all four
// gate names respond without NOT_FOUND errors.
func TestBuiltinGateRegistration_AllFourGatesRegistered(t *testing.T) {
	transport := plugin.NewEmbeddedTransport()
	if err := plugin.RegisterBuiltinGates(transport, sdlcRegistryForTest(t)); err != nil {
		t.Fatalf("RegisterBuiltinGates: %v", err)
	}

	gateNames := []string{"structural", "static", "completeness", "design-coverage"}
	for _, name := range gateNames {
		t.Run(name, func(t *testing.T) {
			var inputJSON json.RawMessage
			switch name {
			case "structural":
				inputJSON, _ = json.Marshal(designgate.DesignInput{
					Document: map[string]interface{}{"problem_analysis": "x"},
				})
			case "static":
				inputJSON, _ = json.Marshal(codegate.CodeInput{
					Files: []codegate.CodeFile{{Path: "test.py", Content: "# TODO: exercise static gate"}},
				})
			case "completeness", "design-coverage":
				inputJSON, _ = json.Marshal(plangate.PlanInput{
					Tasks: []plangate.PlanTask{{ID: "t1", Title: "test"}},
				})
			}

			params, _ := json.Marshal(gateProtocolParams{GateName: name, Input: inputJSON})
			req := &plugin.Request{
				Type:      plugin.TypeRequest,
				Component: "gates",
				Method:    "evaluate",
				Params:    params,
				RequestID: "check-" + name,
			}

			resp, err := transport.Send(context.Background(), req)
			if err != nil {
				t.Fatalf("gate %q: transport.Send error: %v", name, err)
			}

			var result gateProtocolResult
			if err := json.Unmarshal(resp.Result, &result); err != nil {
				t.Fatalf("gate %q: unmarshal result: %v", name, err)
			}

			if result.Findings == nil {
				t.Errorf("gate %q: findings is nil, expected non-nil slice", name)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// TestGateParity: direct gate Check vs protocol evaluation produce identical
// results for all four SDLC gate types.
// ---------------------------------------------------------------------------

func TestGateParity(t *testing.T) {
	t.Run("design/structural", testParityDesignStructural)
	t.Run("code/static", testParityCodeStatic)
	t.Run("plan/completeness", testParityPlanCompleteness)
	t.Run("plan/design-coverage", testParityPlanDesignCoverage)
}

func testParityDesignStructural(t *testing.T) {
	input := designgate.DesignInput{
		Document: map[string]interface{}{
			"problem_analysis": "We need to redesign the authentication flow to support OAuth2.",
			"proposed_solution": map[string]interface{}{
				"approach": "Use authorization code grant flow",
				// missing alternatives_considered
			},
			// missing implementation_plan
		},
		TaskID: "parity-design-1",
	}

	g := designgate.NewStructuralGate()
	// The protocol arm does not score the gate in isolation. JSONGateFactory
	// wraps the same gate in review.NewPipeline, and StructuralGate declares
	// four categories, so that pipeline renormalizes. review.Score is the
	// fully-evaluated path and returns the pre-coverage number (67.5 here).
	// The correct number is the pipeline's: the wire path is the one callers
	// receive, and the direct arm only matched it while sum(weights) was 1.0
	// and no gate declared. Drive the same pipeline the protocol factory
	// builds, so both arms apply coverage. Do not loosen the comparison.
	direct, err := review.NewPipeline(g.Name(), designgate.DesignDimensions, designgate.DefaultThreshold, g).Run(context.Background(), input)
	if err != nil {
		t.Fatalf("direct pipeline error: %v", err)
	}
	directFindings := direct.Findings
	if directFindings == nil {
		directFindings = []review.Finding{}
	}
	directScore := direct.Score
	directDisposition := direct.Disposition

	protocolResult := evaluateViaGateProtocol(t, "structural", input)
	compareParityResults(t, directFindings, directScore, directDisposition, protocolResult)
}

func testParityCodeStatic(t *testing.T) {
	input := codegate.CodeInput{
		Files: []codegate.CodeFile{
			{
				Path: "/nonexistent/parity_test_file.go",
				Content: `package main

import "fmt"

// TODO: clean up this handler
func main() {
	apiKey := "sk-test-1234567890abcdef"
	fmt.Println(apiKey)
}
`,
			},
		},
	}

	g := codegate.NewStaticGate()
	directFindings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("direct Check error: %v", err)
	}
	if directFindings == nil {
		directFindings = []review.Finding{}
	}
	directScore := review.Score(directFindings, codegate.CodeDimensions)
	directDisposition := review.DeriveDisposition(directScore, codegate.DefaultThreshold)

	if len(directFindings) < 2 {
		t.Fatalf("expected at least 2 direct findings, got %d: %+v", len(directFindings), directFindings)
	}

	protocolResult := evaluateViaGateProtocol(t, "static", input)
	compareParityResults(t, directFindings, directScore, directDisposition, protocolResult)
}

func testParityPlanCompleteness(t *testing.T) {
	input := plangate.PlanInput{
		Tasks: []plangate.PlanTask{
			{ID: "t1", Title: "Implement auth service handler", AcceptanceCriteria: "", EstimatedHours: 0, Status: "todo"},
			{ID: "t2", Title: "Build data service component", AcceptanceCriteria: "Must handle 1000 rps", EstimatedHours: 8, DependsOn: []string{"t1"}, Status: "todo"},
			{ID: "t3", Title: "Create notification service module", AcceptanceCriteria: "", EstimatedHours: 0, DependsOn: []string{"t1"}, Status: "todo"},
			{ID: "t4", Title: "Deploy worker adapter", AcceptanceCriteria: "Deploys in under 5 minutes", EstimatedHours: 4, DependsOn: []string{"t2", "t3"}, Status: "todo"},
		},
	}

	g := plangate.NewCompletenessGate()
	directFindings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("direct Check error: %v", err)
	}
	if directFindings == nil {
		directFindings = []review.Finding{}
	}
	directScore := review.Score(directFindings, plangate.PlanDimensions)
	directDisposition := review.DeriveDisposition(directScore, plangate.DefaultThreshold)

	if len(directFindings) == 0 {
		t.Fatal("expected direct findings for incomplete plan, got none")
	}

	protocolResult := evaluateViaGateProtocol(t, "completeness", input)
	compareParityResults(t, directFindings, directScore, directDisposition, protocolResult)
}

func testParityPlanDesignCoverage(t *testing.T) {
	input := plangate.PlanInput{
		Tasks: []plangate.PlanTask{
			{ID: "t1", Title: "Migrate legacy database to new schema", Description: "Requires significant infrastructure changes", Priority: "critical", Status: "todo"},
			{ID: "t2", Title: "Refactor API gateway", Description: "", Priority: "high", Status: "todo", DependsOn: []string{"t1"}},
			{ID: "t3", Title: "Update client library", Description: "", Priority: "low", Status: "todo", DependsOn: []string{"t1"}},
			{ID: "t4", Title: "Add monitoring dashboards", Description: "", Priority: "medium", Status: "todo", DependsOn: []string{"t1"}},
		},
	}

	g := plangate.NewDesignCoverageGate()
	directFindings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("direct Check error: %v", err)
	}
	if directFindings == nil {
		directFindings = []review.Finding{}
	}
	directScore := review.Score(directFindings, plangate.PlanDimensions)
	directDisposition := review.DeriveDisposition(directScore, plangate.DefaultThreshold)

	if len(directFindings) < 3 {
		t.Fatalf("expected at least 3 direct findings, got %d: %+v", len(directFindings), directFindings)
	}

	protocolResult := evaluateViaGateProtocol(t, "design-coverage", input)
	compareParityResults(t, directFindings, directScore, directDisposition, protocolResult)
}

// compareParityResults asserts that findings count, each finding's fields,
// score, and disposition are identical between direct and protocol paths.
func compareParityResults(t *testing.T, directFindings []review.Finding, directScore float64, directDisposition string, protocol gateProtocolResult) {
	t.Helper()

	if len(directFindings) != len(protocol.Findings) {
		t.Fatalf("findings count mismatch: direct=%d protocol=%d\n  direct: %+v\n  protocol: %+v",
			len(directFindings), len(protocol.Findings), directFindings, protocol.Findings)
	}

	for i, df := range directFindings {
		pf := protocol.Findings[i]
		if df.Severity != findingField(pf, "severity") {
			t.Errorf("finding[%d] severity: direct=%q protocol=%q", i, df.Severity, findingField(pf, "severity"))
		}
		if df.Category != findingField(pf, "category") {
			t.Errorf("finding[%d] category: direct=%q protocol=%q", i, df.Category, findingField(pf, "category"))
		}
		if df.Message != findingField(pf, "message") {
			t.Errorf("finding[%d] message: direct=%q protocol=%q", i, df.Message, findingField(pf, "message"))
		}
		if df.RecommendationText() != findingField(pf, "recommendation") {
			t.Errorf("finding[%d] recommendation: direct=%q protocol=%q", i, df.RecommendationText(), findingField(pf, "recommendation"))
		}
	}

	if directScore != protocol.Score {
		t.Errorf("score mismatch: direct=%f protocol=%f", directScore, protocol.Score)
	}

	if directDisposition != protocol.Disposition {
		t.Errorf("disposition mismatch: direct=%q protocol=%q", directDisposition, protocol.Disposition)
	}
}
