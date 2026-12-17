package docs

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestInvocationRendering(t *testing.T) {
	source := `Use ` + "`" + `{{invoke "tasks" "create" "project_id" "\"<id>\"" "name" "\"X\"" "needs_design" "true"}}` + "`" + `.`
	for _, tc := range []struct {
		surface Surface
		want    string
	}{
		{MCP, `Use ` + "`" + `tasks action=create project_id="<id>" name="X" needs_design=true` + "`" + `.`},
		{CLI, `Use ` + "`" + `weft tasks create --project-id '<id>' --name X --needs-design=true` + "`" + `.`},
	} {
		got, err := Render("probe", source, tc.surface)
		if err != nil || got != tc.want {
			t.Fatalf("%s: got %q err=%v want %q", tc.surface, got, err, tc.want)
		}
	}
	if _, err := Render("broken-topic", `{{invoke "tasks" "create" "bad key" "X"}}`, CLI); err == nil || !strings.Contains(err.Error(), "broken-topic") {
		t.Fatalf("missing topic error: %v", err)
	}
}

// TestRenderStripsSourceOnlyRegions pins the source-only mechanism: text between
// <!-- weft:source-only --> and <!-- /weft:source-only --> stays in the source
// file for a reader of the repository but never reaches the served body on any
// surface. Markers are whole lines and neither marker is served.
func TestRenderStripsSourceOnlyRegions(t *testing.T) {
	source := "# Title\n\n" +
		"<!-- weft:source-only -->\n" +
		"> Reading the repository source? Run `weft docs get` instead.\n" +
		"<!-- /weft:source-only -->\n" +
		"\nServed prose.\n"
	for _, surface := range []Surface{CLI, MCP} {
		got, err := Render("probe", source, surface)
		if err != nil {
			t.Fatalf("%s: %v", surface, err)
		}
		if strings.Contains(got, "Reading the repository source") {
			t.Errorf("%s: served body leaks source-only prose: %q", surface, got)
		}
		if strings.Contains(got, "weft:source-only") {
			t.Errorf("%s: served body leaks source-only markers: %q", surface, got)
		}
		if !strings.Contains(got, "# Title") || !strings.Contains(got, "Served prose.") {
			t.Errorf("%s: stripping removed served prose: %q", surface, got)
		}
	}
	// A source-only region may hold markup that would otherwise fail to parse;
	// stripping happens before template parsing, so this must render.
	source = "<!-- weft:source-only -->\n{{invoke \"broken\"}}\n<!-- /weft:source-only -->\nkept\n"
	got, err := Render("probe", source, CLI)
	if err != nil {
		t.Fatalf("source-only markup must not fail template parsing: %v", err)
	}
	if got != "kept\n" {
		t.Fatalf("got %q, want %q", got, "kept\n")
	}
}

// This is the build/test drift gate, including the bytes actually embedded in
// the distribution, not just the canonical plugin source.
func TestShippedTopicsRenderBothSurfaces(t *testing.T) {
	for _, glob := range []string{"../../../sdlc-contract/docs/*.md", "../../../plugins/weft-local/docs/*.md", "*.md", "../../plugin/bundled/staged/weft-local/docs/*.md"} {
		paths, err := filepath.Glob(glob)
		if err != nil || len(paths) == 0 {
			t.Fatalf("inventory %s: %v", glob, err)
		}
		for _, path := range paths {
			t.Run(path, func(t *testing.T) {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if regexp.MustCompile(`\b[a-z][a-z0-9_-]*\s+action\s*=\s*[a-z][a-z0-9_-]*`).Match(data) {
					t.Fatalf("%s: unmarked MCP invocation", path)
				}
				for _, surface := range []Surface{MCP, CLI} {
					got, err := Render(path, string(data), surface)
					if err != nil {
						t.Fatal(err)
					}
					if strings.Contains(got, "{{invoke") {
						t.Fatalf("%s: unrendered markup", surface)
					}
					assertShippedTopicGuidance(t, filepath.Base(path), got)
				}
			})
		}
	}

	for _, dir := range []string{"../../../plugins/weft-local/docs", "../../plugin/bundled/staged/weft-local/docs"} {
		t.Run(dir+"/local-guidance", func(t *testing.T) {
			for _, name := range []string{"design-attestation.md", "managed-completion-evidence.md"} {
				body, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Error(err)
					continue
				}
				for _, surface := range []Surface{CLI, MCP} {
					rendered, err := Render(name, string(body), surface)
					if err != nil {
						t.Fatal(err)
					}
					assertLocalTopicGuidance(t, name, rendered, surface)
				}
			}
		})
	}
}

var sharedAttestationInstruction = regexp.MustCompile(`\bdesigns\s+(?:action\s*=\s*)?attest\b|/attest\b|\bstructural_review_id\b|\bre-attest\b`)
var sharedNoChangeContract = regexp.MustCompile(`</?weft-no-change>|\bno_change\b|a structured no-change declaration|no-change declaration in the current attempt's completed stdout|valid executor-declared no-change evidence`)
var unconditionalPushInstruction = regexp.MustCompile(`(?i)\b(?:commit and push your work|verify changes are committed and pushed|all commits must be on the remote)\b`)

func assertShippedTopicGuidance(t *testing.T, name, body string) {
	t.Helper()
	flat := strings.Join(strings.Fields(body), " ")
	switch name {
	case "design-documents.md", "agent-onboarding.md", "agent-supervision.md":
		if match := sharedAttestationInstruction.FindString(flat); match != "" {
			t.Errorf("shared design guidance includes local instruction %q", match)
		}
		requireGuidance(t, flat, "active review provider", "weft-local:design-attestation")
	case "gate-authoring.md", "platform-overview.md":
		if match := sharedNoChangeContract.FindString(flat); match != "" {
			t.Errorf("shared completion guidance includes local contract %q", match)
		}
		requireGuidance(t, flat, "selected gates", "weft-local:managed-completion-evidence")
	}
	if name == "agent-supervision.md" {
		if match := unconditionalPushInstruction.FindString(flat); match != "" {
			t.Errorf("shared supervision includes unconditional push instruction %q", match)
		}
		requireGuidance(t, flat, "authorized manual release handoff", "managed run", "retained result")
	}
}

func assertLocalTopicGuidance(t *testing.T, name, body string, surface Surface) {
	t.Helper()
	switch name {
	case "design-attestation.md":
		if surface == CLI {
			requireGuidance(t, body, `weft designs attest --task-id '<task_id>' --structural-review-id '<review_id>' --reviewer-id '<independent_reviewer_id>' --reviewer-kind '<agent|human>' --verdict '<APPROVED|NEEDS_REVISION>'`)
		} else {
			requireGuidance(t, body, `designs action=attest task_id="<task_id>" structural_review_id="<review_id>" reviewer_id="<independent_reviewer_id>" reviewer_kind="<agent|human>" verdict="<APPROVED|NEEDS_REVISION>"`)
		}
		requireGuidance(t, strings.Join(strings.Fields(body), " "), "status_transition", "structural_precondition_required",
			"design_revision_mismatch", "attestation_source_state", "reviewer_not_design_author",
			"reviewer_not_task_claimant", "approved_revision_immutable", "nonempty findings",
			"not the design's author and not the task's current claimant", "reviewer of record",
			"does not create independence", "cannot authenticate", "ready_for_implementation", "needs_design")
	case "managed-completion-evidence.md":
		requireGuidance(t, body, `
<weft-no-change>
{"version":1,"reason":"The requested behavior is already correct.","checks":[{"name":"Inspect the relevant implementation","result":"The existing behavior satisfies the requested condition."}]}
</weft-no-change>
`, `{"no_change": <payload>}`, "16384 bytes", "65536 bytes", "malformed supplied evidence beside an unchanged tree still refuses")
	}
}

func TestPlatformGateAuthoringSkillUsesProviderEvidenceGuidance(t *testing.T) {
	raw, err := os.ReadFile("../../../plugins/weft-platform/skills/gate-authoring.md")
	if err != nil {
		t.Fatal(err)
	}
	assertShippedTopicGuidance(t, "gate-authoring.md", string(raw))
}

func requireGuidance(t *testing.T, body string, phrases ...string) {
	t.Helper()
	for _, phrase := range phrases {
		if !strings.Contains(body, phrase) {
			t.Errorf("guidance missing %q", phrase)
		}
	}
}
