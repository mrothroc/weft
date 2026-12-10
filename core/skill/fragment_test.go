package skill

import (
	"testing"
)

func TestParseSkillFragment_WithFrontmatter(t *testing.T) {
	input := []byte(`---
name: weft-local
description: local project management tools
priority: 50
---

# weft-local: Tools

This is the skill body.
`)

	frag, err := ParseSkillFragment(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if frag.Name != "weft-local" {
		t.Errorf("Name = %q, want %q", frag.Name, "weft-local")
	}
	if frag.Description != "local project management tools" {
		t.Errorf("Description = %q, want %q", frag.Description, "local project management tools")
	}
	if frag.Priority != 50 {
		t.Errorf("Priority = %d, want %d", frag.Priority, 50)
	}
	wantBody := "\n# weft-local: Tools\n\nThis is the skill body.\n"
	if frag.Content != wantBody {
		t.Errorf("Content = %q, want %q", frag.Content, wantBody)
	}
}

func TestParseSkillFragment_NoFrontmatter(t *testing.T) {
	input := []byte(`# weft-local: Tools

This is the entire content.
`)

	frag, err := ParseSkillFragment(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if frag.Name != "" {
		t.Errorf("Name = %q, want empty", frag.Name)
	}
	if frag.Description != "" {
		t.Errorf("Description = %q, want empty", frag.Description)
	}
	if frag.Priority != 50 {
		t.Errorf("Priority = %d, want default %d", frag.Priority, 50)
	}
	wantBody := "# weft-local: Tools\n\nThis is the entire content.\n"
	if frag.Content != wantBody {
		t.Errorf("Content = %q, want %q", frag.Content, wantBody)
	}
}

func TestParseSkillFragment_DefaultPriority(t *testing.T) {
	input := []byte(`---
name: my-plugin
---

Body here.
`)

	frag, err := ParseSkillFragment(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if frag.Priority != 50 {
		t.Errorf("Priority = %d, want default %d", frag.Priority, 50)
	}
	if frag.Name != "my-plugin" {
		t.Errorf("Name = %q, want %q", frag.Name, "my-plugin")
	}
}

func TestParseSkillFragment_InvalidYAML(t *testing.T) {
	input := []byte(`---
name: [invalid yaml
  broken: {
---

Body here.
`)

	_, err := ParseSkillFragment(input)
	if err == nil {
		t.Fatal("expected error for invalid YAML frontmatter, got nil")
	}
}

func TestParseSkillFragment_EmptyInput(t *testing.T) {
	frag, err := ParseSkillFragment([]byte(""))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if frag.Priority != 50 {
		t.Errorf("Priority = %d, want default %d", frag.Priority, 50)
	}
	if frag.Content != "" {
		t.Errorf("Content = %q, want empty", frag.Content)
	}
}

func TestParseSkillFragment_FrontmatterOnly(t *testing.T) {
	input := []byte(`---
name: metadata-only
description: has no body
priority: 10
---
`)

	frag, err := ParseSkillFragment(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if frag.Name != "metadata-only" {
		t.Errorf("Name = %q, want %q", frag.Name, "metadata-only")
	}
	if frag.Content != "" {
		t.Errorf("Content = %q, want empty", frag.Content)
	}
}

func TestParseSkillFragment_CustomPriority(t *testing.T) {
	input := []byte(`---
name: core-base
priority: 0
---

Core base skill content.
`)

	frag, err := ParseSkillFragment(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if frag.Priority != 0 {
		t.Errorf("Priority = %d, want %d", frag.Priority, 0)
	}
}

func TestParseSkillFragment_DashesInBody(t *testing.T) {
	// Ensure --- in the body (not at line start after frontmatter) doesn't confuse the parser
	input := []byte(`---
name: test
---

Some content.

---

More content after horizontal rule.
`)

	frag, err := ParseSkillFragment(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if frag.Name != "test" {
		t.Errorf("Name = %q, want %q", frag.Name, "test")
	}
	want := "\nSome content.\n\n---\n\nMore content after horizontal rule.\n"
	if frag.Content != want {
		t.Errorf("Content = %q, want %q", frag.Content, want)
	}
}

func TestParseSkillFragment_NoPriorityFieldUsesDefault(t *testing.T) {
	// prioritySet should be false when priority is not in frontmatter
	input := []byte(`---
name: no-priority
description: test
---

Content.
`)

	frag, err := ParseSkillFragment(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if frag.Priority != 50 {
		t.Errorf("Priority = %d, want default %d", frag.Priority, 50)
	}
}
