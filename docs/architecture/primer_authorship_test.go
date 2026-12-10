package architecture_test

import (
	"embed"
	"strings"
	"testing"

	mcpdocs "wefthq.dev/weft/internal/mcp/docs"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	weftsdlc "wefthq.dev/weft/plugins/weft-sdlc"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

//go:embed verification-pipeline.md
var architectureDocs embed.FS

// TestPrimerAuthorshipRuleCoversSubdelegation exists because a correction to
// the primer/same-agent rule once reached only some of the artifacts that state
// it. Its job is to make any future partial correction fail: every copy must
// explain that delegating code writing to a subagent or executor also transfers
// responsibility for authoring and carrying the primer.
func TestPrimerAuthorshipRuleCoversSubdelegation(t *testing.T) {
	artifacts := []struct {
		name string
		body string
	}{
		{name: "sdlc-contract/docs/design-documents.md", body: readContractDoc(t, "design-documents")},
		{name: "sdlc-contract/docs/agent-supervision.md", body: readContractDoc(t, "agent-supervision")},
		{name: "sdlc-contract/docs/agent-onboarding.md", body: readContractDoc(t, "agent-onboarding")},
		{name: "internal/mcp/docs/agent-workflow-gates.md", body: readMCPDoc(t, "agent-workflow-gates")},
		{name: "plugins/weft-sdlc/skills/agent-dispatch-burndown.md", body: readEmbedded(t, weftsdlc.SkillsFS, "skills/agent-dispatch-burndown.md")},
		{name: "plugins/weft-local/skills/sdlc.md", body: readEmbedded(t, weftlocal.SkillsFS, "skills/sdlc.md")},
		{name: "docs/architecture/verification-pipeline.md", body: readEmbedded(t, architectureDocs, "verification-pipeline.md")},
	}

	for _, artifact := range artifacts {
		t.Run(artifact.name, func(t *testing.T) {
			if !hasSubdelegationRule(artifact.body) {
				t.Error("primer rule does not cover subdelegated code writing and transferred design authorship in one paragraph")
			}
		})
	}
}

// TestPrimerAuthorshipRuleMakesSanctionedExceptionDiscoverable exists because
// the authorship correction once reached one artifact without reaching its
// copies. Every operational section that states the rule must either carry the
// audited handoff inline or announce its trigger and route the reader exactly
// to the canonical instructions; a partial correction must fail this test.
func TestPrimerAuthorshipRuleMakesSanctionedExceptionDiscoverable(t *testing.T) {
	artifacts := []struct {
		name     string
		body     string
		sections []string
	}{
		{
			name:     "sdlc-contract/docs/design-documents.md",
			body:     readContractDoc(t, "design-documents"),
			sections: []string{"## Design Is Context Primer"},
		},
		{
			name:     "sdlc-contract/docs/agent-supervision.md",
			body:     readContractDoc(t, "agent-supervision"),
			sections: []string{"## Spawning Template"},
		},
		{
			name: "sdlc-contract/docs/agent-onboarding.md",
			body: readContractDoc(t, "agent-onboarding"),
			sections: []string{
				"## Step 4: Design",
				"## Step 5: Claim and Implement",
			},
		},
		{
			name: "internal/mcp/docs/agent-workflow-gates.md",
			body: readMCPDoc(t, "agent-workflow-gates"),
			sections: []string{
				"## Why the primer comes first",
				"## Operator guidance",
			},
		},
		{
			name:     "plugins/weft-sdlc/skills/agent-dispatch-burndown.md",
			body:     readEmbedded(t, weftsdlc.SkillsFS, "skills/agent-dispatch-burndown.md"),
			sections: []string{"## Dispatch Prompt Requirements"},
		},
		{
			name:     "plugins/weft-local/skills/sdlc.md",
			body:     readEmbedded(t, weftlocal.SkillsFS, "skills/sdlc.md"),
			sections: []string{"### Design Authorship"},
		},
		{
			name:     "docs/architecture/verification-pipeline.md",
			body:     readEmbedded(t, architectureDocs, "verification-pipeline.md"),
			sections: []string{"## Design as Context Primer"},
		},
	}

	for _, artifact := range artifacts {
		for _, heading := range artifact.sections {
			t.Run(artifact.name+"/"+heading, func(t *testing.T) {
				body, err := mcpdocs.Render(artifact.name, artifact.body, mcpdocs.CLI)
				if err != nil {
					t.Fatal(err)
				}
				section, ok := markdownSection(body, heading)
				if !ok {
					t.Fatalf("primer-rule section with heading prefix %q not found", heading)
				}
				if !hasSanctionedExceptionDiscovery(section) {
					t.Error("primer-rule section neither carries the audited handoff inline nor announces its trigger with the exact canonical locator")
				}
			})
		}
	}
}

// TestAgentWorkflowGatesDefinesCanonicalAuditedHandoff pins the load-bearing
// content behind every deferral. The canonical topic must keep both claim-time
// waiver fields paired and must not turn optional runtime refusal into a
// universal enforcement promise.
func TestAgentWorkflowGatesDefinesCanonicalAuditedHandoff(t *testing.T) {
	body := readMCPDoc(t, "agent-workflow-gates")
	section, ok := markdownSection(body, "### Genuine handoff: the sanctioned exception")
	if !ok {
		t.Fatal("canonical genuine-handoff section not found")
	}
	normalized := strings.Join(strings.Fields(strings.ToLower(section)), " ")

	// These anchors pin the two-field API, its atomic claim-time pairing, and
	// the distinction between default admission and opt-in refusal.
	required := []string{
		"design_cleared_by",
		"design_cleared_reason",
		"on the claim itself",
		"supply both",
		"half-filled pair is invalid",
		"default deployments",
		"admit the claim",
		"opt into authorship enforcement",
	}
	for _, anchor := range required {
		if !strings.Contains(normalized, anchor) {
			t.Errorf("canonical handoff section missing %q", anchor)
		}
	}

	for _, falsePromise := range []string{
		"all deployments refuse",
		"shipped defaults refuse",
		"always refuses",
	} {
		if strings.Contains(normalized, falsePromise) {
			t.Errorf("canonical handoff section contains universal enforcement promise %q", falsePromise)
		}
	}
}

func TestSanctionedExceptionDiscoveryModes(t *testing.T) {
	cases := []struct {
		name    string
		section string
		want    bool
	}{
		{
			name:    "inline audited waiver",
			section: "When a genuine handoff is needed because the author is unavailable, use an audited waiver with design_cleared_by and design_cleared_reason.",
			want:    true,
		},
		{
			name:    "exact deferral",
			section: `When the author is unavailable, a genuine handoff is the sanctioned exception. Follow weft docs get --topic agent-workflow-gates.`,
			want:    true,
		},
		{
			name:    "vague deferral",
			section: "When the author is unavailable, a genuine handoff is the sanctioned exception. See the docs.",
		},
		{
			name:    "inline half pair",
			section: "When a genuine handoff is needed because the author is unavailable, use an audited waiver with design_cleared_by.",
		},
		{
			name:    "mechanics without trigger",
			section: "Use an audited handoff waiver with design_cleared_by and design_cleared_reason.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasSanctionedExceptionDiscovery(tc.section); got != tc.want {
				t.Errorf("hasSanctionedExceptionDiscovery() = %v, want %v", got, tc.want)
			}
		})
	}
}

func hasSanctionedExceptionDiscovery(section string) bool {
	normalized := strings.Join(strings.Fields(strings.ToLower(section)), " ")

	// A genuine-handoff trigger is load-bearing: exception mechanics without
	// the condition that activates them do not make the exception actionable.
	if !strings.Contains(normalized, "handoff") ||
		!containsAny(normalized, "unavailable", "crashed", "timed out", "reassigned") {
		return false
	}

	// Inline mode keeps the audited waiver and both halves of its API in the
	// operational section. Deferral mode must announce a sanctioned exception
	// and use the exact stable topic locator; a generic see-also cannot pass.
	inline := strings.Contains(normalized, "audited waiver") &&
		strings.Contains(normalized, "design_cleared_by") &&
		strings.Contains(normalized, "design_cleared_reason")
	deferral := containsAny(normalized, "sanctioned exception", "exception exists") &&
		strings.Contains(normalized, `weft docs get --topic agent-workflow-gates`)
	return inline || deferral
}

func markdownSection(body, headingPrefix string) (string, bool) {
	lines := strings.Split(body, "\n")
	start := -1
	level := 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, headingPrefix) {
			start = i
			level = markdownHeadingLevel(trimmed)
			break
		}
	}
	if start < 0 || level == 0 {
		return "", false
	}

	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if nextLevel := markdownHeadingLevel(strings.TrimSpace(lines[i])); nextLevel > 0 && nextLevel <= level {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n"), true
}

func markdownHeadingLevel(line string) int {
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level >= len(line) || line[level] != ' ' {
		return 0
	}
	return level
}

func hasSubdelegationRule(body string) bool {
	for _, paragraph := range strings.Split(body, "\n\n") {
		normalized := strings.Join(strings.Fields(strings.ToLower(paragraph)), " ")

		// "delegat" puts a handoff in scope; both role names close the two
		// separate-context escape hatches that caused the original defect.
		if !strings.Contains(normalized, "delegat") ||
			!strings.Contains(normalized, "subagent") ||
			!strings.Contains(normalized, "executor") {
			continue
		}

		// These short alternatives tie the handoff to code authorship and
		// primer/design authorship without pinning any artifact's exact prose.
		if !containsAny(normalized, "write the code", "writes the code", "code writing", "code-writing") ||
			!containsAny(normalized, "write the design", "writes the design", "author the design", "author the primer", "authored the design") {
			continue
		}

		// A connective must positively assign the whole sequence to the
		// implementer; co-occurrence of the nouns alone is not the rule.
		if containsAny(normalized, "whoever writes the code", "same implementer must", "must also claim", "code-writing context must") {
			return true
		}
	}
	return false
}

func containsAny(text string, alternatives ...string) bool {
	for _, alternative := range alternatives {
		if strings.Contains(text, alternative) {
			return true
		}
	}
	return false
}

func readContractDoc(t *testing.T, name string) string {
	t.Helper()
	body, err := sdlccontract.ReadDoc(name)
	if err != nil {
		t.Fatalf("read embedded sdlc-contract doc %q: %v", name, err)
	}
	return string(body)
}

func readMCPDoc(t *testing.T, name string) string {
	t.Helper()
	body, ok := mcpdocs.Get(name, "")
	if !ok {
		t.Fatalf("read embedded MCP doc %q: not found", name)
	}
	return body
}

func readEmbedded(t *testing.T, fsys embed.FS, path string) string {
	t.Helper()
	body, err := fsys.ReadFile(path)
	if err != nil {
		t.Fatalf("read embedded artifact %q: %v", path, err)
	}
	if len(body) == 0 {
		t.Fatalf("embedded artifact %q is empty", path)
	}
	return string(body)
}
