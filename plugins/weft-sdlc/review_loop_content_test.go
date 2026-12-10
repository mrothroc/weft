package weftsdlc

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"gopkg.in/yaml.v3"
)

const (
	codeReviewSkill = "skills/code-review-burndown.md"
	planReviewSkill = "skills/plan-review-burndown.md"
)

func isReviewLoopSkill(path string) bool {
	return path == codeReviewSkill || path == planReviewSkill
}

// TestReviewLoopContent guards literal wording in the shipped manifest and
// skills. Phrase matching covers case and hard wraps. The review-only phrase
// is scoped by skill path so objective test and deploy loops can still use it.
func TestReviewLoopContent(t *testing.T) {
	for _, violation := range reviewLoopViolations(t, PluginFS) {
		t.Error(violation)
	}
}

func reviewLoopViolations(t *testing.T, bundle fs.FS) []string {
	t.Helper()
	var violations []string
	check := func(location string, body []byte, phrases ...string) {
		collapsed := collapseForPhraseMatch(string(body))
		for _, phrase := range phrases {
			if forbiddenPhraseAppears(collapsed, phrase) {
				violations = append(violations, fmt.Sprintf("%s contains forbidden phrase %q", location, phrase))
			}
		}
	}
	read := func(path string) []byte {
		body, err := fs.ReadFile(bundle, path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return body
	}

	globalPhrases := []string{"until findings are clean", "until nothing valid", "even suggestions"}
	manifest := read("plugin.yaml")
	check("plugin.yaml", manifest, globalPhrases...)

	var index struct {
		Bundle struct {
			Skills []yaml.Node
		}
	}
	if err := yaml.Unmarshal(manifest, &index); err != nil {
		t.Fatalf("parse plugin.yaml: %v", err)
	}
	for _, entry := range index.Bundle.Skills {
		var skill struct{ Path string }
		if err := entry.Decode(&skill); err != nil {
			t.Fatalf("decode plugin.yaml skill entry: %v", err)
		}
		if !isReviewLoopSkill(skill.Path) {
			continue
		}
		body, err := yaml.Marshal(&entry)
		if err != nil {
			t.Fatalf("read plugin.yaml entry for %s: %v", skill.Path, err)
		}
		check("plugin.yaml ("+skill.Path+")", body, "iterate until")
	}

	skills, err := fs.Glob(bundle, "skills/*.md")
	if err != nil {
		t.Fatalf("list skills: %v", err)
	}
	for _, path := range skills {
		body := read(path)
		check(path, body, globalPhrases...)
		if isReviewLoopSkill(path) {
			check(path, body, "iterate until")
		}
	}
	return violations
}

func TestReviewLoopContent_ForbiddenPhrasesStillDiscriminate(t *testing.T) {
	const verificationSkill = "skills/test-verification-burndown.md"
	for _, tc := range []struct {
		phrase     string
		reviewOnly bool
	}{
		{phrase: "iterate until", reviewOnly: true},
		{phrase: "until findings are clean"},
		{phrase: "until nothing valid"},
		{phrase: "even suggestions"},
	} {
		for _, path := range []string{codeReviewSkill, planReviewSkill, verificationSkill} {
			t.Run(tc.phrase+"/"+path, func(t *testing.T) {
				planted := strings.ToUpper(tc.phrase)
				// Use an unrelated ID and a folded title before the path.
				manifest := fmt.Sprintf("bundle:\n  skills:\n    - id: specimen\n      title: >-\n        %s\n      path: %s\n",
					strings.Replace(planted, " ", "\n        ", 1), path)
				bundle := fstest.MapFS{
					"plugin.yaml": {Data: []byte(manifest)},
					path:          {Data: []byte(strings.Replace(planted, " ", "\n", 1))},
				}

				var want []string
				switch {
				case !tc.reviewOnly:
					want = append(want, fmt.Sprintf("plugin.yaml contains forbidden phrase %q", tc.phrase))
				case path != verificationSkill:
					want = append(want, fmt.Sprintf("plugin.yaml (%s) contains forbidden phrase %q", path, tc.phrase))
				}
				if !tc.reviewOnly || path != verificationSkill {
					want = append(want, fmt.Sprintf("%s contains forbidden phrase %q", path, tc.phrase))
				}
				if got := reviewLoopViolations(t, bundle); !slices.Equal(got, want) {
					t.Errorf("violations = %q, want %q", got, want)
				}
			})
		}
	}
}
