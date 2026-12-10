package weftsdlc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestObjectiveVerificationRulesArePinned pins the five rules the skill adds
// for the ways objective output certifies the wrong thing. The subtest for a
// rule fails when any of its phrases is removed, so the guard discriminates
// rather than confirming that the file is non-empty.
func TestObjectiveVerificationRulesArePinned(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/objective-verification.md")
	if err != nil {
		t.Fatalf("read embedded skill: %v", err)
	}
	// The skill is hard-wrapped; collapse whitespace so a phrase assertion does
	// not depend on where the wrap lands.
	flat := strings.Join(strings.Fields(strings.ToLower(string(body))), " ")

	// Each rule is pinned by its name AND by the requirement it imposes, so
	// hollowing a rule out to its heading still fails.
	rules := []struct {
		name    string
		phrases []string
	}{
		{name: "positive_control", phrases: []string{"positive control", "known to hit"}},
		{name: "named_test_actually_ran", phrases: []string{"no tests ran", "=== run <name>"}},
		{name: "expected_subject_and_denominator", phrases: []string{"expected subject and denominator", "how many items should be counted"}},
		{name: "no_mutation_interval", phrases: []string{"no-mutation interval", "commit sha", "start and end timestamps"}},
		{name: "preservation_delta", phrases: []string{"preservation delta", "before/after counts"}},
	}
	for _, rule := range rules {
		t.Run(rule.name, func(t *testing.T) {
			for _, phrase := range rule.phrases {
				if !strings.Contains(flat, phrase) {
					t.Errorf("objective-verification.md does not contain the required phrase %q for rule %q", phrase, rule.name)
				}
			}
		})
	}
}

// TestObjectiveVerificationNamesProofMethods proves the skill points
// maintainers at the proof-method documents by repository path, and that each
// path still exists in the weft source tree. The pointer is plain text, not a
// Markdown link: an installed skill lives outside the repository, where a
// relative link would not resolve.
func TestObjectiveVerificationNamesProofMethods(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/objective-verification.md")
	if err != nil {
		t.Fatalf("read embedded skill: %v", err)
	}
	text := string(body)
	if strings.Contains(text, "](../") || strings.Contains(text, "](docs/") {
		t.Fatal("objective-verification.md carries a relative Markdown link, which breaks once the skill is installed outside the repository")
	}

	for _, path := range []string{
		"docs/architecture/mutation-proof-method.md",
		"docs/architecture/reachability-proof-method.md",
	} {
		t.Run(filepath.Base(path), func(t *testing.T) {
			if !strings.Contains(text, path) {
				t.Fatalf("objective-verification.md does not name %s", path)
			}
			// This package directory is plugins/weft-sdlc; the repository root
			// is two levels up.
			info, err := os.Stat(filepath.Join("..", "..", path))
			if err != nil {
				t.Fatalf("%s no longer exists in the repository: %v", path, err)
			}
			if info.IsDir() {
				t.Fatalf("%s is a directory, not a document", path)
			}
		})
	}
}
