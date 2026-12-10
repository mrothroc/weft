package pluginproxy

import (
	"bytes"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/app"
)

const guidanceSyntaxNoticeFragment = "pattern_guidance commands use MCP tool syntax"

// TestPatternGuidanceCommandsAreLabelledAsMCPSyntax pins the CLI label for
// pattern guidance: its required_actions are written in MCP tool syntax
// ("tasks action=create project_id=..."), so a CLI user is told on stderr how
// that maps to a weft command. Stdout keeps the plugin's bytes.
func TestPatternGuidanceCommandsAreLabelledAsMCPSyntax(t *testing.T) {
	raw := []byte(`{"id":"p1","pattern_guidance":{"required_actions":[{"command":"tasks action=create project_id=p1","description":"Create a task"}],"guidance":"Project created."}}` + "\n")
	for _, view := range []pluginOutputView{outputPassthrough, outputJSON} {
		var stdout, stderr bytes.Buffer
		if err := emitPluginStreams(raw, nil, app.ActiveBundleTool{}, view, &stdout, &stderr); err != nil {
			t.Fatalf("view %d: emitPluginStreams: %v", view, err)
		}
		if stdout.String() != string(raw) {
			t.Errorf("view %d: stdout changed: %q", view, stdout.String())
		}
		notice := stderr.String()
		for _, want := range []string{guidanceSyntaxNoticeFragment, "weft tasks create --project-id", "--help"} {
			if !strings.Contains(notice, want) {
				t.Errorf("view %d: stderr missing %q: %q", view, want, notice)
			}
		}
	}
}

// TestPatternGuidanceNoticeOnlyWhenCommandsPresent keeps stderr quiet for
// payloads without guidance commands.
func TestPatternGuidanceNoticeOnlyWhenCommandsPresent(t *testing.T) {
	for name, raw := range map[string]string{
		"no guidance":       `{"id":"p1"}`,
		"no actions":        `{"id":"p1","pattern_guidance":{"guidance":"done","required_actions":[]}}`,
		"actions not array": `{"id":"p1","pattern_guidance":{"required_actions":null}}`,
		"array payload":     `[{"pattern_guidance":{"required_actions":[{"command":"tasks action=list"}]}}]`,
		"non-json":          `plain text`,
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if err := emitPluginStreams([]byte(raw), nil, app.ActiveBundleTool{}, outputPassthrough, &stdout, &stderr); err != nil {
				t.Fatalf("emitPluginStreams: %v", err)
			}
			if strings.Contains(stderr.String(), guidanceSyntaxNoticeFragment) {
				t.Errorf("unexpected notice: %q", stderr.String())
			}
		})
	}
}
