package worker

import (
	"wefthq.dev/weft/core/gate"
)

// fakeActionClassProvider is a test-only RetryPolicyProvider that
// reads the ActionClass label from a parallel string slice indexed
// by violation. Tests that historically asserted via
// `gate.Violation.ActionClass` (removed in an earlier refactor) construct
// `(violations, []string{"AUTO_FIX","HUMAN_DECISION",...})` and
// hand the labels to this provider via the annotations carrier
// (each label string becomes an annotation entry).
//
// It also recognizes an "annotations" payload of:
//   - string: the ActionClass label.
//   - bool: a request_escalation flag (any true value escalates).
//   - struct{ Q string; Opts []string }: escalation prompt override.
//
// This stays in non-test code to avoid the test-file import dance,
// but it is intended for tests only.
type fakeActionClassProvider struct{}

// NewFakeActionClassProvider returns a test-only provider that
// understands string ActionClass labels stored in the annotations
// slice. Tests that previously set Violation.ActionClass now build
// a parallel `[]any` of labels and register this provider on the
// WorkflowRunner.
func NewFakeActionClassProvider() RetryPolicyProvider {
	return fakeActionClassProvider{}
}

func (fakeActionClassProvider) Partition(_ string, violations []gate.Violation, annotations []any) ([]gate.Violation, []any, []gate.Violation, []any) {
	var auto, esc []gate.Violation
	var autoAnn, escAnn []any
	for i, v := range violations {
		label, req, _ := decodeFakeAnn(annotations, i)
		if req || label == "HUMAN_DECISION" || label == "ESCALATE" {
			esc = append(esc, v)
			if i < len(annotations) {
				escAnn = append(escAnn, annotations[i])
			} else {
				escAnn = append(escAnn, nil)
			}
			continue
		}
		auto = append(auto, v)
		if i < len(annotations) {
			autoAnn = append(autoAnn, annotations[i])
		} else {
			autoAnn = append(autoAnn, nil)
		}
	}
	return auto, autoAnn, esc, escAnn
}

func (fakeActionClassProvider) EscalationPrompt(_ string, violations []gate.Violation, annotations []any, fallback string) (string, []string) {
	for i := range violations {
		_, _, prompt := decodeFakeAnn(annotations, i)
		if prompt.Q != "" {
			return prompt.Q, append([]string{}, prompt.Opts...)
		}
	}
	return fallback, []string{
		"Provide the preferred approach and resume",
		"Request another revision with specific guidance",
		"Cancel or re-scope the task",
	}
}

func (fakeActionClassProvider) ShouldEscalate(violations []gate.Violation, annotations []any) bool {
	for i := range violations {
		label, req, _ := decodeFakeAnn(annotations, i)
		if req || label == "HUMAN_DECISION" || label == "ESCALATE" {
			return true
		}
	}
	return false
}

func (fakeActionClassProvider) ClassifyForRetry(violations []gate.Violation, annotations []any) []string {
	if len(violations) == 0 {
		return nil
	}
	out := make([]string, len(violations))
	for i := range violations {
		label, _, _ := decodeFakeAnn(annotations, i)
		out[i] = label
	}
	return out
}

// FakeEscalationPrompt constructs an annotation payload that overrides
// the EscalationPrompt output. Use it to assert that the runner reads
// the per-violation Question/Options through the policy seam.
type FakeEscalationPrompt struct {
	Q    string
	Opts []string
}

func decodeFakeAnn(annotations []any, i int) (label string, requestEscalation bool, prompt FakeEscalationPrompt) {
	if i < 0 || i >= len(annotations) {
		return "", false, FakeEscalationPrompt{}
	}
	switch v := annotations[i].(type) {
	case string:
		label = v
	case bool:
		requestEscalation = v
	case FakeEscalationPrompt:
		prompt = v
		label = "HUMAN_DECISION" // implicit escalate when a prompt is set
	}
	return label, requestEscalation, prompt
}
