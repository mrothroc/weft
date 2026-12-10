package sdlccontract

import (
	"regexp"
	"strings"
	"testing"
)

const executorStrengthHeading = "### Verification burden follows executor strength"

// executorStrengthSection returns the agent-supervision subsection that ties
// the verification burden to executor strength, and checks it sits between
// the REVIEWER role and the Ground Truth Principle it builds on.
func executorStrengthSection(t *testing.T) string {
	t.Helper()
	body, err := ReadDoc("agent-supervision")
	if err != nil {
		t.Fatalf("ReadDoc(agent-supervision): %v", err)
	}
	text := string(body)
	start := strings.Index(text, "\n"+executorStrengthHeading+"\n")
	if start < 0 {
		t.Fatalf("agent-supervision.md has no %q subsection", executorStrengthHeading)
	}
	reviewer := strings.Index(text, "the supervising session is the **REVIEWER**")
	groundTruth := strings.Index(text, "\n### Ground Truth Principle\n")
	if reviewer < 0 || groundTruth < 0 || reviewer > start || start > groundTruth {
		t.Fatal("the executor-strength subsection must sit between the REVIEWER role and the Ground Truth Principle")
	}
	section := text[start+1:]
	if end := strings.Index(section[len(executorStrengthHeading):], "\n#"); end >= 0 {
		section = section[:len(executorStrengthHeading)+end]
	}
	return section
}

func TestAgentSupervision_VerificationBurdenFollowsExecutorStrength(t *testing.T) {
	section := executorStrengthSection(t)
	lower := strings.Join(strings.Fields(strings.ToLower(section)), " ")
	required := []struct{ phrase, why string }{
		{"the verification burden is a function of executor strength", "the load-bearing idea"},
		{"so is the reviewer's required capability", "the reviewer's capability follows the burden"},
		{"buys a larger review burden", "a cheaper executor is a trade, not a free saving"},
		{"a driver, not a hard rule", "preserve the operator's calibration"},
		{"does not require two models", "must not mandate two models"},
		{"no gate enforces it", "must not read as a gate-enforceable rule"},
		{"asserts a verification it did not perform", "name the failure mode"},
		{"indistinguishable from a true one", "a false verification with a correct conclusion looks true"},
		{"no negative claim from that executor can be taken at face value", "state the consequence"},
		{"positive control", "give the reviewer something to do"},
		{"ground truth principle", "point at the existing principle rather than restating it"},
		{"one wave", "state the evidence base"},
		{"not a controlled comparison", "state the evidence base's limits"},
		{"the operator's own prior research", "attribute the operator's research as theirs"},
		{"engine and model", "point at the measurement path that should inform the policy"},
	}
	for _, r := range required {
		if !strings.Contains(lower, r.phrase) {
			t.Errorf("executor-strength subsection missing %q: %s", r.phrase, r.why)
		}
	}
	// Model names and prices rot faster than any other fact; the principle is
	// stated in relative terms and the measurement lives in data.
	volatile := regexp.MustCompile(`(?i)\b(grok|deepseek|claude|opus|sonnet|haiku|fable|gpt|gemini|llama|mistral|qwen|kimi)\b|\$\s*\d|\d+(\.\d+)?\s*x\s+cheaper|per[- ]token`)
	if m := volatile.FindString(section); m != "" {
		t.Errorf("executor-strength subsection names a model or price (%q); state relative strength and cost only", m)
	}
}
