package adhoclease

import (
	"strings"
	"testing"
)

func TestRecoverBindingNextPolicyNamesSettledReleaseForms(t *testing.T) {
	result := bindingResult(bindingRecoverySnapshot{BindingRecoveryEntry: BindingRecoveryEntry{
		ID: "binding-id", Run: "run-id", Task: "task-id", Epoch: "epoch",
	}}, Receipt{}, false, "never-reserved")
	if result.State != "confirmed" {
		t.Fatalf("state=%q", result.State)
	}
	policy := result.NextPolicy
	for _, want := range []string{"--reason", "--override-by", "--override-reason", "settled"} {
		if !strings.Contains(policy, want) {
			t.Errorf("next_task_policy_step missing %q: %s", want, policy)
		}
	}
	if strings.Contains(policy, "ordinary task release") {
		t.Errorf("next_task_policy_step still names ordinary task release: %s", policy)
	}
}
