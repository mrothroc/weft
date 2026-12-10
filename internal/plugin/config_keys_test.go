package plugin

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/config"
)

// TestBundledPlugins_DoNotDeclareDesignEnforcement is a load-bearing guard:
// design.enforcement_enabled must NOT be a plugin-contributed config key. A
// prior operator-approved decision removed it as a "vestigial/lying" control
// and established that the needs_design gate stays ON by default, controlled by
// process definitions — not a config toggle. The generic config-key mechanism
// must not become a way to smuggle it back in: no discovered plugin (notably
// the real weft-local) may declare it.
func TestBundledPlugins_DoNotDeclareDesignEnforcement(t *testing.T) {
	discovered, err := DiscoverAllIncludingDisabled(t.TempDir())
	if err != nil {
		t.Fatalf("DiscoverAllIncludingDisabled: %v", err)
	}
	sawWeftLocal := false
	for _, dp := range discovered {
		if dp.Manifest == nil {
			continue
		}
		if dp.Manifest.Name == "weft-local" {
			sawWeftLocal = true
		}
		for _, decl := range dp.Manifest.ConfigKeys {
			if decl.Name == "design.enforcement_enabled" {
				t.Fatalf("plugin %q (source %q) declares design.enforcement_enabled as a config key; "+
					"task 3356 forbids it as a live config key (design enforcement is process-definition-controlled)",
					dp.Manifest.Name, dp.Source)
			}
		}
	}
	if !sawWeftLocal {
		t.Fatal("weft-local was not discovered; the guard cannot confirm it does not declare design.enforcement_enabled")
	}
}

const baseManifestYAML = `name: acme
version: 1.0.0
transport: stdio
binary: bin/acme
components:
  storage:
    enabled: true
`

func TestParseManifest_ConfigKeys_Valid(t *testing.T) {
	yaml := baseManifestYAML + `config_keys:
  - name: acme.enabled
    type: bool
    description: "example toggle"
  - name: acme.roots
    type: string_list
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if len(m.ConfigKeys) != 2 {
		t.Fatalf("ConfigKeys len = %d, want 2", len(m.ConfigKeys))
	}
	if m.ConfigKeys[0].Name != "acme.enabled" || m.ConfigKeys[0].Type != "bool" {
		t.Errorf("unexpected first key: %+v", m.ConfigKeys[0])
	}
}

func TestParseManifest_ConfigKeys_Invalid(t *testing.T) {
	cases := []struct {
		name    string
		block   string
		wantErr string
	}{
		{
			name:    "bad type",
			block:   "config_keys:\n  - name: acme.x\n    type: integer\n",
			wantErr: "must be one of bool, string, string_list",
		},
		{
			name:    "bad name",
			block:   "config_keys:\n  - name: Acme.X\n    type: bool\n",
			wantErr: "must match",
		},
		{
			name:    "duplicate name",
			block:   "config_keys:\n  - name: acme.x\n    type: bool\n  - name: acme.x\n    type: string\n",
			wantErr: "duplicate config key name",
		},
		{
			name:    "host key collision",
			block:   "config_keys:\n  - name: export.enabled\n    type: bool\n",
			wantErr: "collides with a reserved host config key",
		},
		{
			name:    "empty name",
			block:   "config_keys:\n  - type: bool\n",
			wantErr: "name is required",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(baseManifestYAML + tc.block))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestConfigKeySpecs_Collects(t *testing.T) {
	discovered := []DiscoveredPlugin{
		{
			Source: SourceEmbedded,
			Manifest: &Manifest{
				Name: "acme",
				ConfigKeys: []ConfigKeyDecl{
					{Name: "acme.mode", Type: "string"},
					{Name: "export.enabled", Type: "bool"}, // host collision -> dropped
				},
			},
		},
	}
	specs := ConfigKeySpecs(discovered)
	if len(specs) != 1 || specs[0].Name != "acme.mode" || specs[0].Type != config.PluginKeyString {
		t.Fatalf("specs = %+v, want single acme.mode:string", specs)
	}
}

// TestConfigKeySpecs_PrecedenceDedup proves that when two plugins declare the
// same key, the higher-precedence source wins.
func TestConfigKeySpecs_PrecedenceDedup(t *testing.T) {
	discovered := []DiscoveredPlugin{
		{Source: SourceEmbedded, Manifest: &Manifest{Name: "low", ConfigKeys: []ConfigKeyDecl{{Name: "dup.key", Type: "string"}}}},
		{Source: SourceProject, Manifest: &Manifest{Name: "high", ConfigKeys: []ConfigKeyDecl{{Name: "dup.key", Type: "bool"}}}},
	}
	specs := ConfigKeySpecs(discovered)
	if len(specs) != 1 {
		t.Fatalf("specs len = %d, want 1", len(specs))
	}
	if specs[0].Type != config.PluginKeyBool {
		t.Errorf("winning type = %q, want bool (project source wins over embedded)", specs[0].Type)
	}
}
