package skill

import (
	"strings"
	"testing"
)

func TestBaseSkillContent_NonEmpty(t *testing.T) {
	if len(BaseSkillContent) == 0 {
		t.Fatal("BaseSkillContent is empty; embed failed")
	}
}

func TestBaseSkillContent_ParsesAsFragment(t *testing.T) {
	frag, err := ParseSkillFragment(BaseSkillContent)
	if err != nil {
		t.Fatalf("ParseSkillFragment(BaseSkillContent): %v", err)
	}

	if frag.Name != "core" {
		t.Errorf("Name = %q, want %q", frag.Name, "core")
	}

	if frag.Description == "" {
		t.Error("Description is empty")
	}

	if frag.Priority != 0 {
		t.Errorf("Priority = %d, want 0", frag.Priority)
	}

	if frag.Content == "" {
		t.Error("Content body is empty")
	}
}

func TestBaseSkillContent_ContainsRequiredTerms(t *testing.T) {
	content := string(BaseSkillContent)

	for _, term := range []string{"weft", "quest", "output"} {
		if !strings.Contains(strings.ToLower(content), term) {
			t.Errorf("BaseSkillContent does not contain %q", term)
		}
	}
}
