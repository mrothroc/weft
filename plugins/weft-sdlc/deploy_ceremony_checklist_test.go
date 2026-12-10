package weftsdlc

import (
	"regexp"
	"strings"
	"testing"
)

// TestDeployCeremonyChecklist_BindsEntriesToReleaseAndCommit pins the deploy
// checklist contract: every tracked entry carries the release id, the deploy
// commit, a command/result reference and a verdict, and evidence recorded
// against an earlier commit is invalid once the deploy commit moves.
//
// WHY: agents deployed with a checklist whose entries were only "the check
// passed". When the tree moved (a new commit, an amend, a re-merge) the old
// green entries were silently reused as evidence for a different artifact, and
// nothing in the entry said which release or commit it had actually verified.
// The remedy is bookkeeping the entry carries itself, because the runtime gate
// reads review evidence, not this checklist — the skill is guidance, and
// guidance is only as good as the fields it demands.
func TestDeployCeremonyChecklist_BindsEntriesToReleaseAndCommit(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/deploy-ceremony.md")
	if err != nil {
		t.Fatalf("read embedded deploy ceremony skill: %v", err)
	}
	text := string(body)

	// Both sections must carry the harness-neutral tracking instruction; the
	// pre-deploy checklist additionally owns the per-entry fields and the
	// invalidation rule.
	sections := []struct {
		heading string
		anchors []struct{ phrase, why string }
	}{
		{
			heading: "## In-flight deploy flows",
			anchors: []struct{ phrase, why string }{
				{"tracked checklist", "the re-created items must be named as tracked checklist entries, not by one harness's tool"},
				{"whatever task or todo tool", "tracking is delegated to whatever the current harness provides"},
				{"written checklist in the conversation", "a harness with no task tool still has a harness-neutral fallback"},
				{"release id and the deploy commit", "each re-created entry is bound to the release and commit it covers"},
			},
		},
		{
			heading: "## Pre-Deploy Checklist",
			anchors: []struct{ phrase, why string }{
				{"one tracked checklist entry per check", "one tracked entry per check is the unit of evidence"},
				{"the release id", "every entry identifies the release it belongs to"},
				{"full SHA of the tree being deployed", "every entry identifies the exact commit it verified"},
				{"the command run", "an entry references the command and its result"},
				{"**the verdict** — the completed outcome", "an entry records the verdict, not merely that a command ran"},
				{"is invalid and must be re-run against the", "evidence from an earlier commit must not survive a commit change"},
			},
		},
	}

	for _, s := range sections {
		t.Run(strings.TrimPrefix(s.heading, "## "), func(t *testing.T) {
			section, ok := sectionByHeading(text, s.heading)
			if !ok {
				t.Fatalf("deploy-ceremony.md has no %q heading", s.heading)
			}
			if strings.TrimSpace(strings.TrimPrefix(section, s.heading)) == "" {
				t.Fatalf("deploy-ceremony.md has an empty %q section", s.heading)
			}
			// forbiddenPhraseAppears collapses the PATTERN only; collapse the body
			// here too, or a hard-wrapped anchor is a permanently dead assertion.
			collapsed := collapseForPhraseMatch(section)
			for _, a := range s.anchors {
				if !forbiddenPhraseAppears(collapsed, a.phrase) {
					t.Errorf("deploy-ceremony.md %q is missing the %q anchor (%s)", s.heading, a.phrase, a.why)
				}
			}
		})
	}
}

// TestHarnessNeutral_NoMandatoryTodoWrite pins that the three deploy/verify
// skills do not make one harness's task tool mandatory.
//
// WHY: these skills are embedded in a plugin and installed into several AI
// clients, and only some of them provide a TodoWrite tool. An unconditional
// "create one TodoWrite item" is an instruction an agent in another harness
// cannot follow, so it gets skipped — losing the tracking the instruction
// existed to create. Naming a tool is therefore allowed only as an example,
// which is what the "such as"/"e.g." marker in the same sentence signals.
//
// The rule is deliberately line-shape-free and modest: it forbids an
// unconditional imperative, not every mention. This is a literal guard on
// wording (ADR 0017), so a paraphrase that still mandates TodoWrite can pass;
// the reach is stated here rather than overstated.
//
// The WHOLE file is scanned, frontmatter included: the frontmatter
// description is what a client reads to decide when to load the skill, and
// the plugin manifest's skill descriptions are derived from it, so a mandate
// there reaches agents before the body does.
func TestHarnessNeutral_NoMandatoryTodoWrite(t *testing.T) {
	for _, skill := range []string{
		"deploy-ceremony",
		"deploy-verification",
		"test-verification-burndown",
	} {
		t.Run(skill, func(t *testing.T) {
			body, err := SkillsFS.ReadFile("skills/" + skill + ".md")
			if err != nil {
				t.Fatalf("read embedded skill %s: %v", skill, err)
			}
			text := string(body)
			if strings.TrimSpace(text) == "" {
				t.Fatalf("%s.md is empty", skill)
			}
			for _, s := range sentences(text) {
				if !strings.Contains(strings.ToLower(s), "todowrite") {
					continue
				}
				if strings.Contains(s, "such as") || strings.Contains(s, "e.g") {
					continue
				}
				t.Errorf("%s.md mandates TodoWrite without naming it as an example: %q", skill, strings.TrimSpace(s))
			}
		})
	}
}

var sentenceSplit = regexp.MustCompile(`[.!?]\s+`)

// sentences splits prose into sentence-ish units so a TodoWrite mention can be
// checked against the sentence that carries it. "e.g." and "i.e." are protected
// first: the trailing period is dropped so the abbreviation stays inside its
// sentence (and so "e.g" remains visible as the example marker). The split is
// heuristic, which is why the rule it serves is stated as a wording guard.
func sentences(text string) []string {
	protected := strings.ReplaceAll(text, "e.g.", "e.g")
	protected = strings.ReplaceAll(protected, "i.e.", "i.e")
	return sentenceSplit.Split(protected, -1)
}
