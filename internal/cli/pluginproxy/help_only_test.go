package pluginproxy

import (
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

func TestHelpOnlyCommand(t *testing.T) {
	tool := app.ActiveBundleTool{Name: "widgets", Schema: map[string]any{
		"type": "object", "properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []any{"list", "create"}},
		},
	}}
	for _, build := range []func(app.ActiveBundleTool) *cobra.Command{buildToolCommand, buildToolParentCommand} {
		parent := build(tool)
		if !parent.Runnable() || !IsHelpOnlyCommand(parent) {
			t.Fatal("runnable usage parent must be marked help-only")
		}
		for _, action := range parent.Commands() {
			if IsHelpOnlyCommand(action) {
				t.Fatalf("action %q must retain application boot", action.Name())
			}
		}
		bare := build(app.ActiveBundleTool{Name: "bare", Schema: map[string]any{"type": "object"}})
		if IsHelpOnlyCommand(bare) {
			t.Fatal("bare tool dispatch must retain application boot")
		}
	}
	if IsHelpOnlyCommand(&cobra.Command{Use: "host", Run: func(*cobra.Command, []string) {}}) {
		t.Fatal("host handler must retain application boot")
	}
}
