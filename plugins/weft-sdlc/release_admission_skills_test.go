package weftsdlc

import (
	"io/fs"
	"os"
	"strings"
	"testing"
)

// TestReleaseAdmissionPinnedInSkills pins operator decisions in the
// skills that act on them:
//   - no claim or dispatch into a release that is not in_progress, read with
//     releases get before every claim and dispatch, design-required claims
//     included, and carried in the dispatch prompt;
//   - a new release is composed from the top of the WSJF ranking across the
//     backlog and all planned releases, within the size cap, and work is added
//     to an in-progress release only with the operator's approval;
//   - the release diff is measured against the review provider's own capacity
//     before the first deploy review call, and the scope decision goes to the
//     operator up front;
//   - the generic deploy and review-burndown skills defer release-range,
//     attribution and deploy-evidence semantics to the active provider's
//     ceremony skill instead of restating provider rules;
//   - planning rechecks task premises, hand-back checks shared-contract
//     consumers, coordination tracks review capacity after each merge, and
//     deployment starts with a merge freeze.
//
// These are literal wording guards: they assert the anchors are present and
// say nothing about what a runtime enforces.
func TestReleaseAdmissionPinnedInSkills(t *testing.T) {
	cases := []struct {
		file      string
		heading   string
		required  []string
		forbidden []string
	}{
		{
			file:    "agent-dispatch-burndown.md",
			heading: "## Required Check: The Parent Release Is in_progress",
			required: []string{
				`releases action=get id="<release_id>"`,
				"dispatch only when its status is `in_progress`",
				"do not claim and do not dispatch",
				"this includes design-required tasks",
				"claiming a `needs_design` task starts work",
				"starting a release is a planning decision, not a way to unblock a dispatch",
			},
		},
		{
			file:    "agent-dispatch-burndown.md",
			heading: "## Dispatch Prompt Requirements",
			required: []string{
				"the parent release check: the release id and the status you read with `releases action=get` immediately before dispatch, which must be `in_progress`",
			},
		},
		{
			file:    "coordinator-task-discipline.md",
			heading: "## Pre-dispatch premise check",
			required: []string{
				"**required: the parent release is in_progress.**",
				`releases action=get id="<release_id>"`,
				"do not claim and do not dispatch",
				"design-required (`needs_design`) claims are included",
				"starting a release is a planning decision",
			},
		},
		{
			file:    "plan-breakdown.md",
			heading: "## Compose The Release From The WSJF Ranking",
			required: []string{
				"compose a new release from the top of the wsjf ranking across the backlog and all planned releases",
				"not from whichever planned release happens to be next",
				"re-measure each candidate task's premise against current main before scoring it or pulling it into a release",
				"record the commit or pr that fixed it on the task and leave the task out of the release",
				"§ \"pre-dispatch premise check\"",
				"§ \"wsjf prioritization\"",
				"until the release reaches the size cap in § \"release size\"",
				"do not add work to an in-progress release without the operator's approval of that specific addition",
				"enforces this with an audited approval on the addition",
				"never work around the refusal",
			},
		},
		{
			file:    "plan-review-burndown.md",
			heading: "## Run The Gate",
			required: []string{
				"compose from the top of the wsjf ranking across the backlog and all planned releases",
				"within the size cap",
				"do not add work to an in-progress release without the operator's approval of that specific addition",
				"never work around the refusal",
			},
		},
		{
			// Completing from the claim is refused (release_check_required):
			// the task must first enter its checked work state.
			file:    "coordinator-task-discipline.md",
			heading: "## Case 1: Solo Work",
			required: []string{
				`tasks action=update task_id="<id>" agent_id="<your_id>" status=in_progress`,
				"completing straight from `claimed` is refused with `release_check_required`",
			},
		},
		{
			file:    "agent-dispatch-burndown.md",
			heading: "## Verification Loop",
			required: []string{
				"at hand-back, run checks for the consumers found by the [fence derivation](#fence-derivation) consumer search",
				"run at least `make verify-generated` and the e2e packages those consumers live in",
				"the task must be in its checked work state (`in_progress` on the stock workflow)",
				"completing straight from `claimed` is refused with `release_check_required`",
			},
		},
		{
			file:    "coordinator-task-discipline.md",
			heading: "## Track Release Size After Each Merge",
			required: []string{
				"after each merge, add a tracked checklist item",
				"compare the release's related files and diff bytes with the provider's measured per-call capacity",
				"from the covered list in an `incomplete` result",
				"§ \"size each release for one review\"",
			},
		},
		{
			file:    "deploy-ceremony.md",
			heading: "## Pre-Deploy Checklist",
			required: []string{
				"the checks: 1. **choose the deploy commit and freeze merges.**",
				"freeze merges into the default branch until the deploy transition finishes",
				"a review provider may refuse a root that is behind or diverged from the live default branch, or has a detached head",
				"release-range semantics, commit attribution",
				"belong to the active review and storage provider",
				"active provider's shipped ceremony skill",
				"including deletions, tests and staged copies",
				"git diff <base> <deploy head> | wc -c",
			},
			forbidden: []string{
				"release_range",
				"--release-range",
				"commit attribution lines are then optional",
				"first-parent commit",
				"every path in `git diff --name-only",
			},
		},
		// The generic review-burndown skill defers provider range, attribution
		// and deploy-evidence semantics to the active provider's ceremony skill
		// instead of restating them.
		{
			file:    "code-review-burndown.md",
			heading: "## Run The Review",
			required: []string{
				"release-range semantics, commit attribution",
				"belong to that provider",
				"active provider's shipped ceremony skill",
				"for weft-local",
			},
			forbidden: []string{
				"release_range",
				"--release-range",
				"commit attribution lines are then optional",
				"every path touched in that range",
			},
		},
		{
			file:    "agent-dispatch-burndown.md",
			heading: "## Keep The Release Reviewable",
			required: []string{
				"release_range",
			},
		},
		{
			file:    "deploy-ceremony.md",
			heading: "## Measure The Release Diff Before The First Review Call",
			required: []string{
				"before the first release-scoped review call, measure the release diff",
				"take that capacity from the provider itself",
				"never from a number copied into a doc",
				"bring the scope decision to the operator up front, before spending any review calls",
			},
		},
	}
	for _, tc := range cases {
		t.Run(strings.TrimSuffix(tc.file, ".md")+tc.heading, func(t *testing.T) {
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
			for _, phrase := range tc.forbidden {
				if forbiddenPhraseAppears(collapsed, phrase) {
					t.Errorf("%s %q still contains provider-specific range wording %q", tc.file, tc.heading, phrase)
				}
			}
		})
	}
}

// TestReleaseSizingGuidanceUsesOneReviewAndByteMeasure pins the operator
// decision that one complete release review must cover the release, that task
// count does not predict review size, and that release size is measured by the
// cumulative reviewed diff from the provider's own latest limits. The served
// topic owns the planning contract; the three coordinator skills carry the
// per-merge measurement and post-merge split rules; deploy-ceremony carries
// the same measurement before the first review call. These are literal wording
// guards, not statements about what a runtime enforces.
func TestReleaseSizingGuidanceUsesOneReviewAndByteMeasure(t *testing.T) {
	repo := os.DirFS("../..")
	data, err := fs.ReadFile(repo, "sdlc-contract/docs/release-planning.md")
	if err != nil {
		t.Fatalf("read release-planning.md: %v", err)
	}
	topic := collapseForPhraseMatch(string(data))
	if strings.Contains(topic, "a few review calls") {
		t.Error("release-planning.md still says a release may need a few review calls")
	}
	for _, phrase := range []string{
		"one complete release review must cover the release",
		"task count does not predict review size",
		"a range-scoped review counts every first-parent commit in its window, including interleaved commits from other releases",
		"git diff <base> head | wc -c",
		"file count",
		"the limits named in your review provider's most recent size report or refusal",
		"split a release before its tasks merge",
		"never move a completed (merged) task between releases",
		"keep its tasks together and bring the size decision to the operator",
	} {
		if !requiredPhraseAppears(topic, phrase) {
			t.Errorf("release-planning.md is missing the release sizing anchor %q", phrase)
		}
	}

	measurement := []string{
		"after each merge",
		"compare the cumulative release diff",
		"git diff <base> head | wc -c",
		"file count",
		"limits named in your review provider's most recent size report or refusal",
		"move the remaining unstarted tasks to a follow-up release",
		"before crossing them",
		"a range-scoped review counts every first-parent commit in its window, including interleaved commits from other releases",
	}
	postMerge := []string{
		"split a release before its tasks merge",
		"never move a completed (merged) task between releases",
		"change evidence is bound to the release named at review time and cannot be renewed after main passes the squash",
		"keep its tasks together and bring the size decision to the operator",
	}
	for _, tc := range []struct {
		file     string
		heading  string
		required []string
	}{
		{
			file:     "plan-breakdown.md",
			heading:  "## Size Each Release For One Review",
			required: append(append([]string{}, measurement...), postMerge...),
		},
		{
			file:     "agent-dispatch-burndown.md",
			heading:  "## Keep The Release Reviewable",
			required: append(append([]string{}, measurement...), postMerge...),
		},
		{
			file:     "coordinator-task-discipline.md",
			heading:  "## Track Release Size After Each Merge",
			required: append(append([]string{}, measurement...), postMerge...),
		},
		{
			file:    "deploy-ceremony.md",
			heading: "## Measure The Release Diff Before The First Review Call",
			required: []string{
				"before the first release-scoped review call, measure the release diff",
				"git diff <base> head | wc -c",
				"file count",
				"limits named in your review provider's most recent size report or refusal",
				"move unstarted tasks to a follow-up release",
				"before crossing them",
			},
		},
	} {
		t.Run(strings.TrimSuffix(tc.file, ".md"), func(t *testing.T) {
			section, ok := sectionByHeading(readSkill(t, strings.TrimSuffix(tc.file, ".md")), tc.heading)
			if !ok {
				t.Fatalf("%s has no %q heading", tc.file, tc.heading)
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
