package fixture

import "wefthq.dev/weft/internal/plugin"

const (
	PluginName = "widget-tracker"
	ToolName   = "widgets"
)

type Option func(*plugin.BundleTool)

func WidgetsSchema() map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action": map[string]any{
				"type": "string",
				"enum": []any{"create", "list", "get", "track", "archive"},
			},
			"id":     map[string]any{"type": "string", "description": "Widget id"},
			"name":   map[string]any{"type": "string", "description": "Widget name"},
			"color":  map[string]any{"type": "string", "description": "Widget color"},
			"status": map[string]any{"type": "string", "enum": []any{WidgetStatusPending, WidgetStatusTracking, WidgetStatusArchived}},
		},
	}
}

func Schema() map[string]any {
	return WidgetsSchema()
}

func BundleTool(opts ...Option) plugin.BundleTool {
	tool := plugin.BundleTool{
		Name:        ToolName,
		Description: "Widget tracker",
		Schema:      WidgetsSchema(),
		Component:   "tools",
		Timeout:     "1s",
	}
	for _, opt := range opts {
		opt(&tool)
	}
	return tool
}

func Bundle(opts ...Option) *plugin.Bundle {
	return &plugin.Bundle{Tools: []plugin.BundleTool{BundleTool(opts...)}}
}

func Manifest(opts ...Option) *plugin.Manifest {
	return &plugin.Manifest{
		Name:      PluginName,
		Version:   "0.1.0",
		Transport: "stdio",
		Binary:    PluginName,
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"patterns": &plugin.Component{Enabled: true},
		}),
		Bundle: Bundle(opts...),
	}
}

func NewDiscoveredPlugin(opts ...Option) plugin.DiscoveredPlugin {
	return plugin.DiscoveredPlugin{
		Manifest: Manifest(opts...),
		Source:   plugin.SourceUser,
	}
}
