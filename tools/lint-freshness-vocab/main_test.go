package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The self-tests run the guard against synthetic repository trees so its firing
// behaviour is proven without polluting the real tree, plus one guardrail test
// that scans the ACTUAL tree and asserts it is clean and non-vacuous.

// writeTree materializes files under a fresh temp root and returns that root.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, src := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const cleanAnchor = `package mcp

import "wefthq.dev/weft/internal/freshness"

type stalenessStatus struct{ freshness string }

func ok(s stalenessStatus) bool {
	return freshness.State(s.freshness) == freshness.StateStale
}
`

// baseline is a minimal non-vacuous tree: the canonical emitter anchor, a second
// importer, a clean non-importer, and the exempt vocabulary package (which
// legitimately holds the literal).
func baseline() map[string]string {
	return map[string]string{
		"internal/mcp/stale_binary.go": cleanAnchor,
		"internal/cli/other.go": "package other\n\nimport \"wefthq.dev/weft/internal/freshness\"\n\n" +
			"const m = freshness.ModeSource\n",
		"tools/tool.go":                 "package main\n\nfunc main() {}\n",
		"internal/freshness/reasons.go": "package freshness\n\nconst ReasonDirtyBuild = \"dirty_build\"\n",
		"internal/freshness/states.go":  "package freshness\n\nconst StateStale = \"stale\"\n",
	}
}

// runTree runs the guard with the REAL vocabulary against a synthetic tree.
func runTree(t *testing.T, files map[string]string) int {
	t.Helper()
	return runWith(writeTree(t, files), defaultVocabulary())
}

// --- rule 1: reason-code value census ---

// TestRule1RejectsBareReasonLiteral proves a bare reason-code literal outside
// internal/freshness is a violation even in a file that does NOT import the
// vocabulary.
func TestRule1RejectsBareReasonLiteral(t *testing.T) {
	files := baseline()
	files["internal/foo/bar.go"] = "package foo\n\nvar x = \"dirty_build\"\n"
	if code := runTree(t, files); code != 1 {
		t.Fatalf("bare reason literal in a non-importer must exit 1, got %d", code)
	}
}

// TestRule1IsNotExemptedByImport is the bypass this guard exists to close: a
// file that imports the vocabulary must STILL fail rule 1 on a bare reason
// literal that no rule-2 shape would catch (a plain package-level var).
func TestRule1IsNotExemptedByImport(t *testing.T) {
	files := baseline()
	files["internal/mcp/other.go"] = "package mcp\n\nimport \"wefthq.dev/weft/internal/freshness\"\n\n" +
		"var _ = freshness.StateCurrent\n\nvar leak = \"dirty_build\"\n"

	root := writeTree(t, files)
	res, err := scan(root, defaultVocabulary())
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	found := false
	for _, f := range res.findings {
		if f.rule == 1 && f.value == "dirty_build" {
			found = true
		}
	}
	if !found {
		t.Fatalf("rule 1 must fire on a bare reason literal in an importing file; got %+v", res.findings)
	}
}

// TestRule1RejectsEveryReasonValue proves the census covers EVERY vocabulary
// reason, so a reason added to the package without the guard following would
// still be caught.
func TestRule1RejectsEveryReasonValue(t *testing.T) {
	for _, r := range defaultVocabulary().reasons {
		t.Run(r, func(t *testing.T) {
			files := baseline()
			files["internal/foo/bar.go"] = "package foo\n\nvar x = " + quote(r) + "\n"
			root := writeTree(t, files)
			res, err := scan(root, defaultVocabulary())
			if err != nil {
				t.Fatalf("scan: %v", err)
			}
			if len(res.findings) == 0 {
				t.Fatalf("reason %q must fire rule 1", r)
			}
		})
	}
}

func quote(s string) string { return "\"" + s + "\"" }

// --- rule 2: importer field rule, one test per matched shape ---

func TestRule2Shapes(t *testing.T) {
	cases := map[string]string{
		"assignment to a freshness selector":           "func f(s *stalenessStatus) {\n\ts.freshness = \"unverifiable\"\n}\n",
		"composite-literal reason key":                 "func f() stalenessStatus {\n\treturn stalenessStatus{freshness: \"current\"}\n}\n",
		"equality comparison":                          "func f(s stalenessStatus) bool {\n\treturn s.freshness == \"stale\"\n}\n",
		"switch case clause":                           "func f(s stalenessStatus) int {\n\tswitch s.freshness {\n\tcase \"disabled\":\n\t\treturn 1\n\t}\n\treturn 0\n}\n",
		"argument to a typed emitter":                  "func f() int {\n\tfail := func(reason freshness.Reason) int { return 0 }\n\treturn fail(\"current\")\n}\n",
		"freshness selector at a later tuple position": "func f(s *stalenessStatus) int {\n\tvar n int\n\tn, s.freshness = 1, \"stale\"\n\treturn n\n}\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			files := baseline()
			files["internal/mcp/emitter.go"] = "package mcp\n\nimport \"wefthq.dev/weft/internal/freshness\"\n\ntype stalenessStatus struct{ freshness string }\n\n" + body
			root := writeTree(t, files)
			res, err := scan(root, defaultVocabulary())
			if err != nil {
				t.Fatalf("scan: %v", err)
			}
			found := false
			for _, f := range res.findings {
				if f.rule == 2 {
					found = true
				}
			}
			if !found {
				t.Fatalf("shape %q must fire rule 2; got %+v", name, res.findings)
			}
			if code := runWith(root, defaultVocabulary()); code != 1 {
				t.Fatalf("shape %q must exit 1, got %d", name, code)
			}
		})
	}
}

// TestRule2PairsTupleAssignmentPositions is the near-miss for tuple assignment:
// a literal assigned to a NON-freshness target must not fire merely because a
// freshness selector appears elsewhere on the left-hand side.
func TestRule2PairsTupleAssignmentPositions(t *testing.T) {
	files := baseline()
	files["internal/mcp/emitter.go"] = "package mcp\n\nimport \"wefthq.dev/weft/internal/freshness\"\n\n" +
		"type stalenessStatus struct{ freshness string }\n\n" +
		"func f(s *stalenessStatus) string {\n\tvar label string\n" +
		"\ts.freshness, label = string(freshness.StateStale), \"hello\"\n\treturn label\n}\n"
	if code := runTree(t, files); code != 0 {
		t.Fatalf("a literal assigned to a non-freshness tuple target must not fire, got exit %d", code)
	}
}

// TestRule2RequiresImport is the near-miss that keeps rule 2 precise: the SAME
// field names and values in a file that does NOT import the vocabulary must not
// fire (that is a gate EvaluationError / install plan, not a freshness value).
func TestRule2RequiresImport(t *testing.T) {
	files := baseline()
	files["internal/plugin/gates.go"] = "package plugin\n\n" +
		"type EvaluationError struct{ Reason string }\n\n" +
		"func f() EvaluationError {\n\treturn EvaluationError{Reason: \"provider_unavailable\"}\n}\n"
	if code := runTree(t, files); code != 0 {
		t.Fatalf("non-importer field literals must not fire, got exit %d", code)
	}
}

// TestDoesNotFireOnVocabularyReferences proves the intended form passes: a typed
// selector reference and a conversion of a typed constant are not literals.
func TestDoesNotFireOnVocabularyReferences(t *testing.T) {
	files := baseline()
	files["internal/mcp/ok.go"] = "package mcp\n\nimport \"wefthq.dev/weft/internal/freshness\"\n\n" +
		"func f(s *stalenessStatus) {\n" +
		"\ts.reason = string(freshness.ReasonDirtyBuild)\n" +
		"\ts.freshness = string(freshness.StateStale)\n" +
		"\tif s.freshness == string(freshness.StateUnverifiable) {\n\t\treturn\n\t}\n}\n"
	if code := runTree(t, files); code != 0 {
		t.Fatalf("vocabulary references must not fire, got exit %d", code)
	}
}

// TestDoesNotFireOnFreshnessJSONTag: the struct tag string "freshness" is not a
// wire value and must not fire.
func TestDoesNotFireOnFreshnessJSONTag(t *testing.T) {
	files := baseline()
	files["internal/mcp/wire.go"] = "package mcp\n\ntype env struct {\n\tFreshness string `json:\"freshness\"`\n}\n"
	if code := runTree(t, files); code != 0 {
		t.Fatalf("a json:\"freshness\" tag must not fire, got exit %d", code)
	}
}

// --- suppression and exclusions ---

func TestAllowTokenSuppresses(t *testing.T) {
	files := baseline()
	files["internal/foo/bar.go"] = "package foo\n\nvar x = \"dirty_build\" // weft:allow-freshness-vocab\n"
	if code := runTree(t, files); code != 0 {
		t.Fatalf("allow-token line must be suppressed, got exit %d", code)
	}
}

func TestSkipsExemptAndIgnoredFiles(t *testing.T) {
	files := baseline()
	files["internal/freshness/reasons.go"] = "package freshness\n\nconst ReasonDirtyBuild = \"dirty_build\"\n"
	files["internal/foo/legacy_test.go"] = "package foo\n\nvar x = \"dirty_build\"\n"
	files["internal/foo/gen.gen.go"] = "package foo\n\nvar x = \"dirty_build\"\n"
	files["vendor/dep/dep.go"] = "package dep\n\nvar x = \"dirty_build\"\n"
	files["internal/foo/testdata/x.go"] = "package x\n\nvar y = \"dirty_build\"\n"
	files[".hidden/y.go"] = "package y\n\nvar y = \"dirty_build\"\n"
	if code := runTree(t, files); code != 0 {
		t.Fatalf("exempt/ignored files must not fire, got exit %d", code)
	}
}

// --- fail-closed arms ---

func TestFailClosedZeroFiles(t *testing.T) {
	if code := runTree(t, map[string]string{"README.md": "# nothing\n"}); code != 2 {
		t.Fatalf("a tree with no .go files must exit 2, got %d", code)
	}
}

func TestFailClosedNoImporters(t *testing.T) {
	files := baseline()
	delete(files, "internal/mcp/stale_binary.go")
	delete(files, "internal/cli/other.go")
	if code := runTree(t, files); code != 2 {
		t.Fatalf("a tree with no freshness importer must exit 2, got %d", code)
	}
}

func TestFailClosedMissingAnchor(t *testing.T) {
	files := baseline()
	files["internal/mcp/other_anchor.go"] = files["internal/mcp/stale_binary.go"]
	delete(files, "internal/mcp/stale_binary.go")
	if code := runTree(t, files); code != 2 {
		t.Fatalf("a tree missing the canonical anchor must exit 2, got %d", code)
	}
}

func TestFailClosedEmptyEnumerator(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    vocabulary
	}{
		{"no states", vocabulary{reasons: []string{"dirty_build"}}},
		{"no reasons", vocabulary{states: []string{"stale"}}},
		{"no modes", vocabulary{reasons: []string{"x"}, states: []string{"stale"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if code := runWith(writeTree(t, baseline()), tc.v); code != 2 {
				t.Fatalf("an empty enumerator must exit 2, got %d", code)
			}
		})
	}
}

// --- clean tree and the real-tree guardrail ---

func TestPassesOnCleanTree(t *testing.T) {
	if code := runTree(t, baseline()); code != 0 {
		t.Fatalf("clean tree must exit 0, got %d", code)
	}
}

// TestRealTreePasses scans the ACTUAL repository and asserts it is clean AND
// non-vacuous, so `go test` alone proves the committed producers carry no bare
// freshness literal.
func TestRealTreePasses(t *testing.T) {
	root := repoRoot(t)
	vocab := defaultVocabulary()
	res, err := scan(root, vocab)
	if err != nil {
		t.Fatalf("scan(real): %v", err)
	}
	if res.filesScanned == 0 || res.importers == 0 || !res.anchorScanned {
		t.Fatalf("real tree scan is degenerate: files=%d importers=%d anchor=%t",
			res.filesScanned, res.importers, res.anchorScanned)
	}
	if len(res.findings) != 0 {
		t.Fatalf("real tree must carry no bare freshness literal, got %+v", res.findings)
	}
	if code := run(root); code != 0 {
		t.Fatalf("run(real) must exit 0, got %d", code)
	}
}

func TestVocabularyCompleteRejectsPartial(t *testing.T) {
	if err := vocabularyComplete(defaultVocabulary()); err != nil {
		t.Fatalf("the real vocabulary must be complete: %v", err)
	}
}

// repoRoot walks up from the test's working directory until it finds go.mod.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate repo root (no go.mod found walking up)")
		}
		dir = parent
	}
}
