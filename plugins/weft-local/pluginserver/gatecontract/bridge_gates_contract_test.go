package gatecontract_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/docregions/docregionstest"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func testGatesServer(t *testing.T) *pluginserver.Server {
	t.Helper()
	return servertest.NewServer(t, t.TempDir())
}

func TestGateContract_Deterministic_PlanStructure_Deny(t *testing.T) {
	server := testGatesServer(t)
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(`{"gate_name":"plan_structure","evidence_json":"{}"}`))
	servertest.AssertNoProtocolError(t, resp)

	result := decodeGateEvaluateResult(t, resp)
	if result.Passed {
		t.Fatal("passed = true, want false")
	}
	if len(result.Violations) == 0 {
		t.Fatal("violations is empty, want at least one violation")
	}
}

func TestGateContract_Deterministic_PlanStructure_Allow(t *testing.T) {
	server := testGatesServer(t)
	evidenceJSON := `{"problem_analysis":"This is the problem analysis with sufficient detail here","proposed_solution":"This is the proposed solution with sufficient detail here","implementation_plan":"This is the implementation plan with sufficient detail here","technical_decisions":"This captures the technical decisions with sufficient detail","testing_strategy":"This captures the testing strategy with sufficient detail","risk_assessment":"This captures risk assessment with sufficient detail"}`
	params := fmt.Sprintf(`{"gate_name":"plan_structure","evidence_json":%s}`, jsonStr(evidenceJSON))
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(params))
	servertest.AssertNoProtocolError(t, resp)

	result := decodeGateEvaluateResult(t, resp)
	if !result.Passed {
		t.Fatalf("passed = false, want true; violations=%v", result.Violations)
	}
}

func TestGateContract_Stochastic_EvidenceGate_Deny(t *testing.T) {
	server := testGatesServer(t)
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(`{"gate_name":"stochastic_evidence","evidence_json":"{}"}`))
	servertest.AssertNoProtocolError(t, resp)

	result := decodeGateEvaluateResult(t, resp)
	if result.Passed {
		t.Fatal("passed = true, want false")
	}
}

func TestGateContract_Stochastic_EvidenceGate_Allow(t *testing.T) {
	server := testGatesServer(t)
	evidenceJSON := `{"evidence":"some value here"}`
	params := fmt.Sprintf(`{"gate_name":"stochastic_evidence","evidence_json":%s}`, jsonStr(evidenceJSON))
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(params))
	servertest.AssertNoProtocolError(t, resp)

	result := decodeGateEvaluateResult(t, resp)
	if !result.Passed {
		t.Fatalf("passed = false, want true; violations=%v", result.Violations)
	}
}

func TestGateContract_Script_Deny(t *testing.T) {
	server := testGatesServer(t)
	scriptDir := t.TempDir()
	t.Setenv("WEFT_GATE_SCRIPT_ROOT", scriptDir)
	scriptPath := filepath.Join(scriptDir, "fail.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	evidenceJSON := fmt.Sprintf(`{"script_path":%q}`, scriptPath)
	params := fmt.Sprintf(`{"gate_name":"script_runner","evidence_json":%s}`, jsonStr(evidenceJSON))
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(params))
	servertest.AssertNoProtocolError(t, resp)

	result := decodeGateEvaluateResult(t, resp)
	if result.Passed {
		t.Fatal("passed = true, want false")
	}
}

func TestGateContract_Script_Allow(t *testing.T) {
	server := testGatesServer(t)
	scriptDir := t.TempDir()
	t.Setenv("WEFT_GATE_SCRIPT_ROOT", scriptDir)
	scriptPath := filepath.Join(scriptDir, "pass.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	evidenceJSON := fmt.Sprintf(`{"script_path":%q}`, scriptPath)
	params := fmt.Sprintf(`{"gate_name":"script_runner","evidence_json":%s}`, jsonStr(evidenceJSON))
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(params))
	servertest.AssertNoProtocolError(t, resp)

	result := decodeGateEvaluateResult(t, resp)
	if !result.Passed {
		t.Fatalf("passed = false, want true; violations=%v", result.Violations)
	}
}

func TestGateContract_Script_PreservesJSONLFindingSeverity(t *testing.T) {
	server := testGatesServer(t)
	scriptDir := t.TempDir()
	t.Setenv("WEFT_GATE_SCRIPT_ROOT", scriptDir)
	scriptPath := filepath.Join(scriptDir, "findings.sh")
	body := "#!/bin/sh\nprintf '%s\\n' '{\"code\":\"stale_region\",\"description\":\"region differs\",\"severity\":\"HIGH\",\"file\":\"docs/a.md\",\"id\":\"a\",\"recommendation\":\"sync\"}'\nexit 1\n"
	if err := os.WriteFile(scriptPath, []byte(body), 0o700); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	evidenceJSON := fmt.Sprintf(`{"script_path":%q}`, scriptPath)
	params := fmt.Sprintf(`{"gate_name":"script_runner","evidence_json":%s}`, jsonStr(evidenceJSON))
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(params))
	servertest.AssertNoProtocolError(t, resp)

	result := decodeGateEvaluateResult(t, resp)
	if result.Passed || len(result.Violations) != 1 {
		t.Fatalf("result = %+v", result)
	}
	if got := result.Violations[0]; got.Type != "stale_region" || got.Severity != "HIGH" {
		t.Fatalf("violation = %+v, want stale_region/HIGH", got)
	}
}

func TestGateContract_Script_MalformedJSONLIsSyntheticCritical(t *testing.T) {
	server := testGatesServer(t)
	scriptDir := t.TempDir()
	t.Setenv("WEFT_GATE_SCRIPT_ROOT", scriptDir)
	scriptPath := filepath.Join(scriptDir, "malformed.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nprintf 'not-json\\n'\nexit 1\n"), 0o700); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	evidenceJSON := fmt.Sprintf(`{"script_path":%q}`, scriptPath)
	params := fmt.Sprintf(`{"gate_name":"script_runner","evidence_json":%s}`, jsonStr(evidenceJSON))
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(params))
	servertest.AssertNoProtocolError(t, resp)
	result := decodeGateEvaluateResult(t, resp)
	if result.Passed || len(result.Violations) != 1 {
		t.Fatalf("result = %+v", result)
	}
	if got := result.Violations[0]; got.Type != "script_output_invalid" || got.Severity != "CRITICAL" {
		t.Fatalf("violation = %+v, want script_output_invalid/CRITICAL", got)
	}
	want := "stdout must contain only JSON Lines findings; diagnostics go to stderr; the previous runner discarded stdout."
	if !strings.Contains(result.Violations[0].Description, want) {
		t.Fatalf("missing script migration contract: %s", result.Violations[0].Description)
	}
}

func TestWorkflowTransition_DocsCurrentBlocksStaleRegionWithHighFinding(t *testing.T) {
	root := t.TempDir()
	initGitRepoWithCommit(t, root)
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	docPath := filepath.Join(root, "docs", "currency.md")
	doc := "<!-- weft:generated id=currency -->\nstale\n<!-- /weft:generated id=currency -->\n"
	if err := os.WriteFile(docPath, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	genPath := docregionstest.WriteGenerator(t, root, "tools/gen.sh", "#!/bin/sh\nprintf 'current\\n'\n")
	registry := fmt.Sprintf("version: 1\ngenerators:\n  currency: {command: [%q], description: fixture, target: docs/currency.md, timeout: 5s}\n", genPath)
	if err := os.WriteFile(filepath.Join(root, ".weft", "doc-generators.yaml"), []byte(registry), 0o644); err != nil {
		t.Fatal(err)
	}
	gitAdd := exec.Command("git", "add", "--", "docs/currency.md")
	gitAdd.Dir = root
	if output, err := gitAdd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, output)
	}

	workflow := `
process: {name: docs-test, version: "1.0"}
states:
  - {name: in_progress}
  - {name: verified, terminal: true, terminal_kind: success}
initial: in_progress
transitions:
  - {from: in_progress, to: [verified]}
universal_transitions: []
gate_bindings:
  - transition: {from: in_progress, to: verified}
    gate: docs_current
    auto: true
preconditions: []
gates:
  docs_current: {}
params: {claim_timeout: 30m, max_attempts: 1}
`
	server := servertest.NewServer(t, root)
	params := fmt.Sprintf(`{"workflow_yaml":%s,"from":"in_progress","to":"verified","evidence_json":"{}"}`, jsonStr(workflow))
	resp := servertest.StdioRoundtrip(t, server, "workflows", "transition", json.RawMessage(params))
	servertest.AssertNoProtocolError(t, resp)
	result := servertest.DecodeTransitionResult(t, resp)
	if result.Passed || len(result.Violations) != 2 {
		t.Fatalf("transition result = %+v", result)
	}
	if got := result.Violations[0]; got.Type != "stale_region" || got.Severity != "HIGH" {
		t.Fatalf("violation = %+v, want stale_region/HIGH", got)
	}
	if label := result.Violations[1]; label.Type != "standalone_check_verdict" || label.Severity != "INFO" || label.Description != "standalone check verdict, not evidence of work" {
		t.Fatalf("standalone label = %+v", label)
	}

}

// TestWorkflowTransition_StructuredGateErrorPreservesWireCode pins, end to end,
// that a real gate's structured error (docs_current's malformed-evidence
// ProtocolError) reaches the wire on workflows.transition with its code and
// Details intact. It does not by itself prove the bridge wrap: this error keeps
// its code even without the wrap. TestWorkflowsTransitionBridgesStructuredGateError
// is the test that fails when the wrap is removed.
func TestWorkflowTransition_StructuredGateErrorPreservesWireCode(t *testing.T) {
	workflow := `
process: {name: typed-gate-error, version: "1.0"}
states:
  - {name: in_progress}
  - {name: verified, terminal: true, terminal_kind: success}
initial: in_progress
transitions:
  - {from: in_progress, to: [verified]}
universal_transitions: []
gate_bindings:
  - transition: {from: in_progress, to: verified}
    gate: docs_current
    auto: true
preconditions: []
gates:
  docs_current: {}
params: {claim_timeout: 30m, max_attempts: 1}
`
	server := testGatesServer(t)
	// An unknown field is not valid evidence, so docs_current raises a typed
	// malformed-evidence ProtocolError inside its Check.
	params := fmt.Sprintf(`{"workflow_yaml":%s,"from":"in_progress","to":"verified","evidence_json":"{\"bogus_field\":1}"}`, jsonStr(workflow))
	resp := servertest.StdioRoundtrip(t, server, "workflows", "transition", json.RawMessage(params))
	if resp.Error == nil {
		t.Fatal("expected a protocol error from the structured gate error, got none")
	}
	if resp.Error.Code != transport.ProtocolCodeInvalid {
		t.Fatalf("error code = %q, want %q (not INTERNAL)", resp.Error.Code, transport.ProtocolCodeInvalid)
	}
	if got := resp.Error.Details["error_kind"]; got != "malformed_evidence" {
		t.Fatalf("Details[error_kind] = %v, want \"malformed_evidence\"", got)
	}
}

// TestGateContract_Script_RejectsTraversal proves the script_runner gate refuses
// to execute a script outside the configured root — closing the arbitrary-code-
// execution surface (an LLM agent could otherwise pass any path over stdio).
func TestGateContract_Script_RejectsTraversal(t *testing.T) {
	server := testGatesServer(t)
	rootDir := t.TempDir()
	t.Setenv("WEFT_GATE_SCRIPT_ROOT", rootDir)

	// A real, executable script that lives OUTSIDE the configured root.
	outsideDir := t.TempDir()
	outsidePath := filepath.Join(outsideDir, "evil.sh")
	if err := os.WriteFile(outsidePath, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	evidenceJSON := fmt.Sprintf(`{"script_path":%q}`, outsidePath)
	params := fmt.Sprintf(`{"gate_name":"script_runner","evidence_json":%s}`, jsonStr(evidenceJSON))
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(params))
	if resp.Error == nil {
		t.Fatal("expected a protocol error for a script outside the gate root, got none")
	}
}

// TestGateContract_Script_DisabledWhenRootUnset proves the script_runner gate is
// fail-closed: with no configured root, it refuses to execute anything.
func TestGateContract_Script_DisabledWhenRootUnset(t *testing.T) {
	server := testGatesServer(t)
	t.Setenv("WEFT_GATE_SCRIPT_ROOT", "")

	scriptDir := t.TempDir()
	scriptPath := filepath.Join(scriptDir, "pass.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	evidenceJSON := fmt.Sprintf(`{"script_path":%q}`, scriptPath)
	params := fmt.Sprintf(`{"gate_name":"script_runner","evidence_json":%s}`, jsonStr(evidenceJSON))
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(params))
	if resp.Error == nil {
		t.Fatal("expected a protocol error when WEFT_GATE_SCRIPT_ROOT is unset, got none")
	}
}

// TestGateContract_UnknownGate_TypedError proves that evaluating an unknown
// gate_name returns a typed INVALID_PARAMS protocol error (not a generic
// INTERNAL), carrying the requested name and the available gates in Details
// for host-side diagnostics.
func TestGateContract_UnknownGate_TypedError(t *testing.T) {
	server := testGatesServer(t)
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(`{"gate_name":"does_not_exist","evidence_json":"{}"}`))
	if resp.Error == nil {
		t.Fatal("expected a protocol error for an unknown gate, got none")
	}
	if resp.Error.Code != transport.ProtocolCodeInvalid {
		t.Fatalf("error code = %q, want %q", resp.Error.Code, transport.ProtocolCodeInvalid)
	}
	if resp.Error.Details == nil {
		t.Fatal("expected Details on the unknown-gate error, got nil")
	}
	if got := resp.Error.Details["gate_name"]; got != "does_not_exist" {
		t.Fatalf("Details[gate_name] = %v, want \"does_not_exist\"", got)
	}
	available, ok := resp.Error.Details["available_gates"].([]any)
	if !ok || len(available) == 0 {
		t.Fatalf("Details[available_gates] = %v, want a non-empty list", resp.Error.Details["available_gates"])
	}
}

func TestWorkflowTransition_ThroughGate_Allow(t *testing.T) {
	server := testGatesServer(t)
	evidenceJSON := `{"problem_analysis":"Detailed analysis here with enough content","proposed_solution":"Detailed solution here with enough content","implementation_plan":"Detailed plan here with enough content","technical_decisions":"Detailed technical decisions here with enough content","testing_strategy":"Detailed testing strategy here with enough content","risk_assessment":"Detailed risk assessment here with enough content"}`
	params := fmt.Sprintf(`{"workflow_yaml":%s,"from":"needs_review","to":"reviewed","evidence_json":%s}`, jsonStr(testTransitionWorkflowYAML), jsonStr(evidenceJSON))
	resp := servertest.StdioRoundtrip(t, server, "workflows", "transition", json.RawMessage(params))
	servertest.AssertNoProtocolError(t, resp)

	result := servertest.DecodeTransitionResult(t, resp)
	if !result.Passed {
		t.Fatalf("passed = false, want true; violations=%v", result.Violations)
	}
}

func TestWorkflowTransition_ThroughGate_Deny(t *testing.T) {
	server := testGatesServer(t)
	params := fmt.Sprintf(`{"workflow_yaml":%s,"from":"needs_review","to":"reviewed","evidence_json":"{}"}`, jsonStr(testTransitionWorkflowYAML))
	resp := servertest.StdioRoundtrip(t, server, "workflows", "transition", json.RawMessage(params))
	servertest.AssertNoProtocolError(t, resp)

	result := servertest.DecodeTransitionResult(t, resp)
	if result.Passed {
		t.Fatal("passed = true, want false")
	}
	if len(result.Violations) == 0 {
		t.Fatal("violations is empty, want at least one violation")
	}
}

func TestWorkflowsList(t *testing.T) {
	server := testGatesServer(t)
	resp := servertest.StdioRoundtrip(t, server, "workflows", "list", json.RawMessage(`{}`))
	servertest.AssertNoProtocolError(t, resp)

	var result struct {
		Workflows []string `json:"workflows"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("Unmarshal result: %v", err)
	}
	if !contains(result.Workflows, "software-engineering") {
		t.Fatalf("workflows missing software-engineering: %v", result.Workflows)
	}
	if !contains(result.Workflows, "simple-pipeline") {
		t.Fatalf("workflows missing simple-pipeline: %v", result.Workflows)
	}
}

func TestWorkflowsLoad(t *testing.T) {
	server := testGatesServer(t)
	resp := servertest.StdioRoundtrip(t, server, "workflows", "load", json.RawMessage(`{"name":"simple-pipeline"}`))
	servertest.AssertNoProtocolError(t, resp)

	var result struct {
		Name string `json:"name"`
		YAML string `json:"yaml"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("Unmarshal result: %v", err)
	}
	if result.Name != "simple-pipeline" {
		t.Fatalf("name = %q, want simple-pipeline", result.Name)
	}
	if result.YAML == "" {
		t.Fatal("yaml is empty")
	}
}

type wireViolation struct {
	Type        string `json:"type"`
	Description string `json:"description"`
	Severity    string `json:"severity"`
}

type gateEvaluateResult struct {
	Passed     bool            `json:"passed"`
	GateName   string          `json:"gate_name"`
	GateType   string          `json:"gate_type"`
	Violations []wireViolation `json:"violations"`
}

func decodeGateEvaluateResult(t *testing.T, resp transport.Response) gateEvaluateResult {
	t.Helper()
	var result gateEvaluateResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("Unmarshal gate result: %v", err)
	}
	return result
}

func jsonStr(s string) string {
	data, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

const testTransitionWorkflowYAML = `
process:
  name: test-process
  version: "1.0"
  description: "test"
states:
  - name: needs_review
  - name: reviewed
    terminal: true
    terminal_kind: success
initial: needs_review
transitions:
  - from: needs_review
    to: [reviewed]
universal_transitions: []
gate_bindings:
  - transition: {from: needs_review, to: reviewed}
    gate: plan_structure
    auto: true
preconditions: []
gates:
  plan_structure:
    deterministic: [has_required_sections]
    stochastic: []
    dimensions:
      completeness: 1.0
    threshold: 0.7
hints: {}
params:
  claim_timeout: 30m
  max_attempts: 3
  poison_task_escalation: false
`

func TestWorkflowTransitionEmptyDimensions(t *testing.T) {
	workflow := strings.Replace(testTransitionWorkflowYAML, "dimensions:\n      completeness: 1.0", "dimensions: {}", 1)
	if workflow == testTransitionWorkflowYAML {
		t.Fatal("fixture replacement did not match")
	}
	for _, allow := range []bool{false, true} {
		server := testGatesServer(t)
		evidence := map[string]string{}
		if allow {
			for _, key := range []string{"problem_analysis", "proposed_solution", "implementation_plan", "technical_decisions", "testing_strategy", "risk_assessment"} {
				evidence[key] = "Detailed content here with enough substance for structural validation"
			}
		}
		encoded, err := json.Marshal(evidence)
		if err != nil {
			t.Fatal(err)
		}
		params := fmt.Sprintf(`{"workflow_yaml":%s,"from":"needs_review","to":"reviewed","evidence_json":%s}`, jsonStr(workflow), jsonStr(string(encoded)))
		resp := servertest.StdioRoundtrip(t, server, "workflows", "transition", json.RawMessage(params))
		servertest.AssertNoProtocolError(t, resp)
		result := servertest.DecodeTransitionResult(t, resp)
		if result.Passed != allow {
			t.Fatalf("allow=%v result=%+v", allow, result)
		}
		if !allow && len(result.Violations) == 0 {
			t.Fatal("denial without violations")
		}
	}
}
