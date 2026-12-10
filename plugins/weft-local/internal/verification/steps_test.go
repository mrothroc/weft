package verification

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestParseSteps_GoTest(t *testing.T) {
	ac := `**Structural:**
- File exists: internal/executor/quest.go

**Behavioral:**
- go test ./internal/executor/... -run TestFoo passes
- go vet ./internal/executor/... passes
`
	steps, err := ParseSteps(ac)
	if err != nil {
		t.Fatalf("ParseSteps: %v", err)
	}
	if len(steps) != 2 {
		t.Fatalf("expected 2 steps, got %d", len(steps))
	}
	if steps[0].Command != "go test ./internal/executor/... -run TestFoo" {
		t.Errorf("command = %q", steps[0].Command)
	}
	if steps[1].Command != "go vet ./internal/executor/..." {
		t.Errorf("command = %q", steps[1].Command)
	}
}

func TestParseSteps_FileExists(t *testing.T) {
	ac := `**Behavioral:**
- File exists: internal/executor/quest.go
`
	steps, err := ParseSteps(ac)
	if err != nil {
		t.Fatalf("ParseSteps: %v", err)
	}
	if len(steps) != 1 {
		t.Fatalf("expected 1 step, got %d", len(steps))
	}
	if steps[0].Command != "" {
		t.Errorf("expected description-only, got command %q", steps[0].Command)
	}
}

// TestParseSteps_NoBehavioral: sectioned input with no **Behavioral:** section is
// non-empty input yielding zero steps — state 3, not an empty-input state.
func TestParseSteps_NoBehavioral(t *testing.T) {
	ac := `**Structural:**
- File exists: internal/executor/quest.go
`
	steps, err := ParseSteps(ac)
	if !errors.Is(err, ErrNoCriteriaParsed) {
		t.Fatalf("errors.Is(err, ErrNoCriteriaParsed) = false; err = %v", err)
	}
	if len(steps) != 0 {
		t.Errorf("expected 0 steps, got %d", len(steps))
	}
}

func TestParseSteps_Empty(t *testing.T) {
	steps, err := ParseSteps("")
	if err != nil {
		t.Errorf("empty input err = %v, want nil (state 1)", err)
	}
	if steps != nil {
		t.Errorf("expected nil, got %d steps", len(steps))
	}
}

func TestParseSteps_DefaultTimeout(t *testing.T) {
	ac := `**Behavioral:**
- go test ./... passes
`
	steps, err := ParseSteps(ac)
	if err != nil {
		t.Fatalf("ParseSteps: %v", err)
	}
	if len(steps) != 1 {
		t.Fatalf("expected 1 step, got %d", len(steps))
	}
	if steps[0].Timeout != "2m0s" {
		t.Errorf("timeout = %q, want %q", steps[0].Timeout, "2m0s")
	}
	if steps[0].ExpectedExitCode != 0 {
		t.Errorf("exit code = %d, want 0", steps[0].ExpectedExitCode)
	}
}

// TestParseSteps_ThreeStates pins the empty/parsed/unparsed discrimination for
// ParseSteps in one run. State 3 (non-empty, zero behavioral steps) must be
// distinguishable from state 1 (empty input) by a non-nil error.
func TestParseSteps_ThreeStates(t *testing.T) {
	const numbered = "1. The gate refuses X.\n2. make check green."
	cases := []struct {
		name    string
		ac      string
		wantNil bool
		wantN   int
	}{
		{"state1 empty", "", true, 0},
		{"state1 whitespace", "   \n\t ", true, 0},
		{"state2 sectioned", "**Behavioral:**\n- go test ./... passes\n", true, 1},
		{"state3 numbered prose", numbered, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps, err := ParseSteps(tc.ac)
			if tc.wantNil {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				if len(steps) != tc.wantN {
					t.Fatalf("steps = %d, want %d", len(steps), tc.wantN)
				}
				return
			}
			if err == nil {
				t.Fatalf("err = nil, want a non-empty-but-unparsed error (state 3)")
			}
			if !errors.Is(err, ErrNoCriteriaParsed) {
				t.Fatalf("errors.Is(err, ErrNoCriteriaParsed) = false; err = %v", err)
			}
			if !strings.Contains(err.Error(), strconv.Itoa(len(numbered))) {
				t.Errorf("message does not name the byte count %d: %q", len(numbered), err.Error())
			}
		})
	}
}
