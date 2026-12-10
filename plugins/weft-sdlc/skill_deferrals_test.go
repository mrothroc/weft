package weftsdlc

import (
	"strings"
	"testing"
)

func TestDeployCeremony_ShowsAuditedDeferralCLI(t *testing.T) {
	for file, phrases := range map[string][]string{
		"skills/deploy-ceremony.md": {
			"--code-review-deferrals", "--operator '<identity>'", `"finding":`, `"task_id":`, `"named_test":`, `"reason":`,
			"copy the finding reference", "in the task's acceptance criteria", "critical and high security, isolation, or data-loss", "same transaction",
		},
		"skills/code-review-burndown.md": {
			"linked backlog task, the named test and the reason", "audited deferrals", "deploy-ceremony",
		},
	} {
		body, err := SkillsFS.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, phrase := range phrases {
			if !strings.Contains(collapseForPhraseMatch(string(body)), phrase) {
				t.Errorf("%s missing anchor %q", file, phrase)
			}
		}
	}
}
