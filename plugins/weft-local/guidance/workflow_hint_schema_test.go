package guidance_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// shippedWorkflowGlobs are the workflow YAML files weft ships, relative to the
// repository root: the bundled plugin's workflows, the sdlc-contract sources,
// their staged copies, and the embedded tier-4 fallbacks.
var shippedWorkflowGlobs = []string{
	"plugins/weft-local/workflows/*.yaml",
	"sdlc-contract/workflows/*.yaml",
	"internal/plugin/bundled/staged/weft-local/workflows/*.yaml",
	"core/process/embedded/default.yaml",
	"internal/process/embedded/default.yaml",
}

// Workflow hints are copied by agents as commands, so every command-shaped
// hint must carry the parameters its advertised tool schema requires: the same
// check TestGuidanceCommandsIncludeRequiredParameters applies to guidance.
func TestShippedWorkflowHintsIncludeRequiredParameters(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, pattern := range shippedWorkflowGlobs {
		matches, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) == 0 {
			t.Fatalf("no shipped workflow YAML matches %s", pattern)
		}
		files = append(files, matches...)
	}
	for _, path := range files {
		rel, _ := filepath.Rel(root, path)
		t.Run(rel, func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var document yaml.Node
			if err := yaml.Unmarshal(data, &document); err != nil {
				t.Fatalf("parse %s: %v", rel, err)
			}
			commands := 0
			walkScalars(&document, func(text string) {
				text = strings.Join(strings.Fields(text), " ")
				commands += len(mcpTemplate.FindAllString(text, -1)) + len(cliTemplate.FindAllString(text, -1))
				checkCommandText(t, text, false)
			})
			if strings.Contains(string(data), "action=") && commands == 0 {
				t.Fatalf("%s contains action= text but no command-shaped hint was checked", rel)
			}
		})
	}
}

func walkScalars(node *yaml.Node, visit func(string)) {
	if node.Kind == yaml.ScalarNode {
		visit(node.Value)
		return
	}
	for _, child := range node.Content {
		walkScalars(child, visit)
	}
}
