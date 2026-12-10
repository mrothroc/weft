package cliexec_test

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/claude"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// engineProcessRuleLiteral is deliberately a test literal, not the production
// constant, so a mutation of the rule text makes this test fail.
const engineProcessRuleLiteral = "Process hygiene: do not start background load generators or detached processes (no nohup, setsid, disown or trailing &). Never use pkill or killall. Before you finish, stop and reap every process you started, by its PID or process group. Keep scratch files inside the workspace, never under /tmp or another shared directory."

// engineProcessRuleClauses are the four obligations the rule must convey. A
// mutation that drops any clause from the rendered prompt fails here.
var engineProcessRuleClauses = []string{
	"do not start background load generators or detached processes",
	"no nohup, setsid, disown or trailing &",
	"Never use pkill or killall",
	"stop and reap every process you started, by its PID or process group",
	"Keep scratch files inside the workspace, never under /tmp or another shared directory",
}

// TestManagedEnginePromptCarriesProcessHygieneRule asserts every CLI engine's
// real prompt builder renders the process-hygiene rule when runcomposition has
// framed a managed description.
func TestManagedEnginePromptCarriesProcessHygieneRule(t *testing.T) {
	description := cliexec.PrependEngineProcessRule(cliexec.PrependNamedResultInstruction("task body"))
	for _, tc := range []struct {
		name   string
		render func(*executor.Quest) (string, error)
	}{
		{"pi", func(q *executor.Quest) (string, error) { return cliexec.BuildQuestPrompt(q), nil }},
		{"codex", func(q *executor.Quest) (string, error) { return cliexec.BuildQuestPrompt(q), nil }},
		{"claude", claude.GeneratePrompt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quest := &executor.Quest{}
			quest.Task.Description = description
			prompt, err := tc.render(quest)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(prompt, engineProcessRuleLiteral) {
				t.Fatalf("%s prompt lacks the process-hygiene rule literal:\n%s", tc.name, prompt)
			}
			for _, clause := range engineProcessRuleClauses {
				if !strings.Contains(prompt, clause) {
					t.Fatalf("%s prompt lacks rule clause %q:\n%s", tc.name, clause, prompt)
				}
			}
		})
	}
}

func TestPrependEngineProcessRuleIdempotent(t *testing.T) {
	once := cliexec.PrependEngineProcessRule("task body")
	twice := cliexec.PrependEngineProcessRule(once)
	if once != twice {
		t.Fatalf("PrependEngineProcessRule duplicated the rule:\nfirst:\n%s\nsecond:\n%s", once, twice)
	}
	if count := strings.Count(twice, engineProcessRuleLiteral); count != 1 {
		t.Fatalf("rule appears %d times, want one:\n%s", count, twice)
	}
}
