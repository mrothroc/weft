package pluginserver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"wefthq.dev/weft/core/process"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
)

// The checker is the authority: no independent nested-key expectation table.
func promptStructuralIssues(prompt string) []string {
	var issues []string
	gate := designgate.NewStructuralGate()
	doc := map[string]interface{}{}
	for _, name := range designgate.RequiredSections {
		doc[name] = "Meaningful section content."
	}
	findings, err := gate.Check(context.Background(), designgate.DesignInput{Document: doc})
	if err != nil {
		return []string{err.Error()}
	}
	missing := regexp.MustCompile(`^(\w+) is missing (\w+) or it is empty$`)
	for _, finding := range findings {
		m := missing.FindStringSubmatch(finding.Message)
		if len(m) != 3 {
			issues = append(issues, "unrecognized structural requirement: "+finding.Message)
			continue
		}
		if !strings.Contains(prompt, "<"+m[2]+">") || !strings.Contains(prompt, "</"+m[2]+">") {
			issues = append(issues, "missing required nested element: "+m[1]+"."+m[2])
		}
	}
	blocks := regexp.MustCompile("(?s)```artifact:([a-z_]+)\n(.*?)\n```").FindAllStringSubmatch(prompt, -1)
	examples := map[string]interface{}{}
	for _, block := range blocks {
		if _, exists := examples[block[1]]; exists {
			issues = append(issues, "duplicate example: "+block[1])
		}
		examples[block[1]] = block[2]
	}
	failures, err := gate.Check(context.Background(), designgate.DesignInput{Document: examples})
	if err != nil {
		issues = append(issues, err.Error())
	}
	for _, finding := range failures {
		issues = append(issues, finding.Message)
	}
	if len(examples) != len(designgate.RequiredSections) {
		issues = append(issues, "example set differs from canonical required sections")
	}
	return issues
}

func assertPromptStructuralExamples(t *testing.T, prompt string) {
	t.Helper()
	for _, issue := range promptStructuralIssues(prompt) {
		t.Error(issue)
	}
}

func TestDesignPromptStructuralContract(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, path := range []string{
		filepath.Join("..", "..", "..", "sdlc-contract", "workflows", "software-engineering.yaml"),
		filepath.Join("..", "..", "..", "internal", "plugin", "bundled", "staged", "weft-local", "workflows", "software-engineering.yaml"),
	} {
		t.Run(path, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			def, err := process.ParseProcessYAML(raw)
			if err != nil {
				t.Fatal(err)
			}
			stage := def.States["needs_design"]
			t.Run("legacy", func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
				assertPromptStructuralExamples(t, stage.PromptTemplate)
			})
			if stage.PromptSections == nil {
				t.Fatal("missing prompt sections")
			}
			var sections strings.Builder
			for _, section := range stage.PromptSections.Sections {
				fmt.Fprintln(&sections, section.Text)
			}
			t.Run("sections", func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
				assertPromptStructuralExamples(t, sections.String())
			})
		})
	}
}

func TestDesignPromptStructuralNegativeControls(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "sdlc-contract", "workflows", "software-engineering.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	def, err := process.ParseProcessYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	prompt := def.States["needs_design"].PromptTemplate
	if issues := promptStructuralIssues(prompt); len(issues) > 0 {
		t.Fatalf("control prompt invalid: %v", issues)
	}
	for _, section := range designgate.RequiredSections {
		t.Run(section, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			block := regexp.MustCompile("(?s)```artifact:" + regexp.QuoteMeta(section) + "\n.*?\n```")
			if len(promptStructuralIssues(block.ReplaceAllString(prompt, ""))) == 0 {
				t.Fatal("removed required section passed conformance")
			}
		})
	}
	// Discover every nested tag in the checker-accepted examples, then empty it.
	// The positive check above already proves live requirements are represented.
	nested := regexp.MustCompile(`<([a-z_]+)>[^<]+</[a-z_]+>`).FindAllStringSubmatch(prompt, -1)
	if len(nested) == 0 {
		t.Fatal("no nested controls discovered")
	}
	for _, match := range nested {
		key := match[1]
		t.Run("empty-"+key, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			changed := strings.ReplaceAll(prompt, match[0], "<"+key+"></"+key+">")
			if len(promptStructuralIssues(changed)) == 0 {
				t.Fatal("empty nested required element passed conformance")
			}
		})
	}
}
