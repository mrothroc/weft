package design

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestAC7_ReservedTaskAlignmentIntentSurvives reads dimensions.go with a
// degenerate-read guard and asserts the reserved dimension's intent is intact.
func TestAC7_ReservedTaskAlignmentIntentSurvives(t *testing.T) {
	// Assert against the slice, not the source text.
	var found bool
	for _, d := range DesignDimensions {
		if d.Name == "Task Alignment" {
			found = true
			if d.Weight != 0.15 {
				t.Fatalf("Task Alignment weight = %v, want 0.15", d.Weight)
			}
		}
	}
	if !found {
		t.Fatal("Task Alignment is no longer in DesignDimensions")
	}

	_, file, _, ok := runtime.Caller(0)
	if !ok || file == "" {
		t.Fatal("cannot resolve this test's source path")
	}
	path := filepath.Join(filepath.Dir(file), "dimensions.go")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		t.Fatalf("%s is empty; refusing to treat a missing comment as present", path)
	}
	src := string(body)
	for _, phrase := range []string{"TaskAlignmentGate", "release AM"} {
		if !strings.Contains(src, phrase) {
			t.Fatalf("dimensions.go lost the reservation %q", phrase)
		}
	}
	if strings.Contains(src, "contributes full score") {
		t.Fatal("dimensions.go still claims Task Alignment contributes full score")
	}
}

// TestCoverageArm_EveryDimensionDeclaredOrReserved ranges DesignDimensions and
// requires each name to be declared by StructuralGate, declared by
// KBConstraintGate, or in the reserved allowlist whose only entry is Task
// Alignment. The declared sets are derived by CALLING the gates' declarer
// methods, not re-listed, so a change to the production list fails here.
func TestCoverageArm_EveryDimensionDeclaredOrReserved(t *testing.T) {
	reserved := map[string]bool{"Task Alignment": true}

	structural := setOf(NewStructuralGate().DeclaredCategories())
	kb := setOf(NewKBConstraintGate(nil).DeclaredCategories())

	for _, d := range DesignDimensions {
		switch {
		case structural[d.Name]:
		case kb[d.Name]:
		case reserved[d.Name]:
		default:
			t.Fatalf("dimension %q is neither declared by StructuralGate nor KBConstraintGate nor reserved", d.Name)
		}
	}

	// Constraint Coverage must come from the KBConstraintGate set, not the
	// allowlist.
	if reserved["Constraint Coverage"] {
		t.Fatal("Constraint Coverage is in the reserved allowlist; it must be declared by KBConstraintGate")
	}
	if !kb["Constraint Coverage"] {
		t.Fatal("Constraint Coverage is not declared by KBConstraintGate")
	}
}

func setOf(names []string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out
}
