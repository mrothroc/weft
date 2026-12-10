package review_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/gates/code"
	structural "wefthq.dev/weft/plugins/weft-local/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/acceptance"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	pluginreview "wefthq.dev/weft/plugins/weft-local/review"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

func findingWire(t *testing.T, finding review.Finding) map[string]any {
	t.Helper()
	data, err := json.Marshal(finding)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func requireOpenAPIFinding(t *testing.T, findings []review.Finding, category, severity, action string) map[string]any {
	t.Helper()
	if len(findings) != 1 {
		t.Fatalf("expected one finding, got %+v", findings)
	}
	fields := findingWire(t, findings[0])
	schemas := loadGateOpenAPI(t).Components.Schemas
	for _, field := range []string{"severity", "action_class", "source"} {
		property := schemas["Finding"].Properties[field]
		var allowed []string
		const prefix = "#/components/schemas/"
		switch {
		case property["$ref"] != nil:
			ref, ok := property["$ref"].(string)
			if !ok || !strings.HasPrefix(ref, prefix) {
				t.Fatalf("Finding.%s has an invalid schema reference: %v", field, property["$ref"])
			}
			allowed = schemas[strings.TrimPrefix(ref, prefix)].Enum
		case property["enum"] != nil:
			values, ok := property["enum"].([]any)
			if !ok {
				t.Fatalf("Finding.%s has a malformed inline enum: %v", field, property["enum"])
			}
			for _, value := range values {
				label, ok := value.(string)
				if !ok {
					t.Fatalf("Finding.%s has a non-string enum value: %v", field, value)
				}
				allowed = append(allowed, label)
			}
		}
		if len(allowed) == 0 {
			t.Fatalf("Finding.%s has no OpenAPI enum", field)
		}
		value, present := fields[field]
		if present || field == "severity" {
			if label, ok := value.(string); !ok || !slices.Contains(allowed, label) {
				t.Errorf("Finding.%s = %q outside OpenAPI enum %v", field, value, allowed)
			}
		}
	}
	if fields["category"] != category || fields["severity"] != severity {
		t.Errorf("finding category/severity = %q/%q, want %q/%q", fields["category"], fields["severity"], category, severity)
	}
	if value, ok := fields["action_class"]; ok != (action != "") || (ok && value != action) {
		t.Errorf("finding action_class = %q, want %q", value, action)
	}
	return fields
}

func refusedPermission() gates.DesignApprovalInput {
	return gates.DesignPermissionInput("design", designapproval.Resolution{Rule: "approval_required"})
}

func TestDesignPermissionInput_FindingOpenAPI(t *testing.T) {
	input := refusedPermission()
	requireOpenAPIFinding(t, input.ReviewFindings, "review", "HIGH", "HUMAN_DECISION")
	result, err := gates.NewDesignReviewCleanGate().Check(t.Context(), gate.StageOutput{Data: input})
	if err != nil || result.Passed || len(result.Violations) == 0 {
		t.Fatalf("refused permission = %+v, %v", result, err)
	}
	violation := result.Violations[0]
	if violation.Severity != "high" || !strings.Contains(violation.Description, "[high]") {
		t.Errorf("neutral violation changed: %+v", violation)
	}
}

type permissionFindingGate struct {
	findings []review.Finding
}

func (g permissionFindingGate) Name() string { return "permission" }
func (g permissionFindingGate) Check(context.Context, struct{}) ([]review.Finding, error) {
	return g.findings, nil
}

func TestPipeline_FindingSeverityOpenAPI(t *testing.T) {
	for _, severity := range []string{"CRITICAL", "HIGH", "MEDIUM", "LOW", "INFO"} {
		t.Run(severity, func(t *testing.T) {
			component := permissionFindingGate{findings: refusedPermission().ReviewFindings}
			rawSeverity := " " + strings.ToLower(severity) + " "
			component.findings[0].Severity = rawSeverity
			dimensions := []review.Dimension{{Name: "review", Weight: 1}}
			pipeline := review.NewPipeline("local", dimensions, 70, component)
			result, err := pipeline.Run(t.Context(), struct{}{})
			if err != nil || result.UnableToEvaluate {
				t.Fatalf("scored pipeline = %+v, %v", result, err)
			}
			requireOpenAPIFinding(t, result.Findings, "review", severity, "HUMAN_DECISION")
			if component.findings[0].Severity != rawSeverity {
				t.Errorf("pipeline mutated component findings: %+v", component.findings)
			}

			unjudged := &unjudgedSchemaGate{fakeGate{name: "unjudged", findings: component.findings}}
			result, err = review.NewPipeline("local", dimensions, 70, unjudged).Run(t.Context(), struct{}{})
			if err != nil || !result.UnableToEvaluate {
				t.Fatalf("unjudged pipeline = %+v, %v", result, err)
			}
			requireOpenAPIFinding(t, result.Findings, "review", severity, "HUMAN_DECISION")
		})
	}
}

type findingRouter struct {
	details json.RawMessage
}

func (findingRouter) HasReviewProvider() bool { return true }
func (r findingRouter) EvaluateGate(_ context.Context, req *process.GateRouteRequest) (*coreresult.Result, error) {
	return &coreresult.Result{GateName: req.GateName, Details: r.details}, nil
}

func verifyFindingDetails(t *testing.T, details json.RawMessage) []review.Finding {
	t.Helper()
	before := bytes.Clone(details)
	verifier := runtimegates.NewStochasticACVerifier(findingRouter{details: details})
	findings, _, err := verifier.Verify(t.Context(), acceptance.StochasticInput{Root: t.TempDir(), AcceptanceCriteria: "must return the expected value"})
	if err != nil || !bytes.Equal(before, details) {
		t.Fatalf("verifier changed input or failed: %s, %v", details, err)
	}
	return findings
}

const rejectedWithoutFindings = `{"source":"provider","findings":[],"disposition":"NEEDS_REVISION","summary":"missing behavior"}`

func TestStochasticACVerifier_FindingOpenAPI(t *testing.T) {
	t.Run("fallback", func(t *testing.T) {
		findings := verifyFindingDetails(t, json.RawMessage(rejectedWithoutFindings))
		requireOpenAPIFinding(t, findings, "completion_evidence", "CRITICAL", "AUTO_FIX")
	})
	t.Run("legacy_provider", func(t *testing.T) {
		details := json.RawMessage(`{"findings":[{"category":"behavior","message":"repair","severity":" high ","action_class":"MUST_FIX","source":"context"}]}`)
		fields := requireOpenAPIFinding(t, verifyFindingDetails(t, details), "behavior", "HIGH", "AUTO_FIX")
		if fields["source"] != "context" {
			t.Errorf("provider source not preserved: %v", fields)
		}
	})
}

func TestAcceptanceCheckGate_FindingOpenAPI(t *testing.T) {
	g := &acceptance.AcceptanceCheckGate{}
	environment, err := g.Check(t.Context(), acceptance.AcceptanceInput{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	requireOpenAPIFinding(t, environment, "environment", "INFO", "HUMAN_DECISION")

	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-q", "--allow-empty", "-m", "fixture"}} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	findings, err := g.Check(t.Context(), acceptance.AcceptanceInput{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	requireOpenAPIFinding(t, findings, "completion_evidence", "CRITICAL", "AUTO_FIX")
	if err := os.WriteFile(filepath.Join(root, "unrelated.txt"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	findings, err = g.Check(t.Context(), acceptance.AcceptanceInput{Root: root, AcceptanceCriteria: "Update `api/contract.yaml`"})
	if err != nil {
		t.Fatal(err)
	}
	requireOpenAPIFinding(t, findings, "completion_evidence", "CRITICAL", "AUTO_FIX")
}

func TestManagedGateMissingEvidence_FindingOpenAPI(t *testing.T) {
	for name, run := range map[string]process.LocalGateFunc{
		"acceptance_check": runtimegates.NewAcceptanceCheckGateRunner("").AsLocalGateFunc(),
		"verification":     runtimegates.NewVerificationGateRunner("").AsLocalGateFunc(),
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			commit := strings.Repeat("a", 40)
			reference := executor.WorkspaceResultRef{RepositoryCommonDir: root, Branch: "refs/heads/weft/lease/fixture", BaseCommit: commit, HeadCommit: commit}
			evidence := worker.WorkflowGateInput{Root: root, WorkspaceManaged: true, WorkspaceSnapshot: &executor.WorkspaceGateSnapshot{Managed: true, ResultRef: reference}}
			wire, handled, err := run(t.Context(), name, evidence)
			if err != nil || !handled || wire == nil || wire.Passed {
				t.Fatalf("missing evidence result = %+v, %v, %v", wire, handled, err)
			}
			result, err := review.FromCoreResult(*wire)
			if err != nil || result.Disposition != review.DispositionNeedsRevision {
				t.Fatalf("missing evidence review = %+v, %v", result, err)
			}
			requireOpenAPIFinding(t, result.Findings, "completion_evidence", "HIGH", "AUTO_FIX")
			violations := []gate.Violation{{Type: result.Findings[0].Category}}
			annotations := []any{workflow.ViolationPolicy{ActionClass: result.Findings[0].ActionClass}}
			auto, escalate := workflow.NewProvider().PartitionIndices(name, violations, annotations)
			if !slices.Equal(auto, []int{0}) || len(escalate) != 0 {
				t.Errorf("completion finding partition = %v, %v", auto, escalate)
			}
		})
	}
}

func TestSecurityHeuristicGate_FindingOpenAPI(t *testing.T) {
	input := design.DesignInput{Document: map[string]interface{}{"proposed_solution": "Store PII in plaintext."}}
	findings, err := design.NewSecurityHeuristicGate().Check(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	requireOpenAPIFinding(t, findings, "Security", "CRITICAL", "AUTO_FIX")
	input.ProjectID = "project"
	noHits := func(context.Context, string, string, int) ([]structural.DecisionSummary, error) { return nil, nil }
	result, err := structural.NewDesignReviewPipeline("local", noHits).Run(t.Context(), input)
	if err != nil || result.Disposition != review.DispositionNeedsRevision {
		t.Fatalf("security finding did not require revision: %+v, %v", result, err)
	}
	for _, finding := range result.Findings {
		if finding.Category == "Security" {
			requireOpenAPIFinding(t, []review.Finding{finding}, "Security", "CRITICAL", "AUTO_FIX")
			return
		}
	}
	t.Fatal("structural pipeline omitted its security finding")
}

func TestFindingOptionalFieldsWireCompatibility(t *testing.T) {
	skipped := pluginreview.GateSubcheckSkippedFinding("plan_review", "dependencies", nil)
	if fields := findingWire(t, skipped); fields["source"] != "context" {
		t.Errorf("skipped finding lost its source: %v", fields)
	}
	findings, err := code.NewStaticGate().Check(t.Context(), code.CodeInput{Files: []code.CodeFile{{Path: "readme.md", Content: "TODO: document this"}}})
	if err != nil || len(findings) != 1 {
		t.Fatalf("static findings = %+v, %v", findings, err)
	}
	findings[0].File, findings[0].Line = "readme.md", 1
	fields := findingWire(t, findings[0])
	recommendation, ok := fields["recommendation"].(string)
	if !ok || recommendation == "" || fields["file"] != "readme.md" || fields["line"] != float64(1) {
		t.Errorf("finding lost its advice or flat coordinates: %v", fields)
	}
	if _, present := fields["location"]; present {
		t.Errorf("finding emitted nested location: %v", fields)
	}
	fallback := verifyFindingDetails(t, json.RawMessage(rejectedWithoutFindings))
	if len(fallback) != 1 || findingWire(t, fallback[0])["recommendation"] != "" {
		t.Errorf("fallback must keep the empty recommendation key: %+v", fallback)
	}

	for _, input := range []struct {
		name, wire string
		present    bool
	}{
		{"absent", `{"severity":"INFO"}`, false},
		{"present_empty", `{"severity":"INFO","recommendation":""}`, true},
	} {
		t.Run(input.name, func(t *testing.T) {
			var finding review.Finding
			if err := json.Unmarshal([]byte(input.wire), &finding); err != nil {
				t.Fatal(err)
			}
			if value, present := findingWire(t, finding)["recommendation"]; present != input.present || (present && value != "") {
				t.Errorf("standalone recommendation = %q, present = %v, want presence %v", value, present, input.present)
			}
			result, err := review.ToCoreResult(review.ReviewResult{Findings: []review.Finding{finding}}, "test")
			if err != nil {
				t.Fatal(err)
			}
			var details struct {
				Findings []map[string]any
			}
			if err := json.Unmarshal(result.Details, &details); err != nil || len(details.Findings) != 1 || details.Findings[0]["recommendation"] != "" {
				t.Errorf("local result lost legacy recommendation key: %s, %v", result.Details, err)
			}
		})
	}
}
