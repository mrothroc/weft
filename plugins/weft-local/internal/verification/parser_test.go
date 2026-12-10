package verification

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestParser_AllThreeSections(t *testing.T) {
	ac := "**Structural:**\n- File exists: internal/executor/quest.go\n- File exists: specs/executor/schema.json\n- Package declaration: package executor\n\n**No-stub:**\n- No TODO comments in hydrator.go\n- Quest has at least 7 fields\n\n**Behavioral:**\n- go vet ./internal/executor/... passes\n- go test ./internal/executor/... -run TestFoo passes\n- A test round-trips through json.Marshal"

	parsed, err := ParseAcceptanceCriteria(ac)
	if err != nil {
		t.Fatalf("ParseAcceptanceCriteria: %v", err)
	}
	if len(parsed.Structural) != 3 {
		t.Errorf("Structural count = %d, want 3", len(parsed.Structural))
	}
	if len(parsed.NoStub) != 2 {
		t.Errorf("NoStub count = %d, want 2", len(parsed.NoStub))
	}
	if len(parsed.Behavioral) != 3 {
		t.Errorf("Behavioral count = %d, want 3", len(parsed.Behavioral))
	}
}

func TestParser_FileExists(t *testing.T) {
	ac := "**Structural:**\n- File exists: internal/executor/quest.go"
	parsed, err := ParseAcceptanceCriteria(ac)
	if err != nil {
		t.Fatalf("ParseAcceptanceCriteria: %v", err)
	}
	if len(parsed.Structural) != 1 {
		t.Fatalf("Structural count = %d, want 1", len(parsed.Structural))
	}
	if parsed.Structural[0].Type != "file_exists" {
		t.Errorf("Type = %q, want file_exists", parsed.Structural[0].Type)
	}
	if parsed.Structural[0].Target != "internal/executor/quest.go" {
		t.Errorf("Target = %q", parsed.Structural[0].Target)
	}
}

func TestParser_GoTestCommand(t *testing.T) {
	ac := "**Behavioral:**\n- go test ./internal/executor/... -run TestFoo passes"
	parsed, err := ParseAcceptanceCriteria(ac)
	if err != nil {
		t.Fatalf("ParseAcceptanceCriteria: %v", err)
	}
	if len(parsed.Behavioral) != 1 {
		t.Fatalf("Behavioral count = %d, want 1", len(parsed.Behavioral))
	}
	if parsed.Behavioral[0].Command != "go test ./internal/executor/... -run TestFoo" {
		t.Errorf("Command = %q", parsed.Behavioral[0].Command)
	}
	if parsed.Behavioral[0].ExpectedExitCode != 0 {
		t.Errorf("ExpectedExitCode = %d, want 0", parsed.Behavioral[0].ExpectedExitCode)
	}
}

func TestParser_NoTODOCheck(t *testing.T) {
	ac := "**No-stub:**\n- No TODO comments in hydrator.go"
	parsed, err := ParseAcceptanceCriteria(ac)
	if err != nil {
		t.Fatalf("ParseAcceptanceCriteria: %v", err)
	}
	if len(parsed.NoStub) != 1 {
		t.Fatalf("NoStub count = %d, want 1", len(parsed.NoStub))
	}
	if parsed.NoStub[0].File != "hydrator.go" {
		t.Errorf("File = %q, want hydrator.go", parsed.NoStub[0].File)
	}
	if parsed.NoStub[0].Pattern != "TODO" {
		t.Errorf("Pattern = %q, want TODO", parsed.NoStub[0].Pattern)
	}
}

func TestParser_EmptyAC(t *testing.T) {
	parsed, err := ParseAcceptanceCriteria("")
	if err != nil {
		t.Fatalf("ParseAcceptanceCriteria: %v", err)
	}
	if len(parsed.Structural) != 0 || len(parsed.NoStub) != 0 || len(parsed.Behavioral) != 0 {
		t.Error("expected all empty for empty AC")
	}
}

func TestParser_DescriptionOnlyBehavioral(t *testing.T) {
	ac := "**Behavioral:**\n- A test round-trips through json.Marshal"
	parsed, err := ParseAcceptanceCriteria(ac)
	if err != nil {
		t.Fatalf("ParseAcceptanceCriteria: %v", err)
	}
	if len(parsed.Behavioral) != 1 {
		t.Fatalf("Behavioral count = %d, want 1", len(parsed.Behavioral))
	}
	if parsed.Behavioral[0].Command != "" {
		t.Errorf("Command should be empty, got %q", parsed.Behavioral[0].Command)
	}
}

func TestParser_GoVetCommand(t *testing.T) {
	ac := "**Behavioral:**\n- go vet ./internal/executor/... passes"
	parsed, err := ParseAcceptanceCriteria(ac)
	if err != nil {
		t.Fatalf("ParseAcceptanceCriteria: %v", err)
	}
	if len(parsed.Behavioral) != 1 {
		t.Fatalf("Behavioral count = %d, want 1", len(parsed.Behavioral))
	}
	if parsed.Behavioral[0].Command != "go vet ./internal/executor/..." {
		t.Errorf("Command = %q", parsed.Behavioral[0].Command)
	}
}

// TestParser_ThreeStates pins the empty/parsed/unparsed discrimination in a
// single run. State 3 (non-empty input, nothing parsed) must be
// distinguishable from state 1 (empty input) at the call boundary; a zero-item
// result with a nil error is the defect this guards.
func TestParser_ThreeStates(t *testing.T) {
	const numbered = "1. The gate refuses X.\n2. make check green."
	cases := []struct {
		name    string
		ac      string
		wantNil bool // want a nil error
		wantN   int  // want total parsed items (only meaningful when wantNil)
	}{
		{"state1 empty", "", true, 0},
		{"state1 whitespace", "   \n\t ", true, 0},
		{"state2 sectioned", "**Structural:**\n- File exists: internal/executor/quest.go\n- File exists: specs/executor/schema.json\n- Package declaration: package executor\n\n**No-stub:**\n- No TODO comments in hydrator.go\n- Quest has at least 7 fields\n\n**Behavioral:**\n- go vet ./internal/executor/... passes\n- go test ./internal/executor/... -run TestFoo passes\n- A test round-trips through json.Marshal", true, 8},
		{"state3 numbered prose", numbered, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := ParseAcceptanceCriteria(tc.ac)
			if tc.wantNil {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				if parsed == nil {
					t.Fatal("parsed = nil, want non-nil")
				}
				got := len(parsed.Structural) + len(parsed.NoStub) + len(parsed.Behavioral)
				if got != tc.wantN {
					t.Fatalf("items = %d, want %d", got, tc.wantN)
				}
				return
			}
			if err == nil {
				t.Fatalf("err = nil, want a non-empty-but-unparsed error (state 3)")
			}
			if !errors.Is(err, ErrNoCriteriaParsed) {
				t.Fatalf("errors.Is(err, ErrNoCriteriaParsed) = false; err = %v", err)
			}
			if parsed != nil {
				t.Errorf("parsed = %+v, want nil alongside the state-3 error", parsed)
			}
			if !strings.Contains(err.Error(), strconv.Itoa(len(numbered))) {
				t.Errorf("message does not name the byte count %d: %q", len(numbered), err.Error())
			}
		})
	}
}
