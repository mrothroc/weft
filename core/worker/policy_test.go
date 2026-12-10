package worker

import (
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestDefaultRetryPolicyProvider_PartitionAllAutoFix(t *testing.T) {
	p := DefaultRetryPolicyProvider()
	violations := []gate.Violation{
		{Type: "a"},
		{Type: "b"},
	}
	auto, autoAnn, esc, escAnn := p.Partition("g", violations, nil)
	if len(auto) != 2 {
		t.Errorf("auto = %d, want 2", len(auto))
	}
	if len(esc) != 0 {
		t.Errorf("escalate = %d, want 0", len(esc))
	}
	if escAnn != nil {
		t.Errorf("escAnn = %+v, want nil", escAnn)
	}
	// With no annotations supplied, autoAnn is nil too (default trivial policy).
	if autoAnn != nil {
		t.Errorf("autoAnn = %+v, want nil for default permissive provider", autoAnn)
	}
}

func TestDefaultRetryPolicyProvider_NoEscalation(t *testing.T) {
	p := DefaultRetryPolicyProvider()
	if p.ShouldEscalate([]gate.Violation{{Type: "x"}}, []any{"anything"}) {
		t.Errorf("default provider must never escalate")
	}
}

func TestDefaultRetryPolicyProvider_NoCustomPrompt(t *testing.T) {
	p := DefaultRetryPolicyProvider()
	q, opts := p.EscalationPrompt("g", []gate.Violation{{Type: "x"}}, nil, "fallback")
	if q != "" || opts != nil {
		t.Errorf("default provider must return empty prompt; got q=%q opts=%+v", q, opts)
	}
}

func TestDefaultRetryPolicyProvider_ClassifyEmpty(t *testing.T) {
	p := DefaultRetryPolicyProvider()
	violations := []gate.Violation{{Type: "x"}, {Type: "y"}}
	got := p.ClassifyForRetry(violations, nil)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	for i, v := range got {
		if v != "" {
			t.Errorf("classify[%d] = %q, want empty", i, v)
		}
	}
}

func TestDefaultRetryPolicyProvider_EmptyInputs(t *testing.T) {
	p := DefaultRetryPolicyProvider()
	auto, _, esc, _ := p.Partition("g", nil, nil)
	if len(auto) != 0 || len(esc) != 0 {
		t.Errorf("nil violations should produce empty groups; got auto=%d esc=%d", len(auto), len(esc))
	}
	if got := p.ClassifyForRetry(nil, nil); got != nil {
		t.Errorf("ClassifyForRetry(nil) = %+v, want nil", got)
	}
}
