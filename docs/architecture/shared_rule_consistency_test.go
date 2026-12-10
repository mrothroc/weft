package architecture_test

import (
	"os"
	"strconv"
	"strings"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	shareddesigns "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
	weftsdlc "wefthq.dev/weft/plugins/weft-sdlc"
)

// TestSharedRuleConsistency pins every rule the shipped docs and skills state in
// more than one artifact. A rule copied into several files drifts silently: an edit lands
// in one copy and not the others, or a copy is removed outright, and nothing
// fails until a reader follows the stale one. This test makes that failure
// loud — each rule declares the artifacts that state it and the terms every one
// of those artifacts must carry, so a removed copy or a contradicting rewrite
// fails here by naming the rule, the file and the missing term.
//
// A term is an equivalence class of spellings (e.g. "release_id" /
// "release-id" / "release id"), matched case-insensitively against the
// whitespace-collapsed body, because the artifacts legitimately write the same
// identifier in different syntaxes: a weft-sdlc skill says
// `release_id`, a sdlc-contract operator workflow says `--release-id`.
//
// Each rule requires at least two artifacts: a rule stated in one file is not a
// consistency rule, and a table entry that lost its other files would otherwise
// pass vacuously.
func TestSharedRuleConsistency(t *testing.T) {
	// R1: the canonical design-section list. Derived from the single source of
	// truth so a section removed or renamed there fails every doc that still
	// teaches the old set.
	sections := shareddesigns.CanonicalSections()
	if len(sections) == 0 {
		t.Fatal("shareddesigns.CanonicalSections() returned no sections; R1 would pass vacuously")
	}

	// plugins/weft-local/skill.md is not in the plugin's embedded bundle, so it
	// is read from the source tree (this test runs in docs/architecture/).
	skillMD, err := os.ReadFile("../../plugins/weft-local/skill.md")
	if err != nil {
		t.Fatalf("read weft-local skill.md: %v", err)
	}

	type artifact struct {
		name string
		body string
		// marker, when non-empty, must also appear in this artifact. It is
		// usually the rule's section heading, which discriminates a live
		// section from a mere cross-reference to it; an artifact that states
		// the rule under its own heading is pinned on a phrase of its body.
		marker string
	}

	type rule struct {
		name string
		// terms are equivalence classes; an artifact satisfies a term when any
		// one spelling appears.
		terms     [][]string
		artifacts []artifact
	}

	rules := []rule{
		{
			name:  "R1 canonical design sections",
			terms: canonicalSectionTerms(sections),
			artifacts: []artifact{
				{name: "plugins/weft-local/skill.md", body: string(skillMD)},
				{name: "plugins/weft-local/skills/sdlc.md", body: readEmbedded(t, weftlocal.SkillsFS, "skills/sdlc.md")},
				{name: "sdlc-contract/docs/design-documents.md", body: readContractDoc(t, "design-documents")},
				{name: "sdlc-contract/docs/agent-supervision.md", body: readContractDoc(t, "agent-supervision")},
			},
		},
		{
			name: "R2 KB decide readback",
			terms: [][]string{
				{"decision_id"},
				{"results[0]"},
				{"reconciled before any retry"},
				{"not proof the record is yours"},
			},
			artifacts: []artifact{
				{name: "plugins/weft-sdlc/skills/code-review-burndown.md", body: readEmbedded(t, weftsdlc.SkillsFS, "skills/code-review-burndown.md")},
				{name: "plugins/weft-sdlc/skills/plan-review-burndown.md", body: readEmbedded(t, weftsdlc.SkillsFS, "skills/plan-review-burndown.md")},
				{name: "plugins/weft-sdlc/skills/test-verification-burndown.md", body: readEmbedded(t, weftsdlc.SkillsFS, "skills/test-verification-burndown.md")},
				{name: "plugins/weft-sdlc/skills/deploy-verification.md", body: readEmbedded(t, weftsdlc.SkillsFS, "skills/deploy-verification.md")},
				{name: "plugins/weft-sdlc/skills/deploy-ceremony.md", body: readEmbedded(t, weftsdlc.SkillsFS, "skills/deploy-ceremony.md")},
				{name: "plugins/weft-sdlc/skills/plan-breakdown.md", body: readEmbedded(t, weftsdlc.SkillsFS, "skills/plan-breakdown.md")},
				{name: "sdlc-contract/docs/agent-supervision.md", body: readContractDoc(t, "agent-supervision")},
				{name: "sdlc-contract/docs/planning-workflow.md", body: readContractDoc(t, "planning-workflow")},
			},
		},
		{
			name: "R3 original-guidance reuse on re-review",
			terms: [][]string{
				{"original guidance"},
				{"unchanged"},
				{"byte-for-byte"},
				{"ledger"},
			},
			artifacts: []artifact{
				{name: "plugins/weft-sdlc/skills/code-review-burndown.md", body: readEmbedded(t, weftsdlc.SkillsFS, "skills/code-review-burndown.md")},
				{name: "sdlc-contract/docs/agent-supervision.md", body: readContractDoc(t, "agent-supervision")},
			},
		},
		{
			name: "R4 release id and deploy-commit binding",
			terms: [][]string{
				{"release_id", "release-id", "release id"},
				{"deploy commit"},
				{"release-scoped"},
			},
			artifacts: []artifact{
				{name: "plugins/weft-sdlc/skills/deploy-ceremony.md", body: readEmbedded(t, weftsdlc.SkillsFS, "skills/deploy-ceremony.md")},
				{name: "sdlc-contract/docs/release-deploy-ceremony.md", body: readContractDoc(t, "release-deploy-ceremony")},
				{name: "plugins/weft-sdlc/skills/code-review-burndown.md", body: readEmbedded(t, weftsdlc.SkillsFS, "skills/code-review-burndown.md")},
				{name: "plugins/weft-local/skills/sdlc.md", body: readEmbedded(t, weftlocal.SkillsFS, "skills/sdlc.md")},
				{name: "sdlc-contract/docs/agent-supervision.md", body: readContractDoc(t, "agent-supervision")},
			},
		},
		{
			name: "R5 pre-dispatch premise check",
			terms: [][]string{
				{"recorded revision"},
				{"observed"},
				{"inferred"},
				{"unverified"},
				{"consumer"},
			},
			artifacts: []artifact{
				{
					name:   "sdlc-contract/docs/agent-supervision.md",
					body:   readContractDoc(t, "agent-supervision"),
					marker: "## Pre-dispatch premise check",
				},
				{
					// This topic states the rule under its own heading
					// (validating the fence before the first mutation) rather
					// than the canonical one, so it is pinned on its body
					// phrasing instead.
					name:   "sdlc-contract/docs/agent-onboarding.md",
					body:   readContractDoc(t, "agent-onboarding"),
					marker: "no fence or premise record",
				},
				{
					name:   "plugins/weft-sdlc/skills/agent-dispatch-burndown.md",
					body:   readEmbedded(t, weftsdlc.SkillsFS, "skills/agent-dispatch-burndown.md"),
					marker: "## Pre-dispatch premise check",
				},
				{
					name:   "plugins/weft-sdlc/skills/coordinator-task-discipline.md",
					body:   readEmbedded(t, weftsdlc.SkillsFS, "skills/coordinator-task-discipline.md"),
					marker: "## Pre-dispatch premise check",
				},
			},
		},
	}

	for _, r := range rules {
		t.Run(r.name, func(t *testing.T) {
			// A rule table that lost its other files would pass vacuously.
			if len(r.artifacts) < 2 {
				t.Fatalf("%s lists %d artifact(s); a rule stated in one file is not a consistency rule",
					r.name, len(r.artifacts))
			}
			for _, a := range r.artifacts {
				body := collapseWhitespace(a.body)
				if body == "" {
					t.Errorf("%s: %s is empty; a missing file body must not read as a satisfied rule", r.name, a.name)
					continue
				}
				for _, term := range r.terms {
					if !containsAnySpelling(body, term) {
						t.Errorf("%s: %s does not state the required term %s", r.name, a.name, formatSpellings(term))
					}
				}
				if a.marker != "" && !strings.Contains(body, strings.ToLower(a.marker)) {
					t.Errorf("%s: %s is missing its required marker %q", r.name, a.name, a.marker)
				}
			}
		})
	}
}

// canonicalSectionTerms converts the canonical section list into single-spelling
// equivalence classes. Kept as a helper so the R1 terms can be built from the
// runtime list without changing the rule table's shape.
func canonicalSectionTerms(sections []string) [][]string {
	terms := make([][]string, 0, len(sections))
	for _, s := range sections {
		terms = append(terms, []string{s})
	}
	return terms
}

// collapseWhitespace lower-cases text and collapses every run of whitespace to a
// single space, so a required phrase matches regardless of where a hard wrap
// landed.
func collapseWhitespace(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return strings.Join(strings.Fields(strings.ToLower(text)), " ")
}

// containsAnySpelling reports whether the normalized body contains any of the
// accepted spellings for a term.
func containsAnySpelling(body string, spellings []string) bool {
	for _, s := range spellings {
		if strings.Contains(body, strings.ToLower(s)) {
			return true
		}
	}
	return false
}

// formatSpellings renders a term's accepted spellings for an error message.
func formatSpellings(spellings []string) string {
	quoted := make([]string, 0, len(spellings))
	for _, s := range spellings {
		quoted = append(quoted, strconv.Quote(s))
	}
	return "{" + strings.Join(quoted, ", ") + "}"
}
