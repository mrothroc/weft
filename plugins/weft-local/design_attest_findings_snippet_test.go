package weftlocal

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// findingsSnippetFromSkill extracts the fenced ```json block the design skill
// shows as the attest findings shape. It fails loudly when the block is missing
// or carries no JSON array, so removing the teaching breaks this test rather
// than silently skipping it.
func findingsSnippetFromSkill(t *testing.T) string {
	t.Helper()
	raw, err := SkillsFS.ReadFile("skills/sdlc.md")
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	const open = "```json\n"
	start := strings.Index(body, open)
	if start < 0 {
		t.Fatal("skills/sdlc.md carries no ```json findings snippet")
	}
	rest := body[start+len(open):]
	end := strings.Index(rest, "```")
	if end < 0 {
		t.Fatal("skills/sdlc.md opens a ```json findings snippet it never closes")
	}
	snippet := strings.TrimSpace(rest[:end])
	var check []map[string]any
	if err := json.Unmarshal([]byte(snippet), &check); err != nil || len(check) == 0 {
		t.Fatalf("skills/sdlc.md findings snippet is not a nonempty JSON array: %v in %s", err, snippet)
	}
	return snippet
}

// findingsItemSchema loads the attest findings item schema from the designs
// schema the plugin dispatches against, so the doc's field names are checked
// against the same contract the handler enforces.
func findingsItemSchema(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("schemas/designs.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		OneOf []struct {
			Properties struct {
				Action struct {
					Const string `json:"const"`
				} `json:"action"`
				Findings struct {
					Items map[string]any `json:"items"`
				} `json:"findings"`
			} `json:"properties"`
		} `json:"oneOf"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, branch := range doc.OneOf {
		if branch.Properties.Action.Const == "attest" {
			if branch.Properties.Findings.Items == nil {
				t.Fatal("attest branch declares no findings item schema")
			}
			return branch.Properties.Findings.Items
		}
	}
	t.Fatal("schemas/designs.json has no attest action branch")
	return nil
}

// TestDesignAttestFindingsSnippetIsValid drives the skill's findings snippet
// through the SAME decoding the attest handler uses, so a snippet that the
// handler would refuse cannot ship as documentation. It also asserts every field
// named in the snippet is a declared property of the findings item schema, which
// keeps the example from inventing fields the contract does not carry.
func TestDesignAttestFindingsSnippetIsValid(t *testing.T) {
	snippet := findingsSnippetFromSkill(t)

	decoded, err := decodeAttestationFindings([]byte(snippet))
	if err != nil {
		t.Fatalf("handler refuses the documented findings snippet: %v", err)
	}
	if len(decoded) == 0 {
		t.Fatal("documented findings snippet decodes to no findings")
	}

	schema := findingsItemSchema(t)
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("findings item schema has no properties: %#v", schema)
	}
	required, _ := schema["required"].([]any)
	requiresMessage := false
	for _, name := range required {
		if name == "message" {
			requiresMessage = true
		}
	}
	if !requiresMessage {
		t.Fatalf("findings item schema no longer requires message: %#v", required)
	}

	var items []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(snippet), &items); err != nil {
		t.Fatal(err)
	}
	for i, item := range items {
		if _, ok := item["message"]; !ok {
			t.Errorf("snippet finding %d omits the required message field", i)
		}
		for name := range item {
			if _, ok := properties[name]; !ok {
				t.Errorf("snippet finding %d uses %q, which is not a property of the findings item schema", i, name)
			}
		}
	}
}

// TestDesignAttestFindingsSnippetCoversServiceContract drives the snippet
// through the real attest handler for a NEEDS_REVISION attestation, the path
// where findings are mandatory, so the example is proven to satisfy the
// strictest branch rather than only the optional APPROVED one.
func TestDesignAttestFindingsSnippetCoversServiceContract(t *testing.T) {
	ctx := context.Background()
	snippet := findingsSnippetFromSkill(t)
	var findings []map[string]any
	if err := json.Unmarshal([]byte(snippet), &findings); err != nil {
		t.Fatal(err)
	}
	p, _, design, receipt := refusalFixture(t, ctx)
	command := map[string]any{
		"action":               "attest",
		"task_id":              design.TaskID,
		"structural_review_id": receipt,
		"reviewer_id":          "independent",
		"reviewer_kind":        "agent",
		"verdict":              "NEEDS_REVISION",
		"findings":             findings,
	}
	if _, err := p.HandleRequest(ctx, "designs", mustMarshal(t, command)); err != nil {
		t.Fatalf("service refuses the documented findings on NEEDS_REVISION: %v", err)
	}
}
