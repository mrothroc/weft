package releasecode

import (
	"math"
	"path/filepath"
	"strings"
	"testing"
)

func completeEvidence() Evidence {
	return Evidence{Version: 1, Provider: Provider{ID: "provider", Source: "installed", Evaluator: "custom", EvaluatorVersion: "1", PolicyVersion: "1"}, ProjectID: "p", ReleaseID: "r", AttemptID: "a", Complete: true, Reason: "complete evaluation", Root: "/repository", Commit: strings.Repeat("a", 40), Declared: []string{"file.txt"}, Files: []File{{Path: "file.txt", Bytes: 0, SHA256: Hash(nil), ApplicableChecks: 1, CompletedChecks: 1}}}
}
func TestEvidenceRejectsUnusableContract(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Evidence)
	}{
		{"provider", func(e *Evidence) { e.ID = "" }}, {"tier", func(e *Evidence) { e.Source = "invented" }},
		{"evaluator", func(e *Evidence) { e.Evaluator = "" }}, {"policy_version", func(e *Evidence) { e.PolicyVersion = "" }},
		{"non_finite_score", func(e *Evidence) { e.Score = math.NaN() }},
		{"attempt", func(e *Evidence) { e.AttemptID = "" }}, {"empty_roster", func(e *Evidence) { e.Declared = nil; e.Files = nil }},
		{"hash", func(e *Evidence) { e.Files[0].SHA256 = "unknown" }}, {"partial", func(e *Evidence) { e.Files[0].CompletedChecks = 0 }},
		{"replacement", func(e *Evidence) { e.Files[0].Path = "other.txt" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := completeEvidence()
			tc.change(&e)
			if err := e.Validate("p", "r"); err == nil {
				t.Fatalf("invalid %s contract passed", tc.name)
			}
		})
	}
	if err := completeEvidence().Validate("p", "r"); err != nil {
		t.Fatal(err)
	}
}

func TestEvidenceSlashRelativePaths(t *testing.T) {
	for _, name := range []string{"outer/inner/file.txt", "../file.txt", "outer/../file.txt", "outer/inner/../../file.txt", "/file.txt", "outer//file.txt", "outer/./file.txt", ".", ".."} {
		t.Run(name, func(t *testing.T) {
			e := completeEvidence()
			e.Root = t.TempDir()
			e.Declared = []string{name}
			e.Files[0].Path = name
			err := e.Validate("p", "r")
			if name == "outer/inner/file.txt" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatalf("noncanonical slash path admitted: %q", name)
			}
		})
	}
	e := completeEvidence()
	e.Root = t.TempDir()
	e.Declared = []string{filepath.Join(e.Root, "outer", "inner", "file.txt")}
	e.Files[0].Path = "outer/inner/file.txt"
	if err := e.Validate("p", "r"); err != nil {
		t.Fatalf("native absolute declaration must match slash roster: %v", err)
	}
}
