package pluginserver

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"testing"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// These tests live in the internal pluginserver package so they can exercise
// the unexported retry handler structs directly. They (1) pin the frozen wire
// shapes (contract), and (2) assert the handlers reproduce the in-process
// workflow.Provider buckets (handler-level parity). The cross-process parity
// test that proves the HOST provider reproduces the in-process buckets lives in
// internal/cli.

func jsonKeySet(t *testing.T, v any) []string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func assertKeySet(t *testing.T, got, want []string) {
	t.Helper()
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("JSON key set = %v, want %v", got, want)
	}
}

// TestRetryContract_ClassifyParamsShape freezes the daemon.retry_classify
// request key set. A drift here would silently break the host client (and the
// cloud T10 implementation).
func TestRetryContract_ClassifyParamsShape(t *testing.T) {
	t.Parallel()
	p := daemonproto.RetryClassifyParams{
		GateName:    "design_review",
		Violations:  []coreresult.Violation{{Type: "arch", Description: "d", Severity: "high"}},
		Annotations: []json.RawMessage{json.RawMessage(`{"action_class":"ESCALATE"}`)},
	}
	assertKeySet(t, jsonKeySet(t, p), []string{"gate_name", "violations", "annotations"})
	assertKeySet(t, jsonKeySet(t, p.Violations[0]), []string{"type", "description", "severity"})
}

func TestRetryContract_ClassifyResultShape(t *testing.T) {
	t.Parallel()
	r := daemonproto.RetryClassifyResult{Labels: []string{"AUTO_FIX"}, ShouldEscalate: true, AutoFixIndices: []int{0}, EscalateIndices: []int{1}}
	assertKeySet(t, jsonKeySet(t, r), []string{"labels", "should_escalate", "auto_fix_indices", "escalate_indices"})
}

func TestRetryContract_PromptParamsShape(t *testing.T) {
	t.Parallel()
	p := daemonproto.RetryPromptParams{GateName: "g", Violations: []coreresult.Violation{{Type: "t"}}, Annotations: []json.RawMessage{json.RawMessage("null")}, Fallback: "fb"}
	assertKeySet(t, jsonKeySet(t, p), []string{"gate_name", "violations", "annotations", "fallback"})
}

func TestRetryContract_PromptResultShape(t *testing.T) {
	t.Parallel()
	r := daemonproto.RetryPromptResult{Question: "q", Options: []string{"a"}}
	assertKeySet(t, jsonKeySet(t, r), []string{"question", "options"})
}

// representativeViolations returns a violation+annotation mix covering every
// disposition: AUTO_FIX, HUMAN_DECISION, ESCALATE, and an unannotated (nil)
// violation. The annotations are encoded in the NEUTRAL map[string]any wire
// carrier that PolicyAt understands — the same shape the host sends.
func representativeViolations() ([]coreresult.Violation, []json.RawMessage) {
	violations := []coreresult.Violation{
		{Type: "style", Description: "fmt", Severity: "low"},
		{Type: "arch", Description: "choose backend", Severity: "high"},
		{Type: "scope", Description: "consult KB then escalate", Severity: "high"},
		{Type: "style", Description: "long line", Severity: "low"},
	}
	annotations := []json.RawMessage{
		json.RawMessage(`{"action_class":"AUTO_FIX"}`),
		json.RawMessage(`{"action_class":"HUMAN_DECISION","question":"Which backend?","options":["A","B"]}`),
		json.RawMessage(`{"action_class":"ESCALATE","request_escalation":true}`),
		json.RawMessage("null"),
	}
	return violations, annotations
}

// inProcessExpectation runs the SDLC provider directly on the equivalent
// in-process annotation form (map[string]any) so we can assert the handler
// reproduces it.
func inProcessExpectation(t *testing.T, gateName string, wire []coreresult.Violation, rawAnn []json.RawMessage) (labels []string, shouldEscalate bool, autoFixIdx, escalateIdx []int, question string, options []string) {
	t.Helper()
	p := workflow.NewProvider()
	violations := wire
	annotations := decodeRetryAnnotations(rawAnn, len(violations))

	labels = p.ClassifyForRetry(violations, annotations)
	shouldEscalate = p.ShouldEscalate(violations, annotations)
	autoFixIdx, escalateIdx = p.PartitionIndices(gateName, violations, annotations)
	question, options = p.EscalationPrompt(gateName, violations, annotations, "fallback-q")
	return
}

func TestHandleRetryClassify_ReproducesInProcessBuckets(t *testing.T) {
	t.Parallel()
	b := &daemonRetryBackend{provider: workflow.NewProvider()}
	wire, ann := representativeViolations()

	params, err := json.Marshal(daemonproto.RetryClassifyParams{GateName: "design_review", Violations: wire, Annotations: ann})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	raw, err := b.handleRetryClassify(context.Background(), params)
	if err != nil {
		t.Fatalf("handleRetryClassify: %v", err)
	}
	var got daemonproto.RetryClassifyResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	wantLabels, wantEscalate, wantAutoIdx, wantEscIdx, _, _ := inProcessExpectation(t, "design_review", wire, ann)

	if !reflect.DeepEqual(got.Labels, wantLabels) {
		t.Errorf("labels = %v, want %v", got.Labels, wantLabels)
	}
	if got.ShouldEscalate != wantEscalate {
		t.Errorf("should_escalate = %v, want %v", got.ShouldEscalate, wantEscalate)
	}
	if !reflect.DeepEqual(got.AutoFixIndices, wantAutoIdx) {
		t.Errorf("auto_fix_indices = %v, want %v", got.AutoFixIndices, wantAutoIdx)
	}
	if !reflect.DeepEqual(got.EscalateIndices, wantEscIdx) {
		t.Errorf("escalate_indices = %v, want %v", got.EscalateIndices, wantEscIdx)
	}

	// Sanity: index 0 (AUTO_FIX) and 3 (nil) auto-fix; 1 (HUMAN_DECISION) and 2
	// (ESCALATE) escalate.
	if !reflect.DeepEqual(got.AutoFixIndices, []int{0, 3}) {
		t.Errorf("auto_fix_indices = %v, want [0 3]", got.AutoFixIndices)
	}
	if !reflect.DeepEqual(got.EscalateIndices, []int{1, 2}) {
		t.Errorf("escalate_indices = %v, want [1 2]", got.EscalateIndices)
	}
}

// TestHandleRetryClassify_ValueIdenticalSplitAcrossBuckets is the regression
// test for the duplicate-index ambiguity bug. Two violations are byte-for-byte
// value-identical (same type/description/severity) but carry DIFFERENT
// annotations — one auto-fix, one escalate. The classifier must place each at
// its OWN source index (0 -> auto-fix, 1 -> escalate). The old per-group
// value-equality scan resolved BOTH to index 0, which silently slid the
// auto-fix annotation into the escalate bucket and dropped the human prompt.
func TestHandleRetryClassify_ValueIdenticalSplitAcrossBuckets(t *testing.T) {
	t.Parallel()
	b := &daemonRetryBackend{provider: workflow.NewProvider()}
	// Indices 0 and 1 are value-identical violations; index 2 is a distinct
	// auto-fix violation that also equals neither, used to confirm ordering
	// holds with a third entry present.
	wire := []coreresult.Violation{
		{Type: "arch", Description: "choose backend", Severity: "high"},
		{Type: "arch", Description: "choose backend", Severity: "high"},
		{Type: "style", Description: "fmt", Severity: "low"},
	}
	ann := []json.RawMessage{
		json.RawMessage(`{"action_class":"AUTO_FIX"}`),
		json.RawMessage(`{"action_class":"HUMAN_DECISION","question":"Which backend?","options":["A","B"]}`),
		json.RawMessage(`{"action_class":"AUTO_FIX"}`),
	}
	params, err := json.Marshal(daemonproto.RetryClassifyParams{GateName: "design_review", Violations: wire, Annotations: ann})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	raw, err := b.handleRetryClassify(context.Background(), params)
	if err != nil {
		t.Fatalf("handleRetryClassify: %v", err)
	}
	var got daemonproto.RetryClassifyResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	// The escalated violation must be the one at index 1 (the one that actually
	// carries the human-decision annotation), NOT index 0.
	if !reflect.DeepEqual(got.AutoFixIndices, []int{0, 2}) {
		t.Errorf("auto_fix_indices = %v, want [0 2]", got.AutoFixIndices)
	}
	if !reflect.DeepEqual(got.EscalateIndices, []int{1}) {
		t.Errorf("escalate_indices = %v, want [1] (the human-decision-annotated index, not the value-equal twin)", got.EscalateIndices)
	}
	if !got.ShouldEscalate {
		t.Errorf("should_escalate = false, want true")
	}

	// End-to-end annotation correctness: slicing the host's annotations by the
	// returned escalate indices must yield the human prompt, not the auto-fix
	// annotation of the value-equal twin. This is the symptom the bug caused.
	annDecoded := decodeRetryAnnotations(ann, len(wire))
	if len(got.EscalateIndices) != 1 {
		t.Fatalf("escalate index count = %d, want 1", len(got.EscalateIndices))
	}
	escPol := workflow.PolicyAt(annDecoded, got.EscalateIndices[0])
	if escPol.Question != "Which backend?" {
		t.Errorf("escalated annotation question = %q, want %q (escalate bucket got the wrong annotation)", escPol.Question, "Which backend?")
	}
}

func TestHandleRetryPrompt_ReproducesInProcessPrompt(t *testing.T) {
	t.Parallel()
	b := &daemonRetryBackend{provider: workflow.NewProvider()}
	wire, ann := representativeViolations()

	params, err := json.Marshal(daemonproto.RetryPromptParams{GateName: "design_review", Violations: wire, Annotations: ann, Fallback: "fallback-q"})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	raw, err := b.handleRetryPrompt(context.Background(), params)
	if err != nil {
		t.Fatalf("handleRetryPrompt: %v", err)
	}
	var got daemonproto.RetryPromptResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	_, _, _, _, wantQ, wantOpts := inProcessExpectation(t, "design_review", wire, ann)
	if got.Question != wantQ {
		t.Errorf("question = %q, want %q", got.Question, wantQ)
	}
	if !reflect.DeepEqual(got.Options, wantOpts) {
		t.Errorf("options = %v, want %v", got.Options, wantOpts)
	}
	// The first escalate violation (index 1) carries the question+options.
	if got.Question != "Which backend?" {
		t.Errorf("question = %q, want %q", got.Question, "Which backend?")
	}
}

func TestHandleRetryClassify_NilAndUnknownAnnotationsDegradeToAutoFix(t *testing.T) {
	t.Parallel()
	b := &daemonRetryBackend{provider: workflow.NewProvider()}
	wire := []coreresult.Violation{
		{Type: "a", Description: "x"},
		{Type: "b", Description: "y"},
	}
	ann := []json.RawMessage{
		json.RawMessage("null"),
		json.RawMessage(`"a-bare-string-not-a-policy"`),
	}
	params, _ := json.Marshal(daemonproto.RetryClassifyParams{GateName: "g", Violations: wire, Annotations: ann})
	raw, err := b.handleRetryClassify(context.Background(), params)
	if err != nil {
		t.Fatalf("handleRetryClassify: %v", err)
	}
	var got daemonproto.RetryClassifyResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.ShouldEscalate {
		t.Errorf("should_escalate = true, want false for zero-policy annotations")
	}
	if !reflect.DeepEqual(got.AutoFixIndices, []int{0, 1}) {
		t.Errorf("auto_fix_indices = %v, want [0 1]", got.AutoFixIndices)
	}
	if len(got.EscalateIndices) != 0 {
		t.Errorf("escalate_indices = %v, want empty", got.EscalateIndices)
	}
}

func TestDecodeRetryAnnotations_AlignmentAndDegradation(t *testing.T) {
	t.Parallel()
	raw := []json.RawMessage{
		json.RawMessage(`{"action_class":"AUTO_FIX"}`),
		json.RawMessage("null"),
		json.RawMessage(`{bad json`),
	}
	got := decodeRetryAnnotations(raw, 4) // n > len(raw): tail padded with nil
	if len(got) != 4 {
		t.Fatalf("len = %d, want 4", len(got))
	}
	if _, ok := got[0].(map[string]any); !ok {
		t.Errorf("entry 0 = %T, want map[string]any", got[0])
	}
	if got[1] != nil {
		t.Errorf("entry 1 = %v, want nil", got[1])
	}
	if got[2] != nil {
		t.Errorf("entry 2 (bad json) = %v, want nil", got[2])
	}
	if got[3] != nil {
		t.Errorf("entry 3 (padded) = %v, want nil", got[3])
	}
	// PolicyAt must read the decoded map back as the right policy.
	if pol := workflow.PolicyAt(got, 0); pol.ActionClass != workflow.ActionAutoFix {
		t.Errorf("PolicyAt(0).ActionClass = %q, want %q", pol.ActionClass, workflow.ActionAutoFix)
	}
}

// TestRegisterDaemonRetryHandlers_RegistersBothMethods asserts the registration
// wires both methods onto the daemon component.
func TestRegisterDaemonRetryHandlers_RegistersBothMethods(t *testing.T) {
	t.Parallel()
	r := NewRegistry()
	components := RegisterDaemonRetryHandlers(r, nil)
	if !reflect.DeepEqual(components, []string{daemonproto.ComponentDaemon}) {
		t.Fatalf("components = %v, want [%q]", components, daemonproto.ComponentDaemon)
	}
	wire, ann := representativeViolations()
	params, _ := json.Marshal(daemonproto.RetryClassifyParams{GateName: "g", Violations: wire, Annotations: ann})
	if _, err := r.HandleRequest(context.Background(), "req-1", daemonproto.ComponentDaemon, daemonproto.MethodRetryClassify, params); err != nil {
		t.Errorf("retry_classify not registered: %v", err)
	}
	pparams, _ := json.Marshal(daemonproto.RetryPromptParams{GateName: "g", Violations: wire, Annotations: ann, Fallback: "fb"})
	if _, err := r.HandleRequest(context.Background(), "req-2", daemonproto.ComponentDaemon, daemonproto.MethodRetryPrompt, pparams); err != nil {
		t.Errorf("retry_prompt not registered: %v", err)
	}
}

func TestMarshalViolationsWithRemedy(t *testing.T) {
	v := coreresult.Violation{Type: "gap", Description: "missing", Severity: "HIGH", Remedy: &coreresult.Remedy{Command: "sample inspect", RequiredAuthority: "agent"}}
	raw, err := marshalViolations([]coreresult.Violation{v})
	if err != nil || string(raw) != `[{"type":"gap","description":"missing","severity":"HIGH","remedy":{"command":"sample inspect","required_authority":"agent"}}]` {
		t.Fatalf("wire %s %v", raw, err)
	}
}

func TestRetryPromptFindingBeforeFallback(t *testing.T) {
	b := &daemonRetryBackend{provider: workflow.NewProvider()}
	params, err := json.Marshal(daemonproto.RetryPromptParams{GateName: "verification", Violations: []coreresult.Violation{{Description: "Test checkout failed"}}, Annotations: []json.RawMessage{json.RawMessage(`{"action_class":"ESCALATE"}`)}, Fallback: "Surface the exact question"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := b.handleRetryPrompt(t.Context(), params)
	var got daemonproto.RetryPromptResult
	if err != nil || json.Unmarshal(raw, &got) != nil || got.Question != "Human review requested at verification. Test checkout failed. What should change?" || !reflect.DeepEqual(got.Options, []string{"Address the reported issue"}) {
		t.Fatalf("prompt=%s err=%v", raw, err)
	}
}
