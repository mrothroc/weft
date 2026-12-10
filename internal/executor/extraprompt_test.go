package executor_test

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/claude"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// stringerVal is a typed plugin value that implements fmt.Stringer.
type stringerVal struct{ s string }

func (v stringerVal) String() string { return v.s }

func TestRenderableExtra_RenderRules(t *testing.T) {
	extra := map[string]any{
		"a.string":               "plain-string-value",
		"b.stringer":             stringerVal{s: "stringer-value"},
		"c.int":                  42,
		"d.bool":                 true,
		"weft.complexity_signal": 7,             // reserved → skipped
		"weft.future_signal":     "do-not-leak", // reserved → skipped
	}

	got := executor.RenderableExtra(extra)

	// Reserved keys must not appear; deterministic key-sorted order.
	want := []string{
		"plain-string-value", // a.string
		"stringer-value",     // b.stringer
		"42",                 // c.int via %v
		"true",               // d.bool via %v
	}
	if len(got) != len(want) {
		t.Fatalf("RenderableExtra len = %d (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("RenderableExtra[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}

	joined := strings.Join(got, "\n")
	if strings.Contains(joined, "7") {
		t.Errorf("reserved weft.complexity_signal leaked into rendered extras: %v", got)
	}
	if strings.Contains(joined, "do-not-leak") {
		t.Errorf("reserved weft.future_signal leaked into rendered extras: %v", got)
	}
}

func TestIsReservedExtraKey(t *testing.T) {
	cases := map[string]bool{
		"weft.complexity_signal": true,
		"weft.anything":          true,
		"weft.":                  true,
		"root":                   false,
		"provider.section":       false,
		"complexity_signal":      false,
	}
	for k, want := range cases {
		if got := executor.IsReservedExtraKey(k); got != want {
			t.Errorf("IsReservedExtraKey(%q) = %v, want %v", k, got, want)
		}
	}
}

// TestExtraRenderedConsistentlyAcrossAdapters asserts the same Extra map
// produces equivalent prompts across all three adapters (claude template,
// codex + opencode via the shared cliexec builder): every non-reserved value
// renders in each, and no reserved weft.* signal leaks into any of them.
func TestExtraRenderedConsistentlyAcrossAdapters(t *testing.T) {
	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			ID:          "t1",
			Title:       "Cross-adapter extra rendering",
			Description: "Ensure Extra renders the same everywhere",
			Status:      "in_progress",
			Priority:    "high",
		},
		Context: executor.ExecutionContext{
			Extra: map[string]any{
				"alpha.string":           "ALPHA-STRING",
				"beta.stringer":          stringerVal{s: "BETA-STRINGER"},
				"gamma.int":              99,
				"weft.complexity_signal": 5, // reserved → must NOT leak anywhere
			},
		},
	}

	claudePrompt, err := claude.GeneratePrompt(quest)
	if err != nil {
		t.Fatalf("claude.GeneratePrompt: %v", err)
	}
	// cliexec is the shared builder for both codex and opencode adapters.
	cliPrompt := cliexec.BuildQuestPrompt(quest)

	prompts := map[string]string{
		"claude":         claudePrompt,
		"codex/opencode": cliPrompt,
	}

	// Every non-reserved value must appear in every adapter's prompt.
	mustContain := []string{"ALPHA-STRING", "BETA-STRINGER", "99"}
	for adapter, p := range prompts {
		for _, want := range mustContain {
			if !strings.Contains(p, want) {
				t.Errorf("%s prompt missing %q\n--- prompt ---\n%s", adapter, want, p)
			}
		}
		// The reserved signal must never leak into any adapter's prompt.
		if strings.Contains(p, "weft.complexity_signal") {
			t.Errorf("%s prompt leaked reserved key name:\n%s", adapter, p)
		}
	}
}
