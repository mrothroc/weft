package main

import (
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeID is an intentionally SYNTHETIC 18-digit value (sequential digits) — it
// is NOT a real weft work-item ID. It is built at run time so this file holds
// no long digit literal for the whole-tree ID rule to report.
var fakeID = strings.Repeat("123456789", 2)

func writeGo(t *testing.T, src string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "x.go")
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeFile(t *testing.T, root, rel, src string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFlagsIDInLineComment(t *testing.T) {
	p := writeGo(t, "package x\n// historical note "+fakeID+" here\nvar v = 1\n")
	vs, err := scanFileComments(token.NewFileSet(), p)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 {
		t.Fatalf("want 1 violation for a comment with an 18-digit id, got %d", len(vs))
	}
}

func TestFlagsIDInBlockComment(t *testing.T) {
	p := writeGo(t, "package x\n/* see "+fakeID+" */\nvar v = 1\n")
	vs, _ := scanFileComments(token.NewFileSet(), p)
	if len(vs) != 1 {
		t.Fatalf("want 1 violation in a block comment, got %d", len(vs))
	}
}

func TestIgnoresIDInCodeAndStrings(t *testing.T) {
	// An 18-digit run in a string literal and an int const — neither is a
	// comment, so the guard must NOT fire (string IDs are load-bearing data).
	p := writeGo(t, "package x\nvar id = \""+fakeID+"\"\nconst n = "+fakeID+"\n")
	vs, _ := scanFileComments(token.NewFileSet(), p)
	if len(vs) != 0 {
		t.Fatalf("code/string ids must not be flagged, got %d", len(vs))
	}
}

func TestIgnoresShortNumbers(t *testing.T) {
	p := writeGo(t, "package x\n// version 12345 fixed on 2026-06-09\nvar v = 1\n")
	vs, _ := scanFileComments(token.NewFileSet(), p)
	if len(vs) != 0 {
		t.Fatalf("short numbers and dates must not be flagged, got %d", len(vs))
	}
}

func TestAllowTokenSuppresses(t *testing.T) {
	p := writeGo(t, "package x\n// load-bearing "+fakeID+" weft:allow-long-id\nvar v = 1\n")
	vs, _ := scanFileComments(token.NewFileSet(), p)
	if len(vs) != 0 {
		t.Fatalf("allow token must suppress the finding, got %d", len(vs))
	}
}

// --- internal-term rule (Go comments only) ---

func TestFlagsInternalTermACClass(t *testing.T) {
	p := writeGo(t, "package x\n// verification — widened-veto AC class (b).\nvar v = 1\n")
	vs, _ := scanFileComments(token.NewFileSet(), p)
	if len(vs) != 1 {
		t.Fatalf("want 1 violation for \"AC class\" jargon, got %d", len(vs))
	}
}

func TestFlagsInternalTermWave(t *testing.T) {
	p := writeGo(t, "package x\n// landed in Wave 3 of the burndown\nvar v = 1\n")
	vs, _ := scanFileComments(token.NewFileSet(), p)
	if len(vs) != 1 {
		t.Fatalf("want 1 violation for \"Wave N\" marker, got %d", len(vs))
	}
}

func TestFlagsInternalTermTrackName(t *testing.T) {
	p := writeGo(t, "package x\n// shipped under python-executor-track2\nvar v = 1\n")
	vs, _ := scanFileComments(token.NewFileSet(), p)
	if len(vs) != 1 {
		t.Fatalf("want 1 violation for \"<name>-trackN\" work-train name, got %d", len(vs))
	}
}

func TestFlagsInternalTermWefthqEmail(t *testing.T) {
	p := writeGo(t, "package x\n// reported by dev@wefthq.com\nvar v = 1\n")
	vs, _ := scanFileComments(token.NewFileSet(), p)
	if len(vs) != 1 {
		t.Fatalf("want 1 violation for an internal @wefthq email, got %d", len(vs))
	}
}

func TestInternalTermAllowTokenSuppresses(t *testing.T) {
	p := writeGo(t, "package x\n// AC class reference weft:allow-long-id\nvar v = 1\n")
	vs, _ := scanFileComments(token.NewFileSet(), p)
	if len(vs) != 0 {
		t.Fatalf("allow token must suppress an internal-term finding, got %d", len(vs))
	}
}

// TestInternalTermsIgnoreLegitProductVocabulary pins the false-positive-free
// contract: bare product versions and the domain word "train" are NOT flagged
// (weft's product is release-train/label management, so "train" is legitimate).
func TestInternalTermsIgnoreLegitProductVocabulary(t *testing.T) {
	p := writeGo(t, "package x\n// v10.0 release train phase ordering; see train: label semantics\nvar v = 1\n")
	vs, _ := scanFileComments(token.NewFileSet(), p)
	if len(vs) != 0 {
		t.Fatalf("legitimate product version/train vocabulary must not be flagged, got %d", len(vs))
	}
}

// TestInternalTermRuleIsGoCommentOnly proves the internal-term rule does NOT
// apply to scoped non-Go provenance files (plan docs legitimately discuss
// "AC class"/"Wave N"); only the digit rule applies there.
func TestInternalTermRuleIsGoCommentOnly(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "Makefile", "# AC class (b) and Wave 3 note, no digits here\n")
	writeFile(t, root, filepath.Join("docs", "plans", "x.md"), "Wave 3 closes AC class (a).\n")
	vs, err := scanScopedTextFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 0 {
		t.Fatalf("internal-term rule must not fire on non-Go scoped files, got %d", len(vs))
	}
}

// TestLintToolOwnSourceExemptsInternalTermsKeepsDigits proves the gate exempts
// its OWN source from the internal-term rule (it defines those patterns) while
// the digit rule still fires there — so a real ID leak in the tool isn't missed.
func TestLintToolOwnSourceExemptsInternalTermsKeepsDigits(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tools", "lint-comment-id-leak")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Comment carries internal-term vocabulary (must be exempt here) AND an
	// 18-digit id (the digit rule must still fire) — expect exactly 1.
	p := filepath.Join(dir, "main.go")
	if err := os.WriteFile(p, []byte("package x\n// defines AC class and Wave 3 patterns; historical id "+fakeID+"\nvar v = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	vs, _ := scanFileComments(token.NewFileSet(), p)
	if len(vs) != 1 {
		t.Fatalf("own source: internal-term rule exempt but digit rule must still fire; want 1, got %d", len(vs))
	}
}

func TestLintToolOwnSourceNoInternalTermFalsePositive(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tools", "lint-comment-id-leak")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "main_test.go")
	if err := os.WriteFile(p, []byte("package x\n// describes AC class / Wave 3 / name-track2 patterns, no digits\nvar v = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	vs, _ := scanFileComments(token.NewFileSet(), p)
	if len(vs) != 0 {
		t.Fatalf("own source must not self-flag internal-term vocabulary, got %d", len(vs))
	}
}

func TestScanScopedTextFilesFlagsMakefile(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "Makefile", "# historical task "+fakeID+"\n")

	vs, err := scanScopedTextFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 {
		t.Fatalf("want 1 Makefile violation, got %d", len(vs))
	}
}

func TestScanScopedTextFilesFlagsInternalScripts(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, filepath.Join("internal", "scripts", "offender"), "# task "+fakeID+"\n")

	vs, err := scanScopedTextFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 {
		t.Fatalf("want 1 internal/scripts violation, got %d", len(vs))
	}
}

func TestScanScopedTextFilesAllowTokenSuppresses(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "Makefile", "# load-bearing "+fakeID+" weft:allow-long-id\n")

	vs, err := scanScopedTextFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 0 {
		t.Fatalf("allow token must suppress scoped text finding, got %d", len(vs))
	}
}

func TestScanScopedTextFilesIgnoresShortNumbers(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "Makefile", "# version 12345 fixed on 2026-06-09\n")

	vs, err := scanScopedTextFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 0 {
		t.Fatalf("short numbers and dates must not be flagged, got %d", len(vs))
	}
}

func TestScanScopedTextFilesIgnoresOutOfScopeFiles(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "README.md", "task "+fakeID+"\n")
	writeFile(t, root, "go.sum", "example.com/mod v0.0.0 "+fakeID+"\n")
	writeFile(t, root, filepath.Join("docs", "other.md"), "task "+fakeID+"\n")
	writeFile(t, root, filepath.Join("testdata", "golden.txt"), "task "+fakeID+"\n")

	vs, err := scanScopedTextFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 0 {
		t.Fatalf("out-of-scope files must not be flagged, got %d", len(vs))
	}
}

// TestScanScopedTextFilesFlagsPluginManifestYAMLComment is the #639-class
// regression guard: a 19-digit work-item ID in a plugin.yaml comment must fire.
// Before this scope extension the gate missed plugin manifests, so an ID leaked
// through plugins/weft-local/plugin.yaml and rode into the bundled staging tree.
func TestScanScopedTextFilesFlagsPluginManifestYAMLComment(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, filepath.Join("plugins", "weft-local", "plugin.yaml"),
		"name: weft-local\n# historical cluster (tasks "+fakeID+")\n")

	vs, err := scanScopedTextFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 {
		t.Fatalf("want 1 plugin.yaml comment violation, got %d", len(vs))
	}
}

// TestScanScopedTextFilesFlagsExampleManifestYAMLComment proves the
// examples/<name>/plugin.yaml glob is covered too (example plugins also ship in
// the public OSS repo).
func TestScanScopedTextFilesFlagsExampleManifestYAMLComment(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, filepath.Join("examples", "weft-example", "plugin.yaml"),
		"name: weft-example\n# see task "+fakeID+"\n")

	vs, err := scanScopedTextFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 {
		t.Fatalf("want 1 example plugin.yaml violation, got %d", len(vs))
	}
}

// TestScanScopedTextFilesPluginManifestAllowToken proves the per-line allow
// token suppresses a genuinely load-bearing number in a manifest comment.
func TestScanScopedTextFilesPluginManifestAllowToken(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, filepath.Join("plugins", "p", "plugin.yaml"),
		"# load-bearing "+fakeID+" weft:allow-long-id\n")

	vs, err := scanScopedTextFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 0 {
		t.Fatalf("allow token must suppress manifest finding, got %d", len(vs))
	}
}

// TestScanScopedTextFilesIgnoresStagedManifest proves the derived bundled
// staging copy is NOT double-reported: only the source manifest is scanned.
func TestScanScopedTextFilesIgnoresStagedManifest(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, filepath.Join("internal", "plugin", "bundled", "staged", "weft-local", "plugin.yaml"),
		"# task "+fakeID+"\n")

	vs, err := scanScopedTextFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 0 {
		t.Fatalf("derived staged manifest must not be scanned, got %d", len(vs))
	}
}
