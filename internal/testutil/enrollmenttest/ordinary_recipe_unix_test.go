//go:build unix

package enrollmenttest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOrdinaryRecipe(t *testing.T) {
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	const name = authorityPath + "continuity.go"
	const anchor = "func (w *Continuity) boundary(stage string) error {"
	original, err := ReadFixtureFile(filepath.Join(repo, name))
	if err != nil {
		t.Fatal(err)
	}
	offset := strings.Index(string(original), anchor)
	if offset < 0 {
		t.Fatal("missing original anchor")
	}
	line := sourceLine(string(original), offset)
	for _, tc := range []struct {
		name, replacement string
		matches           int
	}{
		{"missing", "func (w *Continuity) boundaryMutated(stage string) error {", 0},
		{"ambiguous", anchor + "\n" + anchor, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutant := filepath.Join(t.TempDir(), "continuity.go")
			raw := strings.Replace(string(original), anchor, tc.replacement, 1)
			if raw == string(original) {
				t.Fatal("mutant did not change the source")
			}
			if err := os.WriteFile(mutant, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			_, err := buildOrdinaryRecipe(t, repo, map[string]string{filepath.Join(repo, name): mutant}, func(map[string][]byte, *mutationProof) (string, error) {
				calls++
				return "fixture", nil
			})
			if err == nil || calls != 0 {
				t.Fatalf("invalid recipe reached compile: calls=%d err=%v", calls, err)
			}
			want := fmt.Sprintf("enrollment overlay anchor mismatch: recipe=%q fault=%q file=%q anchor=%q matches=%d (want 1)\n  expected %s:%d: %q", ordinaryRecipe, ContinuityCrash, name, anchor, tc.matches, name, line, anchor)
			if tc.matches == 0 {
				lines := strings.Split(raw, "\n")
				for i := line - 1; i <= line+1; i++ {
					want += fmt.Sprintf("\n  nearest %s:%d: %q", mutant, i, lines[i-1])
				}
			} else {
				for i := line; i <= line+1; i++ {
					want += fmt.Sprintf("\n  matched %s:%d: %q", mutant, i, anchor)
				}
			}
			if err.Error() != want {
				t.Fatalf("anchor diagnostic\n got: %v\nwant: %s", err, want)
			}
		})
	}
	t.Run("dump_opt_in", func(t *testing.T) {
		directory := t.TempDir()
		if err := os.Chmod(directory, 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(ordinaryDumpEnv, directory)
		if err := os.Unsetenv(ordinaryDumpEnv); err != nil {
			t.Fatal(err)
		}
		compile := func(changes map[string][]byte, _ *mutationProof) (string, error) {
			if !strings.Contains(string(changes[name]), "enrollmentFaultCount") {
				t.Fatal("ordinary recipe did not reach compile")
			}
			return "fixture", nil
		}
		if path, err := buildOrdinaryRecipe(t, repo, nil, compile); err != nil || path != "fixture" {
			t.Fatalf("valid recipe: %q %v", path, err)
		}
		entries, err := os.ReadDir(directory)
		if err != nil || len(entries) != 0 {
			t.Fatalf("unset dump wrote %v: %v", entries, err)
		}
		t.Setenv(ordinaryDumpEnv, directory)
		if _, err := buildOrdinaryRecipe(t, repo, nil, compile); err != nil {
			t.Fatal(err)
		}
		entries, err = os.ReadDir(directory)
		if err != nil || len(entries) != 1 {
			t.Fatalf("opt-in dump entries=%v: %v", entries, err)
		}
		dump := filepath.Join(directory, entries[0].Name())
		generated, err := ReadFixtureFile(filepath.Join(dump, "sources", name))
		if err != nil || !strings.Contains(string(generated), "enrollmentFaultCount") {
			t.Fatalf("generated source missing: %v", err)
		}
		edits, err := ReadFixtureFile(filepath.Join(dump, "anchor-diffs.json"))
		if err != nil || !strings.Contains(string(edits), anchor) {
			t.Fatalf("anchor evidence missing: %v", err)
		}
		protected := filepath.Join(directory, ".weft")
		if err := os.Mkdir(protected, 0700); err != nil {
			t.Fatal(err)
		}
		for _, unsafe := range []string{repo, protected} {
			if err := dumpOrdinaryRecipe(repo, unsafe, nil, nil); err == nil {
				t.Fatalf("accepted dump destination %s", unsafe)
			}
		}
	})
}
