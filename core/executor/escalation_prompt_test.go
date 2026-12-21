package executor

import (
	"strings"
	"testing"
	"unicode/utf8"

	"wefthq.dev/weft/core/gate"
)

func TestEscalationPromptByteLimits(t *testing.T) {
	v := make([]gate.Violation, 102)
	for i := range v {
		v[i].Description = "why\n\xff" + strings.Repeat("界", 100)
	}
	gr := &stubGateRunner{results: []gate.RunResult{{GateFamilyName: strings.Repeat("g", 90), Violations: v}}}
	ts := &optionRecordingTaskSource{}
	rt := newRuntime(&stubProvisioner{}, &stubEngine{}, gr, ts)
	rt.SetEscalationClassifier(stubEscalationClassifier{})
	err := rt.Run(WithDiagnosticSanitizer(t.Context(), func(s string) string { return s }))
	if !isHandledOutcome(err) || ts.lastEscalation == nil {
		t.Fatal(err)
	}
	e := ts.lastEscalation
	if len(e.Question) > 512 || !utf8.ValidString(e.Question) || strings.Contains(e.Question, "\n") || !strings.Contains(e.Question, " (+100 more)") || strings.Count(e.Question, "why ?") != 2 || len(e.Metadata["decision_title"]) > 96 || len(e.Metadata["decision_description"]) > 240 {
		t.Fatalf("invalid prompt length=%d", len(e.Question))
	}
}

func TestEscalationPromptSources(t *testing.T) {
	for _, tc := range []struct {
		in   EscalationPromptInput
		want string
	}{
		{EscalationPromptInput{Source: HandlerPrompt, Reason: "OPERATOR_INPUT", TaskID: "A", State: "approval"}, "Operator input. Task A reached approval. What should happen next?"},
		{EscalationPromptInput{Source: GatePrompt, Reason: "WEAK_ENGINE", Gate: "review", Omega: "0.900", Threshold: "0.800"}, "Weak engine at review. Omega 0.900 exceeds 0.800. No finding supplied. Which engine should handle this work?"},
		{EscalationPromptInput{Source: GatePrompt, Reason: EscalationReasonHumanReviewRequest}, "Human review requested at unknown gate. No finding supplied. How should this rejection be handled?"},
		{EscalationPromptInput{Source: DiagnosticPrompt, Reason: "CHECKPOINT_EXPIRED"}, "Checkpoint expired. What should happen next?"},
		{EscalationPromptInput{Source: EnginePrompt, EngineQuestion: "Which format?"}, "Which format?"},
		{EscalationPromptInput{Source: GatePrompt, Reason: "GATE_REJECTED_ON_RESUME", Gate: "review", Findings: []gate.Violation{{Description: "withhold"}}}, "Gate rejected on resume at review. [REDACTED]. What should happen next?"},
	} {
		p := BuildEscalationPrompt(t.Context(), tc.in)
		if p.Question != tc.want || len(p.Options) != 1 || p.Description == "" || p.Title == "" {
			t.Errorf("got %+v want %q", p, tc.want)
		}
	}
}

func TestGateReviewEmptyReplyAndExplicitAsk(t *testing.T) {
	ctx := WithDiagnosticSanitizer(t.Context(), func(s string) string { return s })
	in := EscalationPromptInput{Gate: "verify", Findings: []gate.Violation{{Description: "failure"}}}
	p := GateReviewPrompt(ctx, in, nil, noopEscalationClassifier{})
	if p.Question != "Human review requested at verify. failure. What should change?" {
		t.Fatal(p)
	}
	opts := []string{"Keep", "keep", "Keep"}
	p = GateReviewPrompt(ctx, in, []any{stubEscalationPolicy{question: "Allow?", options: opts}}, stubEscalationClassifier{})
	if p.Question != "Allow? Human review requested at verify. failure." || strings.Join(p.Options, "/") != "Keep/keep/Keep" {
		t.Fatal(p)
	}
}

func TestEscalationPromptFieldBounds(t *testing.T) {
	ctx := WithDiagnosticSanitizer(t.Context(), func(s string) string { return s })
	long := strings.Repeat("界", 300)
	p := BuildEscalationPrompt(ctx, EscalationPromptInput{Source: GatePrompt, Reason: EscalationReasonHumanReviewRequest, Gate: long, PolicyQuestion: long, Findings: []gate.Violation{{Description: strings.Repeat("x", 185) + "[REDACTED]"}}})
	if len(p.Question) > 512 || len(p.PolicyReply) > 160 || len(p.Title) > 96 || len(p.Description) > 192 || !strings.HasSuffix(p.PolicyReply, "...") || strings.Contains(p.Description, "[") || !utf8.ValidString(p.Question) {
		t.Fatal(p)
	}
}
