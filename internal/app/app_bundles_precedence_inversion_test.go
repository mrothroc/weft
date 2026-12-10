package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

// providerShapeTransport returns a response whose JSON shape identifies the
// plugin behind the selected proxy. The regression must prove provenance from
// the served response, not from a result count.
type providerShapeTransport struct {
	result json.RawMessage
}

func (t providerShapeTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	return &plugin.Response{
		Type:      "response",
		Result:    t.result,
		RequestID: req.RequestID,
	}, nil
}

func (providerShapeTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (providerShapeTransport) Close() error { return nil }

func TestLoadOwnerGatedBundleTools_HigherRankSchemaRejectionRefusesLowerRankProvider(t *testing.T) {
	const (
		toolName              = "probe"
		higherRankPlugin      = "project-provider"
		lowerRankPlugin       = "bundled-provider"
		higherRankPluginPath  = "/project/.weft/plugins/project-provider"
		rejectedSchemaPath    = "schemas/probe.json"
		schemaRejectionReason = "schema unavailable"
	)

	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name: higherRankPlugin,
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"storage": {Enabled: true},
			}),
			Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
				Name:       toolName,
				SchemaPath: rejectedSchemaPath,
			}}},
		},
		Dir:    higherRankPluginPath,
		Source: plugin.SourceProject,
		ReadFile: func(string) ([]byte, error) {
			return nil, errors.New(schemaRejectionReason)
		},
	}, providerShapeTransport{result: json.RawMessage(`{"action":"project_probe"}`)})
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name: lowerRankPlugin,
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"gates": {Enabled: true},
			}),
			Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
				Name:   toolName,
				Schema: inlineSchema(),
			}}},
		},
		Source: plugin.SourceBundled,
	}, providerShapeTransport{result: json.RawMessage(`{"items":[]}`)})

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	var logBuf strings.Builder
	priorLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(priorLogger) })

	// First prove which fallback candidate survives schema loading. Final
	// selection must refuse this candidate rather than dispatch it.
	selected := SelectActiveBundleTools(pm)
	var selectedProbe *ActiveBundleTool
	for i := range selected {
		if selected[i].Name == toolName {
			selectedProbe = &selected[i]
			break
		}
	}
	if selectedProbe == nil {
		t.Fatalf("tool %q missing before diagnostic check; selected=%v", toolName, toolNamesFromActive(selected))
	}
	if selectedProbe.OwnerPlugin != lowerRankPlugin {
		t.Fatalf("tool %q is served by %q, want lower-rank plugin %q after %q rejected its schema", toolName, selectedProbe.OwnerPlugin, lowerRankPlugin, higherRankPlugin)
	}

	tools := loadOwnerGatedBundleTools(pm, nil)
	logged := logBuf.String()
	if !strings.Contains(logged, `"level":"ERROR"`) ||
		!strings.Contains(logged, "plugin tool precedence inversion") {
		t.Fatalf("expected default-visible ERROR for precedence inversion; tool %q is served by %q after rejection by %q; log:\n%s", toolName, lowerRankPlugin, higherRankPlugin, logged)
	}
	for _, required := range []string{
		`"tool":"probe"`,
		`"rejected_plugin":"project-provider"`,
		`"rejected_plugin_path":"/project/.weft/plugins/project-provider"`,
		`"rejected_rank":4`,
		`"schema_path":"schemas/probe.json"`,
		`"reason":"schema unavailable"`,
		`"serving_plugin":"bundled-provider"`,
		`"serving_rank":1`,
	} {
		if !strings.Contains(logged, required) {
			t.Errorf("precedence-inversion diagnostic missing %s; log:\n%s", required, logged)
		}
	}

	// Both app consumers must publish refusal, never a successful fallback.
	application := &App{pluginManager: pm}
	cliTools := application.ActiveBundleTools()
	if len(cliTools) != 1 || cliTools[0].Blocked == nil {
		t.Fatalf("CLI selection must carry precedence refusal: %v", cliTools)
	}
	for _, candidate := range tools {
		if candidate.Definition().Name != toolName {
			continue
		}
		result, err := candidate.Handle(context.Background(), gomcp.CallToolRequest{})
		if err != nil || !result.IsError || len(result.Content) != 1 {
			t.Fatalf("expected precedence inversion refusal: result=%#v err=%v", result, err)
		}
		content := result.Content[0].(gomcp.TextContent).Text
		for _, part := range []string{PrecedenceInversionCode, toolName, higherRankPlugin, lowerRankPlugin, "rank 4", "rank 1", rejectedSchemaPath, schemaRejectionReason, "Repair"} {
			if !strings.Contains(content, part) {
				t.Errorf("refusal missing %q: %s", part, content)
			}
		}
		return
	}
	t.Fatalf("refusal tool %q missing", toolName)
}

func TestLogBundleToolPrecedenceInversions_StrictHigherRankRejectionOnly(t *testing.T) {
	tests := []struct {
		name       string
		selected   []ActiveBundleTool
		rejections []bundleToolRejection
	}{
		{
			name:     "valid higher-rank declaration wins",
			selected: []ActiveBundleTool{makeActiveTool("probe", "project-provider", plugin.PluginSourceRank(plugin.SourceProject))},
		},
		{
			name:     "rejected lower-rank declaration does not outrank survivor",
			selected: []ActiveBundleTool{makeActiveTool("probe", "project-provider", plugin.PluginSourceRank(plugin.SourceProject))},
			rejections: []bundleToolRejection{{
				Name:       "probe",
				PluginName: "bundled-provider",
				SourceRank: plugin.PluginSourceRank(plugin.SourceBundled),
				Reason:     "schema unavailable",
			}},
		},
		{
			name:     "rejected declaration has no surviving provider",
			selected: []ActiveBundleTool{makeActiveTool("unrelated", "bundled-provider", plugin.PluginSourceRank(plugin.SourceBundled))},
			rejections: []bundleToolRejection{{
				Name:       "probe",
				PluginName: "project-provider",
				SourceRank: plugin.PluginSourceRank(plugin.SourceProject),
				Reason:     "schema unavailable",
			}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logBuf strings.Builder
			priorLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelError})))
			logBundleToolPrecedenceInversions(tt.selected, tt.rejections)
			slog.SetDefault(priorLogger)

			if logged := logBuf.String(); logged != "" {
				t.Fatalf("unexpected precedence-inversion diagnostic:\n%s", logged)
			}
		})
	}
}
