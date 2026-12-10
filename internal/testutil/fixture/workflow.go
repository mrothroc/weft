package fixture

import "wefthq.dev/weft/core/process"

func NewWorkflow() *process.ProcessDefinition {
	return &process.ProcessDefinition{
		Name:        PluginName,
		Version:     "0.1.0",
		Description: "Widget tracker flow",
		States: map[string]process.State{
			WidgetStatusPending: {
				Name: WidgetStatusPending,
			},
			WidgetStatusTracking: {
				Name:           WidgetStatusTracking,
				ExecutorAction: "track-widget",
			},
			WidgetStatusArchived: {
				Name:     WidgetStatusArchived,
				Terminal: true,
			},
		},
		Initial: WidgetStatusPending,
		Transitions: map[string][]string{
			WidgetStatusPending:  {WidgetStatusTracking},
			WidgetStatusTracking: {WidgetStatusArchived},
		},
		GateBindings: []process.GateBinding{
			{From: WidgetStatusPending, To: WidgetStatusTracking, Gate: "allow-widget-track", Auto: true},
			{From: WidgetStatusTracking, To: WidgetStatusArchived, Gate: "allow-widget-archive", Auto: true},
		},
		Gates: map[string]process.GateConfig{
			"allow-widget-track": {
				Deterministic: []string{"allow"},
			},
			"allow-widget-archive": {
				Deterministic: []string{"allow"},
			},
		},
	}
}
