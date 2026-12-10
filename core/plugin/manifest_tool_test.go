package plugin

import (
	"strings"
	"testing"
)

// baseManifest returns a minimal valid manifest YAML with tools appended.
func baseManifest(toolsYAML string) string {
	return `name: test-plugin
version: 1.0.0
description: test
transport: stdio
binary: test-bin
components:
  storage:
    enabled: true
` + toolsYAML
}

func TestParseToolDeclarations(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: tasks
    description: "Task management"
    actions:
      - list
      - create
      - delete
    schema: schemas/tasks.json
  - name: projects
    description: "Project management"
    actions:
      - list
      - get
    schema: schemas/projects.json
  - name: releases
    description: "Release management"
    actions:
      - list
      - create
      - update
      - review
    schema: schemas/releases.json
`)
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest failed: %v", err)
	}
	if len(m.Tools) != 3 {
		t.Fatalf("expected 3 tools, got %d", len(m.Tools))
	}
	// Verify first tool.
	if m.Tools[0].Name != "tasks" {
		t.Errorf("expected tool name 'tasks', got %q", m.Tools[0].Name)
	}
	if len(m.Tools[0].Actions) != 3 {
		t.Errorf("expected 3 actions for tasks, got %d", len(m.Tools[0].Actions))
	}
	if m.Tools[0].Schema != "schemas/tasks.json" {
		t.Errorf("expected schema 'schemas/tasks.json', got %q", m.Tools[0].Schema)
	}
	// Verify second tool.
	if m.Tools[1].Name != "projects" {
		t.Errorf("expected tool name 'projects', got %q", m.Tools[1].Name)
	}
	// Verify third tool.
	if m.Tools[2].Name != "releases" {
		t.Errorf("expected tool name 'releases', got %q", m.Tools[2].Name)
	}
	if len(m.Tools[2].Actions) != 4 {
		t.Errorf("expected 4 actions for releases, got %d", len(m.Tools[2].Actions))
	}
}

func TestParseToolDeclarations_NoSchema(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: utils
    description: "Utility tool"
    actions:
      - run
`)
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest failed: %v", err)
	}
	if m.Tools[0].Schema != "" {
		t.Errorf("expected empty schema, got %q", m.Tools[0].Schema)
	}
}

func TestParseToolDeclarations_NoDescription(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: utils
    actions:
      - run
`)
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest should accept tools without description: %v", err)
	}
	if m.Tools[0].Description != "" {
		t.Errorf("expected empty description, got %q", m.Tools[0].Description)
	}
}

func TestParseInvalidToolName_Empty(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: ""
    actions:
      - list
`)
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for empty tool name")
	}
	if !strings.Contains(err.Error(), "name is required") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParseInvalidToolName_Pattern(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: "My Tool"
    actions:
      - list
`)
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for invalid tool name pattern")
	}
	if !strings.Contains(err.Error(), "must match pattern") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParseInvalidToolName_Uppercase(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: "Tasks"
    actions:
      - list
`)
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for uppercase tool name")
	}
}

func TestParseInvalidDuplicateToolNames(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: tasks
    actions:
      - list
  - name: tasks
    actions:
      - create
`)
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for duplicate tool names")
	}
	if !strings.Contains(err.Error(), "duplicate tool name") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParseInvalidNoActions(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: tasks
    actions: []
`)
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for empty actions list")
	}
	if !strings.Contains(err.Error(), "at least one action") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParseInvalidEmptyAction(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: tasks
    actions:
      - ""
`)
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for empty action name")
	}
	if !strings.Contains(err.Error(), "must not be empty") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParseInvalidActionPattern(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: tasks
    actions:
      - "1bad"
`)
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for invalid action pattern")
	}
	if !strings.Contains(err.Error(), "must match pattern") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParseInvalidActionPattern_Hyphen(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: tasks
    actions:
      - "list-all"
`)
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for action with hyphens (only underscores allowed)")
	}
}

func TestParseInvalidDuplicateActions(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: tasks
    actions:
      - list
      - create
      - list
`)
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for duplicate actions")
	}
	if !strings.Contains(err.Error(), "duplicate action") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParseInvalidSchemaExtension(t *testing.T) {
	yaml := baseManifest(`
tools:
  - name: tasks
    actions:
      - list
    schema: schemas/tasks.yaml
`)
	_, err := ParseManifest([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for non-.json schema path")
	}
	if !strings.Contains(err.Error(), "must end in .json") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParseInvalidBadYAML(t *testing.T) {
	_, err := ParseManifest([]byte(`{{{not valid yaml`))
	if err == nil {
		t.Fatal("expected error for invalid YAML")
	}
}

func TestParseToolDeclarations_ValidActions(t *testing.T) {
	// Test various valid action name patterns.
	yaml := baseManifest(`
tools:
  - name: tasks
    actions:
      - list
      - get_by_id
      - log_progress
      - a123
`)
	m, err := ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseManifest failed for valid actions: %v", err)
	}
	if len(m.Tools[0].Actions) != 4 {
		t.Errorf("expected 4 actions, got %d", len(m.Tools[0].Actions))
	}
}
