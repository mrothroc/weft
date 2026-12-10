package guidance_test

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp"
	guide "wefthq.dev/weft/plugins/weft-local/guidance"
	"wefthq.dev/weft/plugins/weft-local/schemas"
)

// codeReviewSchemaKeys returns the property names the `code` tool declares for
// its review action. The guidance pins derive the allowed parameter set from the
// schema instead of restating the command string, so a guidance command that
// invents a parameter the tool does not accept fails here.
func codeReviewSchemaKeys(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := schemas.Read("code")
	if err != nil {
		t.Fatalf("read code schema: %v", err)
	}
	var doc struct {
		OneOf []struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"oneOf"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse code schema: %v", err)
	}
	for _, branch := range doc.OneOf {
		rawAction, ok := branch.Properties["action"]
		if !ok {
			continue
		}
		var action struct {
			Const string `json:"const"`
		}
		if err := json.Unmarshal(rawAction, &action); err != nil {
			continue
		}
		if action.Const == "review" {
			keys := make(map[string]bool, len(branch.Properties))
			for name := range branch.Properties {
				keys[name] = true
			}
			return keys
		}
	}
	t.Fatal("code schema declares no review action branch")
	return nil
}

// codeReviewStep returns the single step whose command invokes the code tool's
// review action, failing when there is none or there is more than one.
func codeReviewStep(t *testing.T, actions []mcp.ActionStep) mcp.ActionStep {
	t.Helper()
	var found []mcp.ActionStep
	for _, a := range actions {
		if strings.HasPrefix(a.Command, "code action=review") {
			found = append(found, a)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one code action=review step, got %d: %#v", len(found), actions)
	}
	return found[0]
}

// commandTokens splits a guidance command into the tool name and the set of
// parameter names it passes. Values may contain spaces, so only the leading
// "key=" of each token is read.
func commandTokens(cmd string) (string, map[string]bool) {
	fields := strings.Fields(cmd)
	params := map[string]bool{}
	if len(fields) == 0 {
		return "", params
	}
	for _, f := range fields[1:] {
		if key, _, ok := strings.Cut(f, "="); ok {
			params[key] = true
		}
	}
	return fields[0], params
}

// TestReleaseReviewGuidancePinsCodeReviewShape pins both code-review hints
// against the `code` tool's schema. The post-completion hint must name the
// release-scoped review (project_id + release_id) the deploy gate reads, not
// `releases action=review` (which is plan review). Every parameter the hints
// pass must exist on the schema, so the strings cannot drift into a shape the
// tool would refuse.
func TestReleaseReviewGuidancePinsCodeReviewShape(t *testing.T) {
	schemaKeys := codeReviewSchemaKeys(t)
	cases := []struct {
		name       string
		actions    []mcp.ActionStep
		wantScoped bool
		wantKeys   []string
	}{
		{
			name:       "post-completion hint is release-scoped",
			actions:    guide.ReleaseReadyForReviewGuidance("rel-42", "Rel 42").RequiredActions,
			wantScoped: true,
			wantKeys:   []string{"project_id", "release_id", "root", "code_files", "guidance"},
		},
		{
			name:       "deployed diagnostic keeps code shape",
			actions:    guide.ReleaseStatusGuidance("rel-42", "Rel 42", "deployed").RequiredActions,
			wantScoped: false,
			wantKeys:   []string{"code_files", "guidance"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, a := range tc.actions {
				if strings.HasPrefix(a.Command, "releases action=review") {
					t.Errorf("code-review guidance routes to plan review: %q", a.Command)
				}
			}
			step := codeReviewStep(t, tc.actions)
			tool, params := commandTokens(step.Command)
			if tool != "code" {
				t.Fatalf("tool = %q, want code (%q)", tool, step.Command)
			}
			if !params["action"] {
				t.Fatalf("command %q does not pass action=review", step.Command)
			}
			for _, key := range tc.wantKeys {
				if !params[key] {
					t.Errorf("command %q missing %s", step.Command, key)
				}
			}
			for key := range params {
				if !schemaKeys[key] {
					t.Errorf("command %q passes %q, absent from the code review schema", step.Command, key)
				}
			}
			if !tc.wantScoped && (params["project_id"] || params["release_id"]) {
				t.Errorf("deployed diagnostic must stay unscoped, got %q", step.Command)
			}
		})
	}
}

// TestDeployedGuidanceDoesNotDenyScopedEvidence pins the claim #1387 made
// stale: local review does record release-scoped, commit-bound evidence the
// deploy gate reads, so the deployed guidance must not tell agents otherwise.
func TestDeployedGuidanceDoesNotDenyScopedEvidence(t *testing.T) {
	g := guide.ReleaseStatusGuidance("rel-42", "Rel 42", "deployed")
	text := g.Guidance
	for _, a := range g.RequiredActions {
		text += " " + a.Command + " " + a.Description
	}
	if strings.Contains(text, "does not record release-scoped evidence") {
		t.Errorf("deployed guidance still denies that local review records release-scoped evidence: %q", text)
	}
	if !strings.Contains(text, "release-scoped") {
		t.Errorf("deployed guidance no longer names the release-scoped evidence rule: %q", text)
	}
}
