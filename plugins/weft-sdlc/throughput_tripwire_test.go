package weftsdlc

import (
	"regexp"
	"strings"
	"testing"
)

// TestThroughputTripwirePinnedInDispatchSkill pins the per-round bookkeeping
// that feeds agent-supervision's throughput tripwire. A supervisor that never
// records each resumed round's output and token use cannot see the collapse the
// tripwire is written for, and a round scoped to several items is the shape in
// which output collapsed. The skill points at the doc for the trigger and the
// default ceiling instead of restating them, so the ceiling has one home.
func TestThroughputTripwirePinnedInDispatchSkill(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/agent-dispatch-burndown.md")
	if err != nil {
		t.Fatalf("read embedded skill: %v", err)
	}
	flat := strings.Join(strings.Fields(strings.ToLower(string(body))), " ")

	for _, phrase := range []string{
		"### throughput per resumed round",
		"record each resumed round's concrete output",
		"cumulative input tokens",
		"one item per round",
		"commit after each group",
		`"dispatch-side failure modes"`,
		"throughput tripwire",
	} {
		if !strings.Contains(flat, phrase) {
			t.Errorf("agent-dispatch-burndown.md does not contain the required phrase %q", phrase)
		}
	}

	// The default ceiling lives only in agent-supervision; a copy here would
	// drift from it.
	if m := regexp.MustCompile(`[0-9]+ ?[kmb]? (cumulative )?(input )?tokens`).FindString(flat); m != "" {
		t.Errorf("agent-dispatch-burndown.md restates a token figure %q; point at agent-supervision instead", m)
	}
}
