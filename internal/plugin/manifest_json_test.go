package plugin

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParsePackageManifest_Valid(t *testing.T) {
	data := []byte(`{
		"name": "test-plugin",
		"version": "1.0.0",
		"entry_point": "test-binary",
		"components": {
			"gates": { "enabled": true }
		}
	}`)

	pm, err := ParsePackageManifest(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pm.Name != "test-plugin" {
		t.Errorf("Name = %q, want %q", pm.Name, "test-plugin")
	}
	if pm.Version != "1.0.0" {
		t.Errorf("Version = %q, want %q", pm.Version, "1.0.0")
	}
	if pm.EntryPoint != "test-binary" {
		t.Errorf("EntryPoint = %q, want %q", pm.EntryPoint, "test-binary")
	}
	// Transport should default to stdio.
	if pm.Transport != "stdio" {
		t.Errorf("Transport = %q, want %q", pm.Transport, "stdio")
	}
}

func TestParsePackageManifest_WithPlatforms(t *testing.T) {
	data := []byte(`{
		"name": "multi-plat",
		"version": "2.0.0",
		"entry_point": "fallback-binary",
		"platforms": {
			"darwin/arm64": { "binary_path": "bin/darwin-arm64/plugin" },
			"linux/amd64": { "binary_path": "bin/linux-amd64/plugin" }
		},
		"components": {
			"storage": { "enabled": true }
		}
	}`)

	pm, err := ParsePackageManifest(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pm.Platforms) != 2 {
		t.Fatalf("Platforms length = %d, want 2", len(pm.Platforms))
	}
	if pm.Platforms["darwin/arm64"].BinaryPath != "bin/darwin-arm64/plugin" {
		t.Errorf("darwin/arm64 binary_path = %q", pm.Platforms["darwin/arm64"].BinaryPath)
	}
}

func TestParsePackageManifest_MissingName(t *testing.T) {
	data := []byte(`{
		"version": "1.0.0",
		"entry_point": "test",
		"components": { "gates": { "enabled": true } }
	}`)
	_, err := ParsePackageManifest(data)
	if err == nil {
		t.Fatal("expected error for missing name")
	}
}

func TestParsePackageManifest_MissingEntryPoint(t *testing.T) {
	data := []byte(`{
		"name": "test",
		"version": "1.0.0",
		"components": { "gates": { "enabled": true } }
	}`)
	_, err := ParsePackageManifest(data)
	if err == nil {
		t.Fatal("expected error for missing entry_point")
	}
}

func TestParsePackageManifest_NoComponents(t *testing.T) {
	data := []byte(`{
		"name": "test",
		"version": "1.0.0",
		"entry_point": "test",
		"components": {}
	}`)
	_, err := ParsePackageManifest(data)
	if err == nil {
		t.Fatal("expected error for empty components")
	}
}

func TestParsePackageManifest_ArrayComponentsRejected(t *testing.T) {
	data := []byte(`{
		"name": "legacy-components",
		"version": "1.0.0",
		"entry_point": "legacy-components",
		"components": ["gates", "auth"]
	}`)
	_, err := ParsePackageManifest(data)
	if err == nil {
		t.Fatal("expected ParsePackageManifest to reject array-form components, got nil error")
	}
	for _, want := range []string{"components", "object", "array"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing substring %q", err.Error(), want)
		}
	}
}

func TestParsePackageManifest_InvalidTransport(t *testing.T) {
	data := []byte(`{
		"name": "test",
		"version": "1.0.0",
		"entry_point": "test",
		"transport": "grpc",
		"components": { "gates": { "enabled": true } }
	}`)
	_, err := ParsePackageManifest(data)
	if err == nil {
		t.Fatal("expected error for invalid transport")
	}
}

func TestParsePackageManifest_EmptyPlatformBinaryPath(t *testing.T) {
	data := []byte(`{
		"name": "test",
		"version": "1.0.0",
		"entry_point": "test",
		"platforms": { "linux/amd64": { "binary_path": "" } },
		"components": { "gates": { "enabled": true } }
	}`)
	_, err := ParsePackageManifest(data)
	if err == nil {
		t.Fatal("expected error for empty binary_path")
	}
}

func TestPackageManifest_ToManifest_Stdio(t *testing.T) {
	pm := &PackageManifest{
		Name:       "test",
		Version:    "1.0.0",
		Transport:  "stdio",
		EntryPoint: "my-binary",
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
	}
	m := pm.ToManifest()
	if m.Binary != "my-binary" {
		t.Errorf("Binary = %q, want %q", m.Binary, "my-binary")
	}
	if m.Endpoint != "" {
		t.Errorf("Endpoint should be empty for stdio, got %q", m.Endpoint)
	}
}

func TestPackageManifest_ToManifest_HTTP(t *testing.T) {
	pm := &PackageManifest{
		Name:       "test",
		Version:    "1.0.0",
		Transport:  "http",
		EntryPoint: "https://api.example.com",
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
	}
	m := pm.ToManifest()
	if m.Endpoint != "https://api.example.com" {
		t.Errorf("Endpoint = %q, want %q", m.Endpoint, "https://api.example.com")
	}
	if m.Binary != "" {
		t.Errorf("Binary should be empty for http, got %q", m.Binary)
	}
}

// --- bundle.skills + bundle.slash_commands client-asset tests ---

// TestParsePackageManifest_BundleClientAssets exercises the full
// client-asset bundle on the JSON-flavored manifest.
func TestParsePackageManifest_BundleClientAssets(t *testing.T) {
	data := []byte(`{
		"name": "weft-platform",
		"version": "1.0.0",
		"entry_point": "weft-platform",
		"components": { "gates": { "enabled": true } },
		"bundle": {
			"skills": [
				{
					"id": "custom-workflow",
					"path": "skills/custom-workflow.md",
					"title": "Author a custom workflow",
					"description": "Triggered when user describes a non-SDLC workflow",
					"target_clients": ["claude-code", "cursor", "codex"],
					"priority": 75,
					"tags": ["platform-authoring"],
					"install_as": "custom-workflow",
					"conflict_policy": "namespace",
					"overrides": ["weft-legacy/scaffold"]
				}
			],
			"slash_commands": [
				{
					"id": "scaffold-workflow",
					"path": "commands/scaffold-workflow.md",
					"command": "scaffold-workflow",
					"target_clients": ["claude-code", "cursor"],
					"priority": 30,
					"conflict_policy": "error"
				}
			]
		}
	}`)
	pm, err := ParsePackageManifest(data)
	if err != nil {
		t.Fatalf("ParsePackageManifest: %v", err)
	}
	if pm.Bundle == nil {
		t.Fatal("Bundle was not parsed into PackageManifest")
	}
	if len(pm.Bundle.Skills) != 1 || len(pm.Bundle.SlashCommands) != 1 {
		t.Fatalf("counts = skills:%d cmds:%d", len(pm.Bundle.Skills), len(pm.Bundle.SlashCommands))
	}
	s := pm.Bundle.Skills[0]
	if s.ID != "custom-workflow" || s.Name != "custom-workflow" {
		t.Errorf("ID/Name normalization broken: id=%q name=%q", s.ID, s.Name)
	}
	if s.Priority == nil || *s.Priority != 75 {
		t.Errorf("Priority = %v", s.Priority)
	}
	if pm.Bundle.SlashCommands[0].Command != "scaffold-workflow" {
		t.Errorf("Command = %q", pm.Bundle.SlashCommands[0].Command)
	}
}

// TestParsePackageManifest_BundleOnly verifies that a JSON manifest
// without any components but with a bundle is accepted (mirroring the
// YAML parser's relaxed rule).
func TestParsePackageManifest_BundleOnly(t *testing.T) {
	data := []byte(`{
		"name": "weft-docs-only",
		"version": "1.0.0",
		"entry_point": "weft-docs",
		"bundle": {
			"skills": [
				{ "id": "only", "path": "skills/only.md" }
			]
		}
	}`)
	pm, err := ParsePackageManifest(data)
	if err != nil {
		t.Fatalf("expected bundle-only manifest to parse, got: %v", err)
	}
	if pm.Bundle == nil || len(pm.Bundle.Skills) != 1 {
		t.Fatalf("bundle parse missing: %+v", pm.Bundle)
	}
}

// TestParsePackageManifest_BundleNeitherComponentsNorBundle ensures the
// "at least one component or bundle" rule still rejects empty manifests.
func TestParsePackageManifest_BundleNeitherComponentsNorBundle(t *testing.T) {
	data := []byte(`{
		"name": "empty",
		"version": "1.0.0",
		"entry_point": "empty"
	}`)
	_, err := ParsePackageManifest(data)
	if err == nil {
		t.Fatal("expected validation error for empty manifest")
	}
	if !strings.Contains(err.Error(), "at least one component or bundle") {
		t.Errorf("error = %q", err.Error())
	}
}

// TestParsePackageManifest_BundleClientAssetValidation mirrors the YAML
// negative-space coverage on the JSON path.
func TestParsePackageManifest_BundleClientAssetValidation(t *testing.T) {
	tests := []struct {
		name    string
		json    string
		wantErr string
	}{
		{
			name: "skill invalid target_client",
			json: `{
				"name": "t", "version": "1.0.0", "entry_point": "t",
				"bundle": { "skills": [{ "id": "x", "path": "a.md", "target_clients": ["BAD"] }] }
			}`,
			wantErr: `bundle.skills[0].target_clients[0] "BAD"`,
		},
		{
			name: "skill explicit empty target_clients",
			json: `{
				"name": "t", "version": "1.0.0", "entry_point": "t",
				"bundle": { "skills": [{ "id": "x", "path": "a.md", "target_clients": [] }] }
			}`,
			wantErr: `bundle.skills[0].target_clients must not be empty`,
		},
		{
			name: "skill invalid conflict_policy",
			json: `{
				"name": "t", "version": "1.0.0", "entry_point": "t",
				"bundle": { "skills": [{ "id": "x", "path": "a.md", "conflict_policy": "clobber" }] }
			}`,
			wantErr: `bundle.skills[0].conflict_policy "clobber"`,
		},
		{
			name: "skill priority out of range",
			json: `{
				"name": "t", "version": "1.0.0", "entry_point": "t",
				"bundle": { "skills": [{ "id": "x", "path": "a.md", "priority": 250 }] }
			}`,
			wantErr: `bundle.skills[0].priority 250 out of range`,
		},
		{
			name: "skill missing path",
			json: `{
				"name": "t", "version": "1.0.0", "entry_point": "t",
				"bundle": { "skills": [{ "id": "x" }] }
			}`,
			wantErr: `bundle.skills[0].path is required`,
		},
		{
			name: "slash command missing command",
			json: `{
				"name": "t", "version": "1.0.0", "entry_point": "t",
				"bundle": { "slash_commands": [{ "id": "x", "path": "c.md" }] }
			}`,
			wantErr: `bundle.slash_commands[0].command is required`,
		},
		{
			name: "skill id/name mismatch",
			json: `{
				"name": "t", "version": "1.0.0", "entry_point": "t",
				"bundle": { "skills": [{ "id": "alpha", "name": "beta", "path": "a.md" }] }
			}`,
			wantErr: "conflicting id",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParsePackageManifest([]byte(tt.json))
			if err == nil {
				t.Fatalf("expected validation error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want to contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// TestPackageManifest_ToManifest_PreservesBundle confirms that
// converting a PackageManifest to a Manifest carries the new bundle
// fields through. Any silent loss here would mask later bundle-propagation bugs.
func TestPackageManifest_ToManifest_PreservesBundle(t *testing.T) {
	prio := 60
	pm := &PackageManifest{
		Name:       "t",
		Version:    "1.0.0",
		Transport:  "stdio",
		EntryPoint: "t",
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
		Bundle: &Bundle{
			Skills: []BundleSkill{{
				ID:             "s1",
				Name:           "s1",
				Path:           "a.md",
				ConflictPolicy: "namespace",
			}},
			SlashCommands: []BundleSlashCommand{{
				ID:             "c1",
				Path:           "c.md",
				Command:        "do-c",
				Priority:       &prio,
				ConflictPolicy: "error",
			}},
		},
	}
	m := pm.ToManifest()
	if m.Bundle == nil {
		t.Fatal("Bundle dropped during ToManifest")
	}
	if len(m.Bundle.Skills) != 1 || m.Bundle.Skills[0].ID != "s1" {
		t.Errorf("Skills not propagated: %+v", m.Bundle.Skills)
	}
	if len(m.Bundle.SlashCommands) != 1 || m.Bundle.SlashCommands[0].Command != "do-c" {
		t.Errorf("SlashCommands not propagated: %+v", m.Bundle.SlashCommands)
	}
	if m.Bundle.SlashCommands[0].Priority == nil || *m.Bundle.SlashCommands[0].Priority != 60 {
		t.Errorf("Priority pointer not propagated: %v", m.Bundle.SlashCommands[0].Priority)
	}
}

// TestParsePackageManifest_LegacyTopLevelSkillsStillWorks proves that
// the existing top-level capability-tag `skills` field continues to
// parse exactly as before — the deprecation note is doc-only, not a
// behavior change.
func TestParsePackageManifest_LegacyTopLevelSkillsStillWorks(t *testing.T) {
	data := []byte(`{
		"name": "t",
		"version": "1.0.0",
		"entry_point": "t",
		"components": { "gates": { "enabled": true } },
		"skills": [{ "name": "code-review", "description": "Reviews code" }]
	}`)
	pm, err := ParsePackageManifest(data)
	if err != nil {
		t.Fatalf("legacy top-level skills should still parse: %v", err)
	}
	if len(pm.Skills) != 1 || pm.Skills[0].Name != "code-review" {
		t.Errorf("top-level Skills not preserved: %+v", pm.Skills)
	}
}

// --- validator extensions for aggregation safety (JSON path) ---

// TestParsePackageManifest_SlashCommand_RejectsNamespacePolicy mirrors
// the YAML-side rejection so the JSON and YAML parsers cannot drift on
// slash-command policy rules.
func TestParsePackageManifest_SlashCommand_RejectsNamespacePolicy(t *testing.T) {
	data := []byte(`{
		"name": "t",
		"version": "1.0.0",
		"entry_point": "t",
		"components": { "gates": { "enabled": true } },
		"bundle": {
			"slash_commands": [
				{ "id": "x", "path": "c.md", "command": "ok", "conflict_policy": "namespace" }
			]
		}
	}`)
	_, err := ParsePackageManifest(data)
	if err == nil {
		t.Fatal("expected validation error for namespace policy on slash command")
	}
	if !strings.Contains(err.Error(), `bundle.slash_commands[0].conflict_policy`) ||
		!strings.Contains(err.Error(), `"namespace"`) {
		t.Errorf("error = %q, missing slash_commands or namespace mention", err.Error())
	}
}

// TestParsePackageManifest_SlashCommand_RejectsOverridePolicy mirrors
// the override-rejection YAML test on the JSON parser.
func TestParsePackageManifest_SlashCommand_RejectsOverridePolicy(t *testing.T) {
	data := []byte(`{
		"name": "t",
		"version": "1.0.0",
		"entry_point": "t",
		"components": { "gates": { "enabled": true } },
		"bundle": {
			"slash_commands": [
				{ "id": "x", "path": "c.md", "command": "ok", "conflict_policy": "override" }
			]
		}
	}`)
	_, err := ParsePackageManifest(data)
	if err == nil {
		t.Fatal("expected validation error for override policy on slash command")
	}
	if !strings.Contains(err.Error(), `"override"`) {
		t.Errorf("error = %q, missing override mention", err.Error())
	}
}

// TestParsePackageManifest_Skill_RejectsSelfOverride mirrors the YAML
// self-override rejection test on the JSON parser.
func TestParsePackageManifest_Skill_RejectsSelfOverride(t *testing.T) {
	data := []byte(`{
		"name": "my-plugin",
		"version": "1.0.0",
		"entry_point": "t",
		"components": { "gates": { "enabled": true } },
		"bundle": {
			"skills": [
				{ "id": "my-skill", "path": "a.md", "overrides": ["my-plugin/my-skill"] }
			]
		}
	}`)
	_, err := ParsePackageManifest(data)
	if err == nil {
		t.Fatal("expected validation error for self-override on JSON path")
	}
	if !strings.Contains(err.Error(), "declaring asset itself") {
		t.Errorf("error = %q, missing self-override mention", err.Error())
	}
}

// TestParsePackageManifest_Bundle_RejectsDuplicateSkillIDs mirrors the
// duplicate-skill-id rejection on the JSON parser.
func TestParsePackageManifest_Bundle_RejectsDuplicateSkillIDs(t *testing.T) {
	data := []byte(`{
		"name": "t",
		"version": "1.0.0",
		"entry_point": "t",
		"components": { "gates": { "enabled": true } },
		"bundle": {
			"skills": [
				{ "id": "dup", "path": "a.md" },
				{ "id": "dup", "path": "b.md" }
			]
		}
	}`)
	_, err := ParsePackageManifest(data)
	if err == nil {
		t.Fatal("expected validation error for duplicate skill ids on JSON path")
	}
	if !strings.Contains(err.Error(), "unique within a single bundle") {
		t.Errorf("error = %q, missing duplicate-id mention", err.Error())
	}
}

// TestParsePackageManifest_Bundle_RejectsDuplicateSlashCommandTokens
// mirrors the command-token uniqueness test on the JSON parser.
func TestParsePackageManifest_Bundle_RejectsDuplicateSlashCommandTokens(t *testing.T) {
	data := []byte(`{
		"name": "t",
		"version": "1.0.0",
		"entry_point": "t",
		"components": { "gates": { "enabled": true } },
		"bundle": {
			"slash_commands": [
				{ "id": "a", "path": "a.md", "command": "same-cmd" },
				{ "id": "b", "path": "b.md", "command": "same-cmd" }
			]
		}
	}`)
	_, err := ParsePackageManifest(data)
	if err == nil {
		t.Fatal("expected validation error for duplicate command tokens on JSON path")
	}
	if !strings.Contains(err.Error(), "command tokens must be unique") {
		t.Errorf("error = %q, missing duplicate-command-token mention", err.Error())
	}
}

func checkLoginField(t *testing.T, m any, want bool) {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatal(err)
	}
	got := string(obj["consumes_login_name"])
	if (want && got != "true") || (!want && got != "") {
		t.Errorf("%T consumes_login_name=%q, want enabled=%v (omit false)", m, got, want)
	}
}

func TestParsePackageManifest_ConsumesLoginName(t *testing.T) {
	const base = `{"name":"probe","version":"1.0.0","entry_point":"run","components":{"gates":{"enabled":true}}`
	for _, value := range []string{"", "true", "false", "null", `"maybe"`, "{}", "1", "[]"} {
		t.Run("value="+value, func(t *testing.T) {
			field := ""
			if value != "" {
				field = `,"consumes_login_name":` + value
			}
			pm, err := ParsePackageManifest([]byte(base + field + "}"))
			switch value {
			case "", "true", "false", "null":
				if err != nil {
					t.Fatal(err)
				}
				checkLoginField(t, pm, value == "true")
				data, err := json.Marshal(pm)
				if err != nil {
					t.Fatal(err)
				}
				again, err := ParsePackageManifest(data)
				if err != nil {
					t.Fatal(err)
				}
				checkLoginField(t, again.ToManifest(), value == "true")
			default:
				if err == nil || !strings.Contains(err.Error(), "parsing plugin.json") {
					t.Errorf("expected parse error, got %v", err)
				}
			}
		})
	}
}
