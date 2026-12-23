package weftsdlc

import (
	"strings"
	"testing"
)

// TestTicketLayeringPinnedInPlanningSkills pins the operator decision that weft
// sits BELOW a team tracker: a ticket carries the feature, its benefit and team
// triage; one ticket becomes one weft release (or epic); and the tasks,
// ordering, acceptance criteria, gates and evidence stay inside that plan. The
// link back to the ticket is a `ticket:<system>:<id>` release label.
//
// The guard also pins the sizing step (one release, a release train, or one ad
// hoc job) with a worked example per size, and the ban on importing tickets as
// tasks or exporting weft tasks as tickets. These are literal wording guards:
// they assert the anchors are present and say nothing about what a runtime
// enforces.
func TestTicketLayeringPinnedInPlanningSkills(t *testing.T) {
	cases := []struct {
		file     string
		heading  string
		required []string
	}{
		{
			file:    "plan-breakdown.md",
			heading: "## One Ticket, One Plan",
			required: []string{
				"one ticket becomes one weft release",
				"do not import tickets as tasks and do not export weft tasks as tickets",
				"**one release:** a single independently deployable increment",
				"**a release train:** an arc of releases",
				"**a one-off job:** work with no release plan",
				"plan size and execution are separate choices",
				"a bug ticket for a login redirect becomes one release",
				"one release per provider",
				"a one-off data backfill",
				"ticket:<system>:<id>",
				"ticket:github:owner/repo#123",
				"ticket:linear:abc-123",
				"weft releases list --label",
			},
		},
		{
			file:    "agent-dispatch-burndown.md",
			heading: "## Size The Work Before You Dispatch",
			required: []string{
				"github issues",
				"**one release:** a single independently deployable increment",
				"**a release train:** an arc of releases",
				"**a one-off job:** work with no release plan",
				"plan size and execution are separate choices",
				"a bound bug ticket becomes one release",
				"one release per provider",
				"a one-off probe or backfill",
				"weft tasks dispatch --placement adhoc",
				"ticket:<system>:<id>",
				"ticket:github:owner/repo#123",
				"ticket:linear:abc-123",
				"weft releases list --label",
			},
		},
		{
			file:    "first-use.md",
			heading: "## Where Weft Fits",
			required: []string{
				"weft sits below a team tracker",
				"one ticket becomes one weft release",
				"ticket:<system>:<id>",
				"ticket:github:owner/repo#123",
				"ticket:linear:abc-123",
				"weft releases list --label",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			text := readSkill(t, strings.TrimSuffix(tc.file, ".md"))
			section, ok := sectionByHeading(text, tc.heading)
			if !ok {
				t.Fatalf("%s has no %q heading", tc.file, tc.heading)
			}
			if strings.TrimSpace(strings.TrimPrefix(section, tc.heading)) == "" {
				t.Fatalf("%s has an empty %q section", tc.file, tc.heading)
			}
			collapsed := collapseForPhraseMatch(section)
			for _, phrase := range tc.required {
				if !requiredPhraseAppears(collapsed, phrase) {
					t.Errorf("%s %q is missing the anchor %q", tc.file, tc.heading, phrase)
				}
			}
		})
	}
}
