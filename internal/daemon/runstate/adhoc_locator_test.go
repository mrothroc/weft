package runstate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
)

// An ad hoc run admitted with a caller-minted opaque RunID must keep its retained
// session directory exactly one segment below <source>/.weft/run-sessions, while
// the RunID itself stays the authoritative identity. Composing the writer must not
// create any session directory.
func TestAdhocRunStateOpaqueRunIDCannotEscapeSessionDirectory(t *testing.T) {
	hashed := func(id string) string {
		sum := sha256.Sum256([]byte(id))
		return "r-" + hex.EncodeToString(sum[:])
	}
	for _, tc := range []struct{ id, segment string }{
		{"../../../outside-source", hashed("../../../outside-source")},
		{"a/b", hashed("a/b")},
		{`..\..\outside`, hashed(`..\..\outside`)},
		{"..", hashed("..")},
		{"/abs/run", hashed("/abs/run")},
		{"run-a", hashed("run-a")},
		{"0f8fad5b-d9cb-469f-a165-70867728950e", "0f8fad5b-d9cb-469f-a165-70867728950e"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			f := newAdhocFixtureForRun(t, tc.id)
			c, err := f.writer(t).ExecutionContext(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(f.g.SourceRoot, ".weft", "run-sessions")
			relative, err := filepath.Rel(root, c.SessionDirectory)
			if err != nil || relative != tc.segment || c.SessionDirectory != filepath.Join(root, tc.segment) {
				t.Fatalf("admitted ad hoc opaque run ID escaped retained session root: relative=%q err=%v", relative, err)
			}
			if c.Run.RunID != tc.id || f.g.Run.RunID != tc.id {
				t.Fatalf("locator replaced opaque identity: context=%q grant=%q", c.Run.RunID, f.g.Run.RunID)
			}
			if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("writer composition created retained session storage: %v", err)
			}
		})
	}
}

// The same opaque ID admitted again derives the same segment; distinct spellings
// (case, whitespace, Unicode composition) never share one.
func TestAdhocRunStateOpaqueLocatorIsDeterministicAndDistinct(t *testing.T) {
	seen := map[string]string{}
	segment := func(id string) string {
		c, err := newAdhocFixtureForRun(t, id).writer(t).ExecutionContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return filepath.Base(c.SessionDirectory)
	}
	for _, id := range []string{"run-a", "Run-A", "run-a ", "run-\u00e9", "run-e\u0301"} {
		first, again := segment(id), segment(id)
		if first != again {
			t.Fatalf("opaque ID %q derived %q then %q", id, first, again)
		}
		if prior, ok := seen[first]; ok {
			t.Fatalf("opaque IDs %q and %q share retained directory %q", prior, id, first)
		}
		seen[first] = id
	}
}

// A nonempty session context that is not the shared locator is refused when the
// writer is composed, before any mutation or native effect can consume it.
func TestRunStateRejectsForeignSessionContext(t *testing.T) {
	f := newAdhocFixtureForRun(t, "a/b")
	w := f.writer(t)
	c, err := w.ExecutionContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for name, directory := range map[string]string{
		"raw join":         filepath.Join(c.ScopeID, ".weft", "run-sessions", c.Run.RunID),
		"sibling prefix":   c.SessionDirectory + "x",
		"retained root":    filepath.Join(c.ScopeID, ".weft", "run-sessions"),
		"nested":           filepath.Join(c.SessionDirectory, "child"),
		"another run":      filepath.Join(c.ScopeID, ".weft", "run-sessions", "0f8fad5b-d9cb-469f-a165-70867728950e"),
		"outside source":   filepath.Join(filepath.Dir(c.ScopeID), filepath.Base(c.SessionDirectory)),
		"noncanonical dir": c.SessionDirectory + string(os.PathSeparator),
	} {
		foreign := c
		foreign.SessionDirectory = directory
		if _, err := NewWriter(f.s, foreign, w.authority, nil); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
			t.Fatalf("%s: RunState accepted a foreign session context: %v", name, err)
		}
	}
	if _, err := NewWriter(f.s, c, w.authority, nil); err != nil {
		t.Fatalf("canonical context refused: %v", err)
	}
	empty := c
	empty.SessionDirectory = ""
	if _, err := NewWriter(f.s, empty, w.authority, nil); err != nil {
		t.Fatalf("legacy context without retained sessions refused: %v", err)
	}
}

// Ad hoc composition validates the existing retained components physically and
// refuses a symlinked run-sessions root before exposing the locator.
func TestAdhocRunStateRefusesSymlinkedSessionRoot(t *testing.T) {
	f := newAdhocFixtureForRun(t, "a/b")
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, filepath.Join(f.g.SourceRoot, ".weft", "run-sessions")); err != nil {
		t.Fatal(err)
	}
	w, err := NewAdhocWriter(t.Context(), f.s, f.a, f.g, nil, executor.RunStateWorkflow{Name: "opaque", Version: "1", SHA256: "digest"}, nil)
	if !errors.Is(err, executor.ErrContinuityBindingMismatch) {
		t.Fatalf("symlinked retained root accepted: writer=%v err=%v", w != nil, err)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("outside tree changed: %v %v", entries, err)
	}
}
