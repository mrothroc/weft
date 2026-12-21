package workflow

import (
	"reflect"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestPolicyAt_NilOrShortSlice(t *testing.T) {
	if got := PolicyAt(nil, 0); !isZeroPolicy(got) {
		t.Errorf("PolicyAt(nil, 0) = %+v, want zero value", got)
	}
	if got := PolicyAt([]any{}, 0); !isZeroPolicy(got) {
		t.Errorf("PolicyAt(empty, 0) = %+v, want zero value", got)
	}
	if got := PolicyAt([]any{nil}, 0); !isZeroPolicy(got) {
		t.Errorf("PolicyAt([nil], 0) = %+v, want zero value", got)
	}
	if got := PolicyAt([]any{ViolationPolicy{ActionClass: "X"}}, 5); !isZeroPolicy(got) {
		t.Errorf("PolicyAt(out-of-range) = %+v, want zero value", got)
	}
}

func TestPolicyAt_ValueAndPointer(t *testing.T) {
	want := ViolationPolicy{ActionClass: ActionHumanDecision, Question: "q"}
	if got := PolicyAt([]any{want}, 0); !reflect.DeepEqual(got, want) {
		t.Errorf("PolicyAt(value) = %+v, want %+v", got, want)
	}
	wantP := &ViolationPolicy{ActionClass: ActionEscalate, RequestEscalation: true}
	if got := PolicyAt([]any{wantP}, 0); !reflect.DeepEqual(got, *wantP) {
		t.Errorf("PolicyAt(pointer) = %+v, want %+v", got, *wantP)
	}
}

func TestPolicyAt_IgnoresUnrelatedTypes(t *testing.T) {
	if got := PolicyAt([]any{"unrelated string"}, 0); !isZeroPolicy(got) {
		t.Errorf("PolicyAt(string) = %+v, want zero value", got)
	}
	if got := PolicyAt([]any{42}, 0); !isZeroPolicy(got) {
		t.Errorf("PolicyAt(int) = %+v, want zero value", got)
	}
}

func TestProvider_Partition_Mixed(t *testing.T) {
	p := NewProvider()
	violations := []gate.Violation{
		{Type: "style", Description: "fmt"},
		{Type: "arch", Description: "choose backend"},
		{Type: "scope", Description: "unclear"},
		{Type: "style", Description: "long line"},
	}
	annotations := []any{
		ViolationPolicy{ActionClass: ActionAutoFix},
		ViolationPolicy{ActionClass: ActionHumanDecision},
		ViolationPolicy{ActionClass: ActionEscalate},
		nil,
	}

	autoFix, autoAnn, escalate, escAnn := p.Partition("design_review", violations, annotations)
	if len(autoFix) != 2 {
		t.Errorf("autoFix len = %d, want 2", len(autoFix))
	}
	if len(escalate) != 2 {
		t.Errorf("escalate len = %d, want 2", len(escalate))
	}
	if len(autoAnn) != len(autoFix) {
		t.Errorf("autoFix annotations len = %d, want %d", len(autoAnn), len(autoFix))
	}
	if len(escAnn) != len(escalate) {
		t.Errorf("escalate annotations len = %d, want %d", len(escAnn), len(escalate))
	}
	if autoFix[0].Type != "style" || autoFix[1].Type != "style" {
		t.Errorf("autoFix items wrong: %+v", autoFix)
	}
	if escalate[0].Type != "arch" || escalate[1].Type != "scope" {
		t.Errorf("escalate items wrong: %+v", escalate)
	}
}

func TestProvider_Partition_RequestEscalation(t *testing.T) {
	p := NewProvider()
	violations := []gate.Violation{{Type: "any", Description: "x"}}
	annotations := []any{ViolationPolicy{RequestEscalation: true}}

	_, _, escalate, _ := p.Partition("g", violations, annotations)
	if len(escalate) != 1 {
		t.Errorf("RequestEscalation should escalate; got escalate=%d", len(escalate))
	}
}

func TestProvider_Partition_NoAnnotations_AllAutoFix(t *testing.T) {
	p := NewProvider()
	violations := []gate.Violation{
		{Type: "a", Description: "1"},
		{Type: "b", Description: "2"},
	}
	autoFix, _, escalate, _ := p.Partition("g", violations, nil)
	if len(autoFix) != 2 {
		t.Errorf("autoFix = %d, want 2", len(autoFix))
	}
	if len(escalate) != 0 {
		t.Errorf("escalate = %d, want 0", len(escalate))
	}
}

func TestProvider_ShouldEscalate(t *testing.T) {
	p := NewProvider()
	cases := []struct {
		name string
		ann  []any
		want bool
	}{
		{"empty", nil, false},
		{"all auto", []any{ViolationPolicy{ActionClass: ActionAutoFix}}, false},
		{"one human", []any{ViolationPolicy{ActionClass: ActionAutoFix}, ViolationPolicy{ActionClass: ActionHumanDecision}}, true},
		{"escalate", []any{ViolationPolicy{ActionClass: ActionEscalate}}, true},
		{"request flag", []any{ViolationPolicy{RequestEscalation: true}}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			vs := make([]gate.Violation, len(c.ann))
			for i := range vs {
				vs[i] = gate.Violation{Type: "x", Description: "x"}
			}
			if got := p.ShouldEscalate(vs, c.ann); got != c.want {
				t.Errorf("ShouldEscalate = %v, want %v", got, c.want)
			}
		})
	}
}

func TestProvider_EscalationPrompt_UsesPolicyQuestion(t *testing.T) {
	p := NewProvider()
	violations := []gate.Violation{{Type: "arch", Description: "blah"}}
	annotations := []any{ViolationPolicy{
		ActionClass: ActionHumanDecision,
		Question:    "Which backend should we use?",
		Options:     []string{"A", "B"},
	}}
	q, opts := p.EscalationPrompt("design_review", violations, annotations, "fallback")
	if q != "Which backend should we use?" {
		t.Errorf("question = %q, want supplied policy question", q)
	}
	if len(opts) != 2 || opts[0] != "A" || opts[1] != "B" {
		t.Errorf("options = %+v, want [A B]", opts)
	}
}

func TestProvider_EscalationPrompt_FallsBackToProvidedFallback(t *testing.T) {
	p := NewProvider()
	violations := []gate.Violation{{Type: "arch", Description: "blah"}}
	annotations := []any{ViolationPolicy{ActionClass: ActionHumanDecision}}
	q, opts := p.EscalationPrompt("design_review", violations, annotations, "supplied fallback")
	if q != "Human review requested at design_review. arch – blah. What should change?" {
		t.Errorf("question = %q, want finding", q)
	}
	if !reflect.DeepEqual(opts, []string{"Address the reported issue"}) {
		t.Errorf("want one guidance option, got %d", len(opts))
	}
}

func TestProvider_EscalationPrompt_GateNameInDefault(t *testing.T) {
	p := NewProvider()
	violations := []gate.Violation{{Type: "arch", Description: "the design is bad"}}
	annotations := []any{ViolationPolicy{ActionClass: ActionHumanDecision}}
	q, _ := p.EscalationPrompt("design_review", violations, annotations, "")
	if !contains(q, "design_review") || !contains(q, "the design is bad") {
		t.Errorf("question = %q, want gate name + description", q)
	}
}

func TestProvider_EscalationPrompt_NoEscalationPolicies(t *testing.T) {
	p := NewProvider()
	violations := []gate.Violation{{Type: "x"}}
	annotations := []any{ViolationPolicy{ActionClass: ActionAutoFix}}
	q, opts := p.EscalationPrompt("g", violations, annotations, "fallback")
	if q != "Human review requested at g. x. What should change?" {
		t.Errorf("question = %q, want gate evidence", q)
	}
	if !reflect.DeepEqual(opts, []string{"Address the reported issue"}) {
		t.Errorf("opts len = %d, want guidance option", len(opts))
	}
}

func TestProvider_ClassifyForRetry(t *testing.T) {
	p := NewProvider()
	violations := []gate.Violation{
		{Type: "a"},
		{Type: "b"},
		{Type: "c"},
	}
	annotations := []any{
		ViolationPolicy{ActionClass: ActionAutoFix},
		ViolationPolicy{ActionClass: ActionHumanDecision},
		nil,
	}
	got := p.ClassifyForRetry(violations, annotations)
	want := []string{ActionAutoFix, ActionHumanDecision, ""}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("classify[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestAttachPolicy_PreservesParallelism(t *testing.T) {
	r := &gate.RunResult{
		Violations: []gate.Violation{
			{Type: "a", Description: "one"},
			{Type: "b", Description: "two"},
		},
	}
	AttachPolicy(r, ViolationPolicy{ActionClass: ActionAutoFix})
	AttachPolicy(r, ViolationPolicy{ActionClass: ActionHumanDecision})

	if len(r.Annotations) != len(r.Violations) {
		t.Fatalf("parallelism broken: violations=%d annotations=%d",
			len(r.Violations), len(r.Annotations))
	}
}

func TestAttachPolicy_ZeroValueStillAppends(t *testing.T) {
	r := &gate.RunResult{
		Violations: []gate.Violation{{Type: "a"}, {Type: "b"}},
	}
	AttachPolicy(r, ViolationPolicy{}) // intentional zero
	AttachPolicy(r, ViolationPolicy{ActionClass: ActionAutoFix})

	if len(r.Annotations) != 2 {
		t.Fatalf("annotations = %d, want 2 (zero must still append a slot)", len(r.Annotations))
	}
	if r.Annotations[0] != nil {
		t.Errorf("zero-value attach must store nil; got %+v", r.Annotations[0])
	}
}

func TestAttachPolicies_PadsAndTruncates(t *testing.T) {
	r := &gate.RunResult{
		Violations: []gate.Violation{{}, {}, {}},
	}
	AttachPolicies(r, []any{ViolationPolicy{ActionClass: "X"}})
	if len(r.Annotations) != 3 {
		t.Fatalf("annotations = %d, want 3 (padded)", len(r.Annotations))
	}
	if r.Annotations[1] != nil || r.Annotations[2] != nil {
		t.Errorf("padding should be nil; got %+v", r.Annotations)
	}

	r.Violations = []gate.Violation{{}}
	AttachPolicies(r, []any{ViolationPolicy{ActionClass: "X"}, ViolationPolicy{ActionClass: "Y"}})
	if len(r.Annotations) != 1 {
		t.Fatalf("annotations = %d, want 1 (truncated)", len(r.Annotations))
	}
}

func TestAttachPolicies_ExactLengthAssignsDirectly(t *testing.T) {
	r := &gate.RunResult{Violations: []gate.Violation{{}, {}}}
	in := []any{
		ViolationPolicy{ActionClass: "X"},
		ViolationPolicy{ActionClass: "Y"},
	}
	AttachPolicies(r, in)
	if len(r.Annotations) != 2 {
		t.Fatalf("annotations = %d, want 2", len(r.Annotations))
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestProvider_EscalationPrompt_FindingBeforeFallback(t *testing.T) {
	v := []gate.Violation{{Description: "Test checkout failed"}}
	a := []any{ViolationPolicy{ActionClass: ActionEscalate}}
	p := NewProvider()
	q, o := p.EscalationPrompt("verification", v, a, "Surface the exact question")
	if q != "Human review requested at verification. Test checkout failed. What should change?" || !reflect.DeepEqual(o, []string{"Address the reported issue"}) {
		t.Errorf("question=%q options=%q", q, o)
	}
	q, o = p.EscalationPrompt("verification", append(v, v...), append(a, ViolationPolicy{ActionClass: ActionHumanDecision, Question: "Accept?", Options: []string{"Yes"}}), "instruction")
	if q != "Accept?" || !reflect.DeepEqual(o, []string{"Yes"}) {
		t.Errorf("policy=%q options=%q", q, o)
	}
}
