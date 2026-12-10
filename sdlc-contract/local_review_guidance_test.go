package sdlccontract

import (
	"strings"
	"testing"
)

func TestSharedDesignReviewGuidanceFollowsProvider(t *testing.T) {
	for _, name := range []string{"design-documents", "agent-onboarding", "agent-supervision"} {
		t.Run(name, func(t *testing.T) {
			body, err := ReadDoc(name)
			if err != nil {
				t.Fatal(err)
			}
			text := strings.Join(strings.Fields(string(body)), " ")
			for _, term := range []string{
				"active review provider",
				`{{invoke "designs" "review"`,
				`{{invoke "docs" "get" "topic" "weft-local:design-attestation"}}`,
			} {
				if !strings.Contains(text, term) {
					t.Errorf("missing provider review guidance %q", term)
				}
			}
		})
	}
}

// TestTaskLifecycleDesignEnforcementDoesNotPromiseApproval pins the shared
// lifecycle topic against two claims that are false on weft-local: that
// `designs review` approves and auto-transitions the task, and that the review
// checks prior KB decisions (weft-local's structural review has no KB
// evaluator). The topic stays provider-neutral by keying the next step off the
// review response.
func TestTaskLifecycleDesignEnforcementDoesNotPromiseApproval(t *testing.T) {
	body, err := ReadDoc("task-lifecycle")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(strings.ToLower(string(body))), " ")
	for _, retired := range []string{
		"**if approved**: task auto-transitions",
		"the design review verifies that prior decisions",
	} {
		if strings.Contains(text, retired) {
			t.Errorf("task-lifecycle still carries the retired claim %q", retired)
		}
	}
	for _, term := range []string{`{{invoke "designs" "attest"`, "status_transition", "independent reviewer"} {
		if !strings.Contains(text, term) {
			t.Errorf("task-lifecycle's design enforcement omits %q", term)
		}
	}
}
