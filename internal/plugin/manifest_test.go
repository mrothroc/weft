package plugin

import (
	"strings"
	"testing"
)

func TestParseManifest_StdioPlugin(t *testing.T) {
	yaml := `
name: weft-default
version: 0.1.0
description: "Default weft pattern"
transport: stdio
binary: weft

components:
  gates:
    enabled: true
    config:
      types: [structural, completeness]
  patterns:
    enabled: true
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Name != "weft-default" {
		t.Errorf("Name = %q, want %q", m.Name, "weft-default")
	}
	if m.Version != "0.1.0" {
		t.Errorf("Version = %q, want %q", m.Version, "0.1.0")
	}
	if m.Transport != "stdio" {
		t.Errorf("Transport = %q, want %q", m.Transport, "stdio")
	}
	if m.Binary != "weft" {
		t.Errorf("Binary = %q, want %q", m.Binary, "weft")
	}
	if gates := m.Components.Get("gates"); gates == nil || !gates.Enabled {
		t.Error("expected gates component to be enabled")
	}
	if patterns := m.Components.Get("patterns"); patterns == nil || !patterns.Enabled {
		t.Error("expected patterns component to be enabled")
	}
}

func TestParseManifest_HTTPPlugin(t *testing.T) {
	yaml := `
name: example-cloud
version: 1.0.0
transport: http
endpoint: ${WEFT_API_URL}

dependencies:
  - name: weft-core
    version: ">=1.0.0"

components:
  gates:
    enabled: true
  resources:
    enabled: true
  storage:
    enabled: true
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Transport != "http" {
		t.Errorf("Transport = %q, want %q", m.Transport, "http")
	}
	if m.Endpoint != "${WEFT_API_URL}" {
		t.Errorf("Endpoint = %q, want %q", m.Endpoint, "${WEFT_API_URL}")
	}
	if len(m.Dependencies) != 1 {
		t.Fatalf("Dependencies count = %d, want 1", len(m.Dependencies))
	}
	if m.Dependencies[0].Name != "weft-core" {
		t.Errorf("Dependency name = %q, want %q", m.Dependencies[0].Name, "weft-core")
	}
}

func TestParseManifest_MissingName(t *testing.T) {
	yaml := `
version: 1.0.0
transport: stdio
binary: test
components:
  gates:
    enabled: true
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for missing name")
	}
	if !strings.Contains(err.Error(), "name") {
		t.Errorf("error should mention name, got: %v", err)
	}
}

func TestParseManifest_MissingVersion(t *testing.T) {
	yaml := `
name: test-plugin
transport: stdio
binary: test
components:
  gates:
    enabled: true
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for missing version")
	}
	if !strings.Contains(err.Error(), "version") {
		t.Errorf("error should mention version, got: %v", err)
	}
}

func TestParseManifest_StdioWithoutBinary(t *testing.T) {
	yaml := `
name: test-plugin
version: 1.0.0
transport: stdio
components:
  gates:
    enabled: true
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for stdio without binary")
	}
	if !strings.Contains(err.Error(), "binary") {
		t.Errorf("error should mention binary, got: %v", err)
	}
}

func TestParseManifest_HTTPWithoutEndpoint(t *testing.T) {
	yaml := `
name: test-plugin
version: 1.0.0
transport: http
components:
  gates:
    enabled: true
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for http without endpoint")
	}
	if !strings.Contains(err.Error(), "endpoint") {
		t.Errorf("error should mention endpoint, got: %v", err)
	}
}

func TestParseManifest_NoComponents(t *testing.T) {
	yaml := `
name: test-plugin
version: 1.0.0
transport: stdio
binary: test
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for no components")
	}
	if !strings.Contains(err.Error(), "component") {
		t.Errorf("error should mention component, got: %v", err)
	}
}

func TestParseManifest_InvalidYAML(t *testing.T) {
	_, err := ParseManifest([]byte("not: valid: yaml: ["))
	if err == nil {
		t.Fatal("expected error for invalid YAML")
	}
}

func TestParseManifest_EmptyInput(t *testing.T) {
	_, err := ParseManifest([]byte(""))
	if err == nil {
		t.Fatal("expected error for empty input")
	}
}

func TestParseManifest_InvalidName(t *testing.T) {
	yaml := `
name: My_Plugin
version: 1.0.0
transport: stdio
binary: test
components:
  gates:
    enabled: true
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for invalid name format")
	}
	if !strings.Contains(err.Error(), "pattern") {
		t.Errorf("error should mention pattern, got: %v", err)
	}
}

func TestParseManifest_BundleWithAllSections(t *testing.T) {
	yaml := `
name: weft-ml
version: 1.0.0
transport: stdio
binary: weft-ml
components:
  gates:
    enabled: true
bundle:
  workflows:
    - name: experiment
      path: workflows/experiment.yaml
      description: "ML experiment lifecycle"
  gates:
    - name: accuracy-check
      type: script
  executors:
    - name: gpu-runner
      adapter: bin/runpod
      config:
        gpu_tier: A100
  docs:
    - topic: ml-experiments
      path: docs/experiments.md
      description: "Running ML experiments with weft"
  skills:
    - name: ml-workflow
      path: skills/ml.md
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Bundle == nil {
		t.Fatal("Bundle is nil")
	}
	if len(m.Bundle.Workflows) != 1 {
		t.Fatalf("Workflows count = %d, want 1", len(m.Bundle.Workflows))
	}
	if m.Bundle.Workflows[0].Name != "experiment" {
		t.Errorf("Workflow name = %q, want %q", m.Bundle.Workflows[0].Name, "experiment")
	}
	if len(m.Bundle.Gates) != 1 {
		t.Fatalf("Gates count = %d, want 1", len(m.Bundle.Gates))
	}
	if len(m.Bundle.Executors) != 1 {
		t.Fatalf("Executors count = %d, want 1", len(m.Bundle.Executors))
	}
	if m.Bundle.Executors[0].Config["gpu_tier"] != "A100" {
		t.Errorf("Executor config gpu_tier = %v, want A100", m.Bundle.Executors[0].Config["gpu_tier"])
	}
	if len(m.Bundle.Docs) != 1 {
		t.Fatalf("Docs count = %d, want 1", len(m.Bundle.Docs))
	}
	if len(m.Bundle.Skills) != 1 {
		t.Fatalf("Skills count = %d, want 1", len(m.Bundle.Skills))
	}
}

func TestParseManifest_BundleOnlyNoComponents(t *testing.T) {
	// A plugin with only a bundle (no runtime components) should be valid.
	yaml := `
name: weft-docs-only
version: 1.0.0
transport: stdio
binary: weft-docs
bundle:
  docs:
    - topic: getting-started
      path: docs/start.md
      description: "Getting started guide"
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Bundle == nil || len(m.Bundle.Docs) != 1 {
		t.Fatal("expected bundle with 1 doc")
	}
}

func TestParseManifest_BundleValidation(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name: "workflow missing name",
			yaml: `
name: test
version: 1.0.0
transport: stdio
binary: test
bundle:
  workflows:
    - path: w.yaml
`,
			wantErr: "workflows[0].name",
		},
		{
			name: "workflow missing path",
			yaml: `
name: test
version: 1.0.0
transport: stdio
binary: test
bundle:
  workflows:
    - name: foo
`,
			wantErr: "workflows[0].path",
		},
		{
			name: "doc missing topic",
			yaml: `
name: test
version: 1.0.0
transport: stdio
binary: test
bundle:
  docs:
    - path: doc.md
`,
			wantErr: "docs[0].topic",
		},
		{
			// an earlier change renamed the canonical field from `name` to `id`;
			// the legacy `name` is still accepted as an alias. When
			// neither is set the error names `id` (the new canonical),
			// but explicitly mentions the legacy `name` so operators
			// upgrading older manifests are not lost.
			name: "skill missing id and name",
			yaml: `
name: test
version: 1.0.0
transport: stdio
binary: test
bundle:
  skills:
    - path: skill.md
`,
			wantErr: "skills[0].id is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tt.yaml))
			if err == nil {
				t.Fatal("expected validation error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want to contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestParseManifest_NilBundleBackwardCompat(t *testing.T) {
	// Existing plugins without bundle should still work.
	yaml := `
name: weft-default
version: 0.1.0
transport: stdio
binary: weft
components:
  gates:
    enabled: true
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Bundle != nil {
		t.Error("Bundle should be nil for legacy plugins")
	}
}

func TestParseManifest_BundleTools(t *testing.T) {
	yaml := `
name: weft-ml
version: 1.0.0
transport: stdio
binary: weft-ml
bundle:
  tools:
    - name: experiments
      description: "Manage ML experiments"
      schema:
        type: object
        properties:
          action:
            type: string
            enum: [list, create, get]
          name:
            type: string
      component: tools
    - name: hypotheses
      description: "Track hypotheses"
      schema:
        type: object
        properties:
          action:
            type: string
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Bundle == nil {
		t.Fatal("Bundle is nil")
	}
	if len(m.Bundle.Tools) != 2 {
		t.Fatalf("Tools count = %d, want 2", len(m.Bundle.Tools))
	}
	if m.Bundle.Tools[0].Name != "experiments" {
		t.Errorf("Tool[0].Name = %q, want experiments", m.Bundle.Tools[0].Name)
	}
	if m.Bundle.Tools[0].Description != "Manage ML experiments" {
		t.Errorf("Tool[0].Description = %q", m.Bundle.Tools[0].Description)
	}
	if m.Bundle.Tools[0].Schema == nil {
		t.Error("Tool[0].Schema is nil")
	}
	if m.Bundle.Tools[0].Component != "tools" {
		t.Errorf("Tool[0].Component = %q, want tools", m.Bundle.Tools[0].Component)
	}
}

func TestParseManifest_BundleToolValidation(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name: "tool missing name",
			yaml: `
name: test
version: 1.0.0
transport: stdio
binary: test
bundle:
  tools:
    - schema: {type: object}
`,
			wantErr: "tools[0].name",
		},
		{
			name: "tool missing schema",
			yaml: `
name: test
version: 1.0.0
transport: stdio
binary: test
bundle:
  tools:
    - name: foo
`,
			wantErr: "tools[0] requires schema or schema_path",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tt.yaml))
			if err == nil {
				t.Fatal("expected validation error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want to contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestParseManifest_BundleToolSchemaPath(t *testing.T) {
	yaml := `
name: weft-sdlc
version: 1.0.0
transport: stdio
binary: weft
bundle:
  tools:
    - name: tasks
      description: "Task lifecycle"
      schema_path: schemas/tasks.json
      timeout: "30s"
    - name: simple
      description: "Simple inline tool"
      schema:
        type: object
        properties:
          action:
            type: string
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if len(m.Bundle.Tools) != 2 {
		t.Fatalf("Tools count = %d, want 2", len(m.Bundle.Tools))
	}
	if m.Bundle.Tools[0].SchemaPath != "schemas/tasks.json" {
		t.Errorf("Tool[0].SchemaPath = %q, want schemas/tasks.json", m.Bundle.Tools[0].SchemaPath)
	}
	if m.Bundle.Tools[0].Timeout != "30s" {
		t.Errorf("Tool[0].Timeout = %q, want 30s", m.Bundle.Tools[0].Timeout)
	}
	if m.Bundle.Tools[1].Schema == nil {
		t.Error("Tool[1].Schema should not be nil for inline schema")
	}
}

func TestParseManifest_BundleEntities(t *testing.T) {
	yaml := `
name: weft-ml
version: 1.0.0
transport: stdio
binary: weft-ml
bundle:
  entities:
    - name: experiments
      schema:
        type: object
        properties:
          name: {type: string}
          status: {type: string}
      indexes: [status, name]
    - name: hypotheses
      indexes: [experiment_id]
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Bundle == nil {
		t.Fatal("Bundle is nil")
	}
	if len(m.Bundle.Entities) != 2 {
		t.Fatalf("Entities count = %d, want 2", len(m.Bundle.Entities))
	}
	if m.Bundle.Entities[0].Name != "experiments" {
		t.Errorf("Entity[0].Name = %q, want experiments", m.Bundle.Entities[0].Name)
	}
	if len(m.Bundle.Entities[0].Indexes) != 2 {
		t.Errorf("Entity[0].Indexes count = %d, want 2", len(m.Bundle.Entities[0].Indexes))
	}
}

func TestParseManifest_BundleEntityValidation(t *testing.T) {
	yaml := `
name: test
version: 1.0.0
transport: stdio
binary: test
bundle:
  entities:
    - indexes: [foo]
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected validation error")
	}
	if !strings.Contains(err.Error(), "entities[0].name") {
		t.Errorf("error = %q, want to contain entities[0].name", err.Error())
	}
}

// --- bundle.skills + bundle.slash_commands client-asset tests ---

// TestParseManifest_BundleClientAssets_Skills exercises every supported
// field on a populated bundle.skills[] entry to lock the wire format
// for downstream consumers.
func TestParseManifest_BundleClientAssets_Skills(t *testing.T) {
	yaml := `
name: weft-platform
version: 1.0.0
transport: stdio
binary: weft-platform
bundle:
  skills:
    - id: custom-workflow
      path: skills/custom-workflow.md
      title: "Author a custom workflow"
      description: "Triggered when user describes a non-SDLC workflow"
      target_clients: [claude-code, cursor, codex]
      priority: 75
      tags: [platform-authoring]
      install_as: custom-workflow
      conflict_policy: namespace
      overrides:
        - weft-legacy/scaffold
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Bundle == nil || len(m.Bundle.Skills) != 1 {
		t.Fatalf("expected 1 bundle skill, got %+v", m.Bundle)
	}
	s := m.Bundle.Skills[0]
	if s.ID != "custom-workflow" || s.Name != "custom-workflow" {
		t.Errorf("ID/Name normalization broken: id=%q name=%q", s.ID, s.Name)
	}
	if s.Path != "skills/custom-workflow.md" {
		t.Errorf("Path = %q", s.Path)
	}
	if s.Title != "Author a custom workflow" {
		t.Errorf("Title = %q", s.Title)
	}
	if got := []string{"claude-code", "cursor", "codex"}; !equalStrSlice(s.TargetClients, got) {
		t.Errorf("TargetClients = %v, want %v", s.TargetClients, got)
	}
	if s.Priority == nil || *s.Priority != 75 {
		t.Errorf("Priority = %v, want *75", s.Priority)
	}
	if s.ConflictPolicy != "namespace" {
		t.Errorf("ConflictPolicy = %q", s.ConflictPolicy)
	}
	if s.InstallAs != "custom-workflow" {
		t.Errorf("InstallAs = %q", s.InstallAs)
	}
	if !equalStrSlice(s.Overrides, []string{"weft-legacy/scaffold"}) {
		t.Errorf("Overrides = %v", s.Overrides)
	}
	if !equalStrSlice(s.Tags, []string{"platform-authoring"}) {
		t.Errorf("Tags = %v", s.Tags)
	}
}

// TestParseManifest_BundleClientAssets_SlashCommands exercises every
// supported field on a bundle.slash_commands[] entry.
func TestParseManifest_BundleClientAssets_SlashCommands(t *testing.T) {
	yaml := `
name: weft-platform
version: 1.0.0
transport: stdio
binary: weft-platform
bundle:
  slash_commands:
    - id: scaffold-workflow
      path: commands/scaffold-workflow.md
      command: scaffold-workflow
      target_clients: [claude-code, cursor]
      priority: 30
      conflict_policy: error
      overrides: []
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Bundle == nil || len(m.Bundle.SlashCommands) != 1 {
		t.Fatalf("expected 1 slash command, got %+v", m.Bundle)
	}
	c := m.Bundle.SlashCommands[0]
	if c.ID != "scaffold-workflow" || c.Command != "scaffold-workflow" {
		t.Errorf("ID/Command = %q/%q", c.ID, c.Command)
	}
	if c.Path != "commands/scaffold-workflow.md" {
		t.Errorf("Path = %q", c.Path)
	}
	if c.Priority == nil || *c.Priority != 30 {
		t.Errorf("Priority = %v", c.Priority)
	}
	if c.ConflictPolicy != "error" {
		t.Errorf("ConflictPolicy = %q", c.ConflictPolicy)
	}
}

// TestParseManifest_BundleClientAssets_Both validates that both arrays
// can coexist in a single manifest.
func TestParseManifest_BundleClientAssets_Both(t *testing.T) {
	yaml := `
name: weft-platform
version: 1.0.0
transport: stdio
binary: weft-platform
bundle:
  skills:
    - id: a
      path: skills/a.md
    - id: b
      path: skills/b.md
  slash_commands:
    - id: x
      path: commands/x.md
      command: do-x
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if len(m.Bundle.Skills) != 2 || len(m.Bundle.SlashCommands) != 1 {
		t.Errorf("counts = skills:%d cmds:%d, want 2/1", len(m.Bundle.Skills), len(m.Bundle.SlashCommands))
	}
}

// TestParseManifest_BundleClientAssets_OnlySkills covers the
// "skills present, no slash commands" partial-bundle case.
func TestParseManifest_BundleClientAssets_OnlySkills(t *testing.T) {
	yaml := `
name: weft-platform
version: 1.0.0
transport: stdio
binary: weft-platform
bundle:
  skills:
    - id: only-me
      path: skills/only.md
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if len(m.Bundle.Skills) != 1 || len(m.Bundle.SlashCommands) != 0 {
		t.Errorf("got skills:%d cmds:%d", len(m.Bundle.Skills), len(m.Bundle.SlashCommands))
	}
}

// TestParseManifest_BundleClientAssets_OnlySlashCommands covers the
// "slash commands present, no skills" partial-bundle case.
func TestParseManifest_BundleClientAssets_OnlySlashCommands(t *testing.T) {
	yaml := `
name: weft-platform
version: 1.0.0
transport: stdio
binary: weft-platform
bundle:
  slash_commands:
    - id: only-cmd
      path: commands/only.md
      command: only-cmd
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if len(m.Bundle.Skills) != 0 || len(m.Bundle.SlashCommands) != 1 {
		t.Errorf("got skills:%d cmds:%d", len(m.Bundle.Skills), len(m.Bundle.SlashCommands))
	}
}

// TestParseManifest_BundleSkills_LegacyNameAlias guarantees that
// existing manifests written before the `id` field was introduced still parse,
// and that consumers reading bs.Name keep working because the parser
// backfills Name from ID.
func TestParseManifest_BundleSkills_LegacyNameAlias(t *testing.T) {
	yaml := `
name: weft-local
version: 1.0.0
transport: stdio
binary: weft
bundle:
  skills:
    - name: sdlc
      path: skills/sdlc.md
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	s := m.Bundle.Skills[0]
	if s.ID != "sdlc" || s.Name != "sdlc" {
		t.Errorf("legacy alias broken: id=%q name=%q", s.ID, s.Name)
	}
}

// TestParseManifest_BundleSkills_IDNameMismatch guards against silent
// data loss when an upgraded manifest mistakenly sets both `id` and
// `name` to different values.
func TestParseManifest_BundleSkills_IDNameMismatch(t *testing.T) {
	yaml := `
name: weft-local
version: 1.0.0
transport: stdio
binary: weft
bundle:
  skills:
    - id: alpha
      name: beta
      path: skills/x.md
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected validation error for id/name mismatch")
	}
	if !strings.Contains(err.Error(), "conflicting id") {
		t.Errorf("error = %q, want mention of conflicting id/name", err.Error())
	}
}

// TestParseManifest_BundleClientAssetValidation covers the negative
// space across both bundle.skills and bundle.slash_commands.
func TestParseManifest_BundleClientAssetValidation(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name: "skill invalid target_client (uppercase)",
			yaml: `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: x
      path: a.md
      target_clients: [Claude-Code]
`,
			wantErr: `bundle.skills[0].target_clients[0] "Claude-Code"`,
		},
		{
			name: "skill explicit empty target_clients",
			yaml: `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: x
      path: a.md
      target_clients: []
`,
			wantErr: `bundle.skills[0].target_clients must not be empty`,
		},
		{
			name: "skill invalid conflict_policy",
			yaml: `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: x
      path: a.md
      conflict_policy: clobber
`,
			wantErr: `bundle.skills[0].conflict_policy "clobber"`,
		},
		{
			name: "skill priority below range",
			yaml: `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: x
      path: a.md
      priority: -1
`,
			wantErr: `bundle.skills[0].priority -1 out of range`,
		},
		{
			name: "skill priority above range",
			yaml: `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: x
      path: a.md
      priority: 101
`,
			wantErr: `bundle.skills[0].priority 101 out of range`,
		},
		{
			name: "skill missing path",
			yaml: `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: x
`,
			wantErr: `bundle.skills[0].path is required`,
		},
		{
			name: "skill malformed override ref",
			yaml: `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: x
      path: a.md
      overrides: ["BAD"]
`,
			wantErr: `bundle.skills[0].overrides[0] "BAD"`,
		},
		{
			name: "skill empty tag",
			yaml: `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: x
      path: a.md
      tags: ["", "ok"]
`,
			wantErr: `bundle.skills[0].tags[0]`,
		},
		{
			name: "slash command missing command",
			yaml: `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  slash_commands:
    - id: x
      path: c.md
`,
			wantErr: `bundle.slash_commands[0].command is required`,
		},
		{
			name: "slash command malformed command",
			yaml: `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  slash_commands:
    - id: x
      path: c.md
      command: "BadCmd"
`,
			wantErr: `bundle.slash_commands[0].command "BadCmd"`,
		},
		{
			name: "slash command invalid conflict_policy",
			yaml: `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  slash_commands:
    - id: x
      path: c.md
      command: ok
      conflict_policy: foo
`,
			wantErr: `bundle.slash_commands[0].conflict_policy "foo"`,
		},
		{
			name: "skill invalid id pattern",
			yaml: `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: "Bad_ID"
      path: a.md
`,
			wantErr: `bundle.skills[0].id "Bad_ID"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tt.yaml))
			if err == nil {
				t.Fatalf("expected validation error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want to contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// TestParseManifest_BundleClientAssetErrorMessages locks the format of
// the actionable validation errors so that downstream log scrapers can
// rely on the indexed-path style.
func TestParseManifest_BundleClientAssetErrorMessages(t *testing.T) {
	yaml := `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: ok
      path: a.md
      target_clients: [claude-code, "BAD-TYPO"]
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected validation error")
	}
	msg := err.Error()
	for _, must := range []string{
		"bundle.skills[0].target_clients[1]", // indexed path
		`"BAD-TYPO"`,                         // offending value
		"^[a-z0-9][a-z0-9-]*$",               // pattern hint
		"claude-code",                        // canonical example
	} {
		if !strings.Contains(msg, must) {
			t.Errorf("error = %q, missing %q", msg, must)
		}
	}
}

// TestParseManifest_BundleClientAssets_PriorityZeroPreserved verifies
// the pointer-typing guarantee: an explicit `priority: 0` survives the
// parse without being overwritten by the default-50 sentinel.
func TestParseManifest_BundleClientAssets_PriorityZeroPreserved(t *testing.T) {
	yaml := `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: zero
      path: a.md
      priority: 0
`
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	p := m.Bundle.Skills[0].Priority
	if p == nil || *p != 0 {
		t.Errorf("priority pointer = %v, want *0", p)
	}
}

// TestParseManifest_BundleClientAssets_DefaultBundlePriorityConst pins
// the public default constant so the aggregation layer can rely on it
// without re-deriving the value.
func TestParseManifest_BundleClientAssets_DefaultBundlePriorityConst(t *testing.T) {
	if DefaultBundlePriority != 50 {
		t.Fatalf("DefaultBundlePriority = %d, want 50", DefaultBundlePriority)
	}
}

// --- validator extensions for aggregation safety ---

// TestParseManifest_SlashCommand_RejectsNamespacePolicy enforces the
// rule that slash commands may only declare conflict_policy=error
// (or empty, which defaults to error). The "namespace" value would be
// silently honored by the generic policy validator before this rule was
// added, so we pin the rejection here.
func TestParseManifest_SlashCommand_RejectsNamespacePolicy(t *testing.T) {
	yaml := `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  slash_commands:
    - id: x
      path: c.md
      command: ok
      conflict_policy: namespace
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected validation error for namespace policy on slash command")
	}
	for _, must := range []string{
		"bundle.slash_commands[0].conflict_policy",
		`"namespace"`,
		"only \"error\"",
	} {
		if !strings.Contains(err.Error(), must) {
			t.Errorf("error = %q, missing %q", err.Error(), must)
		}
	}
}

// TestParseManifest_SlashCommand_RejectsOverridePolicy mirrors the
// namespace rejection for the "override" value.
func TestParseManifest_SlashCommand_RejectsOverridePolicy(t *testing.T) {
	yaml := `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  slash_commands:
    - id: x
      path: c.md
      command: ok
      conflict_policy: override
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected validation error for override policy on slash command")
	}
	if !strings.Contains(err.Error(), `"override"`) {
		t.Errorf("error = %q, missing override mention", err.Error())
	}
}

// TestParseManifest_SlashCommand_AcceptsErrorPolicy verifies the only
// permitted explicit policy still parses cleanly.
func TestParseManifest_SlashCommand_AcceptsErrorPolicy(t *testing.T) {
	yaml := `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  slash_commands:
    - id: x
      path: c.md
      command: ok
      conflict_policy: error
`
	if _, err := ParseManifest([]byte(yaml)); err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
}

// TestParseManifest_Skill_RejectsSelfOverride ensures a skill listing its
// own <plugin>/<id> in overrides[] is rejected at parse time. Self-
// override is nonsense and would otherwise be detected only at
// aggregation, by which point it has already polluted the merged set.
func TestParseManifest_Skill_RejectsSelfOverride(t *testing.T) {
	yaml := `
name: my-plugin
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: my-skill
      path: skills/my-skill.md
      overrides:
        - my-plugin/my-skill
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected validation error for self-override")
	}
	for _, must := range []string{
		"bundle.skills[0].overrides[0]",
		`"my-plugin/my-skill"`,
		"declaring asset itself",
	} {
		if !strings.Contains(err.Error(), must) {
			t.Errorf("error = %q, missing %q", err.Error(), must)
		}
	}
}

// TestParseManifest_SlashCommand_RejectsSelfOverride is the slash-command
// counterpart to the skill self-override rejection.
func TestParseManifest_SlashCommand_RejectsSelfOverride(t *testing.T) {
	yaml := `
name: my-plugin
version: 1.0.0
transport: stdio
binary: t
bundle:
  slash_commands:
    - id: my-cmd
      path: c.md
      command: my-cmd
      overrides:
        - my-plugin/my-cmd
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected validation error for slash-command self-override")
	}
	if !strings.Contains(err.Error(), "bundle.slash_commands[0].overrides[0]") {
		t.Errorf("error = %q, missing slash_commands path", err.Error())
	}
}

// TestParseManifest_Skill_RejectsCrossPluginOverrideStillFine sanity-checks
// that the self-override rule does NOT reject legitimate cross-plugin
// override targets.
func TestParseManifest_Skill_RejectsCrossPluginOverrideStillFine(t *testing.T) {
	yaml := `
name: my-plugin
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: my-skill
      path: skills/my-skill.md
      overrides:
        - other-plugin/their-skill
`
	if _, err := ParseManifest([]byte(yaml)); err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
}

// TestParseManifest_Bundle_RejectsDuplicateSkillIDs ensures two skills
// with the same id in a single bundle are rejected. Without this rule
// the later entry would silently win at aggregation, masking a manifest
// authoring bug.
func TestParseManifest_Bundle_RejectsDuplicateSkillIDs(t *testing.T) {
	yaml := `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  skills:
    - id: dup
      path: a.md
    - id: dup
      path: b.md
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected validation error for duplicate skill ids")
	}
	for _, must := range []string{
		"bundle.skills[1].id",
		`"dup"`,
		"unique within a single bundle",
	} {
		if !strings.Contains(err.Error(), must) {
			t.Errorf("error = %q, missing %q", err.Error(), must)
		}
	}
}

// TestParseManifest_Bundle_RejectsDuplicateSlashCommandIDs covers the id
// uniqueness rule for slash commands.
func TestParseManifest_Bundle_RejectsDuplicateSlashCommandIDs(t *testing.T) {
	yaml := `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  slash_commands:
    - id: dup
      path: a.md
      command: cmd-a
    - id: dup
      path: b.md
      command: cmd-b
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected validation error for duplicate slash command ids")
	}
	if !strings.Contains(err.Error(), "bundle.slash_commands[1].id") {
		t.Errorf("error = %q, missing duplicate-id mention", err.Error())
	}
}

// TestParseManifest_Bundle_RejectsDuplicateSlashCommandTokens covers the
// command-token uniqueness rule. Two different ids with the same
// `command:` would race at install time, so we fail early.
func TestParseManifest_Bundle_RejectsDuplicateSlashCommandTokens(t *testing.T) {
	yaml := `
name: t
version: 1.0.0
transport: stdio
binary: t
bundle:
  slash_commands:
    - id: a
      path: a.md
      command: same-cmd
    - id: b
      path: b.md
      command: same-cmd
`
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected validation error for duplicate command tokens")
	}
	for _, must := range []string{
		"bundle.slash_commands[1].command",
		`"same-cmd"`,
		"command tokens must be unique",
	} {
		if !strings.Contains(err.Error(), must) {
			t.Errorf("error = %q, missing %q", err.Error(), must)
		}
	}
}

// equalStrSlice is a tiny helper used by the bundle tests; we avoid
// reflect.DeepEqual to keep error messages legible.
func equalStrSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func loginManifest(t *testing.T, value string) *Manifest {
	t.Helper()
	m, err := ParseManifest([]byte("name: login-probe\nversion: 1.0.0\ntransport: stdio\nbinary: run\ncomponents: {gates: {enabled: true}}\n" + value))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestParseManifest_ConsumesLoginName(t *testing.T) {
	for _, value := range []string{"", "false", "true", "null"} {
		t.Run("value="+value, func(t *testing.T) {
			field := ""
			if value != "" {
				field = "consumes_login_name: " + value
			}
			checkLoginField(t, loginManifest(t, field), value == "true")
		})
	}
	for _, bad := range []string{"maybe", "{}", "1", "[]"} {
		if _, err := ParseManifest([]byte("name: probe\nversion: 1.0.0\ntransport: stdio\nbinary: run\nbundle: {}\nconsumes_login_name: " + bad)); err == nil || !strings.Contains(err.Error(), "parsing plugin manifest") {
			t.Errorf("expected parse error for %s, got %v", bad, err)
		}
	}
}
