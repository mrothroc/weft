package executor

import (
	"encoding/json"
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

func TestEscalationPromptPreservesGateRemediationCommand(t *testing.T) {
	const dir = "/private/worker/cache"
	const command = "GOENV=off GOFLAGS= GOCACHE='<path>' go clean -cache"
	const wait = "Pause new evaluations and wait until all cache users have exited. "
	sanitize := strings.NewReplacer(dir+"/build", "<path>", dir, "<path>").Replace
	ctx := WithDiagnosticSanitizer(t.Context(), sanitize)
	for _, extra := range []string{"", strings.Repeat("usage breakdown ", 35)} {
		msg := "verification_cache: '" + dir + "' uses 8778998432 bytes (build 8362165052 bytes, mod 416833380 bytes, limit 8589934592 bytes). " + extra + wait + "Clean the build cache only with GOENV=off GOFLAGS= GOCACHE='" + dir + "/build' go clean -cache"
		in := EscalationPromptInput{Gate: "verification", Findings: []gate.Violation{{Type: "verification_cache", Description: msg}}}
		p := GateReviewPrompt(ctx, in, nil, nil)
		original := map[string]string{"gate_name": in.Gate, "finding_detail": "old"}
		e := EscalationEvent{Reason: EscalationReasonHumanReviewRequest, Metadata: original}
		p.Apply(&e)
		CompleteEscalationPrompt(ctx, &e)
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		var got EscalationEvent
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), dir) || original["finding_detail"] != "old" || got.Metadata["gate_name"] != in.Gate || in.Findings[0].Description != msg {
			t.Fatal("leaked path or mutated caller evidence")
		}
		if got.Metadata["finding_detail"] != "verification_cache – "+sanitize(msg) || !strings.HasSuffix(got.Metadata["finding_detail"], command) {
			t.Error("missing complete sanitized budget finding")
		}
		if len(got.Question) > 512 || len(got.Metadata["decision_description"]) > 240 || strings.Contains(got.Metadata["decision_description"], command) {
			t.Error("invalid display bounds")
		}
		if extra == "" {
			if !strings.Contains(got.Question, wait) || !strings.HasSuffix(got.Question, command) {
				t.Errorf("lost inline remediation: %q", got.Question)
			}
		} else if !strings.Contains(got.Question, "Question shortened.") || !strings.Contains(got.Question, "weft worker escalations") || !strings.Contains(got.Question, "metadata.finding_detail") {
			t.Errorf("missing lookup: %q", got.Question)
		}
	}
}

func TestFindingPreviewBoundaries(t *testing.T) {
	ctx := WithDiagnosticSanitizer(t.Context(), func(s string) string { return s })
	const intro = "Human review requested at verify. What should change? Summary shortened. Full finding follows. "
	const room = 512 - len(intro)
	for _, n := range []int{192, 193, room, room + 1} {
		message := strings.Repeat("x", n-3) + "..."
		p := GateReviewPrompt(ctx, EscalationPromptInput{Gate: "verify", Findings: []gate.Violation{{Description: message}}}, nil, nil)
		detail, ok := p.Metadata(nil, "")["finding_detail"]
		if ok != (n > 192) || ok && detail != message {
			t.Fatalf("detail at %d bytes: %q", n, detail)
		}
		switch {
		case n == 192:
			if strings.Contains(p.Question, "shortened") {
				t.Error("literal ellipsis caused a false notice")
			}
		case n <= room:
			if p.Question != intro+message {
				t.Errorf("expected full inline finding at %d bytes", n)
			}
		case len(p.Question) > 512 || !strings.Contains(p.Question, "Question shortened."):
			t.Fatalf("question at %d bytes: %q", n, p.Question)
		}
	}
}

func TestOmittedFindingsUsePublicationPolicy(t *testing.T) {
	long := strings.Repeat("界", 100)
	in := EscalationPromptInput{Gate: long, PolicyQuestion: long, Findings: []gate.Violation{
		{Type: long, Description: long + "a\n\xff"}, {}, {Description: long}, {Description: "secret"},
	}}
	mask := func(s string) string { return strings.ReplaceAll(s, "secret", "[REDACTED]") }
	p := GateReviewPrompt(WithDiagnosticSanitizer(t.Context(), mask), in, nil, nil)
	if len(p.Question) > 512 || !utf8.ValidString(p.Question) || !strings.Contains(p.Question, "(+1 more)") || !strings.HasSuffix(p.Question, "for the matching id.") || p.FindingDetail != long+" – "+long+"a ?\n"+long+"\n[REDACTED]" {
		t.Fatal(p)
	}
	p = GateReviewPrompt(t.Context(), in, nil, nil)
	if p.FindingDetail != "[REDACTED] – [REDACTED]\n[REDACTED]\n[REDACTED]" {
		t.Fatal("missing sanitizer exposed evidence")
	}
}
