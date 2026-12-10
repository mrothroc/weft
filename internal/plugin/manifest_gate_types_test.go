package plugin

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestManifestGateTypes_FromGatesHandlesGateTypes(t *testing.T) {
	yaml := `
name: gate-plugin
version: 1.0.0
transport: stdio
binary: gate-plugin
components:
  gates:
    enabled: true
    handles_gate_types:
      - code-review
      - design-review
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if got, want := m.GateTypes(), []string{"code-review", "design-review"}; !equalStrSlice(got, want) {
		t.Fatalf("GateTypes() = %#v, want %#v", got, want)
	}
}

func TestManifestGateTypes_FromReviewHandlesGateTypes(t *testing.T) {
	yaml := `
name: cloud-plugin
version: 1.0.0
transport: stdio
binary: cloud-plugin
components:
  review:
    enabled: true
    handles_gate_types:
      - code-review
      - plan-review
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if got, want := m.GateTypes(), []string{"code-review", "plan-review"}; !equalStrSlice(got, want) {
		t.Fatalf("GateTypes() = %#v, want %#v", got, want)
	}
}

func TestManifestGateTypes_HandlesGateTypesWinsOverLegacyConfig(t *testing.T) {
	yaml := `
name: mixed-plugin
version: 1.0.0
transport: stdio
binary: mixed-plugin
components:
  gates:
    enabled: true
    config:
      types:
        - legacy-only
  review:
    enabled: true
    handles_gate_types:
      - code-review
`
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if got, want := m.GateTypes(), []string{"code-review"}; !equalStrSlice(got, want) {
		t.Fatalf("GateTypes() = %#v, want %#v", got, want)
	}
	if logs.Len() != 0 {
		t.Fatalf("GateTypes() logged legacy deprecation despite typed field winning: %s", logs.String())
	}
}

func TestManifestGateTypes_LegacyConfigFallbackLogsDeprecation(t *testing.T) {
	for _, tt := range []struct {
		name     string
		manifest string
		field    string
	}{
		{
			name: "gates",
			manifest: `
name: legacy-gates
version: 1.0.0
transport: stdio
binary: legacy-gates
components:
  gates:
    enabled: true
    config:
      types:
        - code-review
        - design-review
`,
			field: "components.gates.config.types",
		},
		{
			name: "review",
			manifest: `
name: legacy-review
version: 1.0.0
transport: stdio
binary: legacy-review
components:
  review:
    enabled: true
    config:
      types:
        - code-review
        - plan-review
`,
			field: "components.review.config.types",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			previousLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
			t.Cleanup(func() { slog.SetDefault(previousLogger) })

			m, err := ParseManifest([]byte(tt.manifest))
			if err != nil {
				t.Fatalf("ParseManifest: %v", err)
			}
			got := m.GateTypes()
			if len(got) != 2 || got[0] != "code-review" {
				t.Fatalf("GateTypes() = %#v, want legacy types", got)
			}
			logText := logs.String()
			for _, want := range []string{
				`"deprecated_field":"` + tt.field + `"`,
				`"plugin_name":"legacy-`,
			} {
				if !strings.Contains(logText, want) {
					t.Fatalf("log %q missing %q", logText, want)
				}
			}
		})
	}
}

func TestManifestGateTypes_MultipleComponentsDeduplicate(t *testing.T) {
	yaml := `
name: multi-plugin
version: 1.0.0
transport: stdio
binary: multi-plugin
components:
  gates:
    enabled: true
    handles_gate_types:
      - code-review
      - design-review
  review:
    enabled: true
    handles_gate_types:
      - code-review
      - plan-review
  resources:
    enabled: true
    handles_gate_types:
      - evidence-review
      - plan-review
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if got, want := m.GateTypes(), []string{"code-review", "design-review", "plan-review", "evidence-review"}; !equalStrSlice(got, want) {
		t.Fatalf("GateTypes() = %#v, want %#v", got, want)
	}
}

func TestDeclaredReviewGateTypes_NormalizesDeclarations(t *testing.T) {
	for _, tc := range []struct {
		name      string
		component *Component
		want      []string
		field     string
	}{
		{"duplicates only", &Component{HandlesGateTypes: []string{"x", "x"}}, []string{"x"}, "handles_gate_types"},
		{"blanks only", &Component{HandlesGateTypes: []string{"", ""}}, nil, "handles_gate_types"},
		{"duplicates and blanks", &Component{HandlesGateTypes: []string{"x", "x", "", "y", ""}}, []string{"x", "y"}, "handles_gate_types"},
		{"legacy strings", &Component{Config: map[string]any{"types": []string{"x", "", "x", "y"}}}, []string{"x", "y"}, "config.types (legacy fallback)"},
		{"legacy interface slice", &Component{Config: map[string]any{"types": []any{"x", "", "x", "y"}}}, []string{"x", "y"}, "config.types (legacy fallback)"},
		{"nil component", nil, nil, "handles_gate_types"},
		{"typed blanks do not fall back", &Component{HandlesGateTypes: []string{""}, Config: map[string]any{"types": []string{"x"}}}, nil, "handles_gate_types"},
		{"preserve spelling and order", &Component{HandlesGateTypes: []string{"y", "x-y", "x_y", " x "}}, []string{"y", "x-y", "x_y", " x "}, "handles_gate_types"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, field := declaredReviewGateTypes(tc.component)
			if !equalStrSlice(got, tc.want) || field != tc.field {
				t.Fatalf("declaredReviewGateTypes = (%q, %q), want (%q, %q)", got, field, tc.want, tc.field)
			}
		})
	}
}
