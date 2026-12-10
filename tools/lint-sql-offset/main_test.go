package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureConfig() config {
	return config{
		emitterFile: "core/sqlpaging/paging.go",
		emitterFunc: "Append",
	}
}

func writeFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, source := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func cleanFixture() map[string]string {
	return map[string]string{
		"core/sqlpaging/paging.go": "package sqlpaging\nfunc Append() { query := \" OFFSET ?\"; _ = query }\n",
	}
}

// pagingFixture builds a fixture whose non-emitter file carries one flagged
// literal. When markerLine is non-empty it is placed on its own line directly
// above that literal.
func pagingFixture(markerLine string) map[string]string {
	files := cleanFixture()
	body := "package store\n\nfunc list() {\n\tquery := \"SELECT 1\"\n"
	if markerLine != "" {
		body += "\t" + markerLine + "\n"
	}
	body += "\tquery += \" OFFSET ?\"\n\t_ = query\n}\n"
	files["internal/quest/store.go"] = body
	return files
}

// runCapturing runs the guard with stderr captured, so a test can assert the
// message names the file, line and cause.
func runCapturing(t *testing.T, root string, cfg config) (int, string) {
	t.Helper()
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	code := run(root, cfg)
	_ = w.Close()
	os.Stderr = origStderr
	out, _ := io.ReadAll(r)
	_ = r.Close()
	return code, string(out)
}

func TestRealRepositoryPassesAndIsNonVacuous(t *testing.T) {
	root := filepath.Join("..", "..")
	report, err := scan(root, productionConfig)
	if err != nil {
		t.Fatalf("scan real repository: %v", err)
	}
	if report.filesParsed == 0 || report.literals == 0 {
		t.Fatalf("real scan is vacuous: %+v", report)
	}
	if code := run(root, productionConfig); code != 0 {
		t.Fatalf("real repository guard exit = %d, want 0; report = %+v", code, report)
	}
}

func TestRejectsUnauthorizedEmitters(t *testing.T) {
	for _, literal := range []string{`" OFFSET ?"`, `" OFFSET?"`, `" OFFSET;"`, `" LIMIT ? OFFSET ?"`, `" offset ?"`} {
		t.Run(literal, func(t *testing.T) {
			files := cleanFixture()
			files["store.go"] = "package store\nfunc list() { query := " + literal + "; _ = query }\n"
			if code := run(writeFixture(t, files), fixtureConfig()); code != 1 {
				t.Fatalf("guard exit = %d, want violation exit 1", code)
			}
		})
	}
}

// TestClauseShapedLiterals pins which literals the narrowed matcher treats as
// SQL context. Every expectation here predates the task-2 narrowing; the
// remaining rows are the prose class the narrowing exists to drop and the SQL
// shapes it must keep.
func TestClauseShapedLiterals(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  bool
	}{
		// SQL context — must stay flagged.
		{name: "spaced parameter", value: " OFFSET ?", want: true},
		{name: "adjacent parameter", value: " OFFSET?", want: true},
		{name: "semicolon", value: " OFFSET;", want: true},
		{name: "fragment end", value: " OFFSET", want: true},
		{name: "closing parenthesis", value: " OFFSET 5)", want: true},
		{name: "literal start", value: "OFFSET ?", want: true},
		{name: "lowercase with parameter", value: " offset ?", want: true},
		{name: "leading newline and tab", value: "\n\tOFFSET ?", want: true},
		{name: "dollar placeholder", value: " OFFSET $1", want: true},
		{name: "uppercase keyword sibling in same literal", value: "SELECT a FROM t LIMIT 10 OFFSET 5", want: true},
		// Non-SQL shapes.
		{name: "bare map key", value: "offset", want: false},
		{name: "struct tag with option", value: `json:"offset,omitempty"`, want: false},
		{name: "struct tag", value: `json:"offset"`, want: false},
		{name: "keyword prefix", value: "OFFSETX", want: false},
		{name: "identifier suffix", value: "myOFFSET", want: false},
		{name: "near miss", value: "offsetof", want: false},
		// The prose class the narrowing removes.
		{name: "historical truncation prose", value: "more results are available at offset %d\n", want: false},
		{name: "prose with lowercase from", value: "more results from offset 5", want: false},
		{name: "cli flag mention", value: "pass --limit and --offset to page", want: false},
		{name: "parenthesised page position", value: "(page offset)", want: false},
		{name: "reworded truncation prose", value: "more results are available; rerun with --offset %d\n", want: false},
		{name: "capitalised sentence", value: "Offset must be >= 0", want: false},
		{name: "cli flag with placeholder shape", value: "pass --offset ? to page", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := literalIsSQL(tt.value)
			if got != tt.want {
				t.Fatalf("SQL-context match for %q = %t, want %t", tt.value, got, tt.want)
			}
		})
	}
}

func TestIgnoresCommentsSelectorsAndNearMisses(t *testing.T) {
	files := cleanFixture()
	files["clean.go"] = "package clean\n" +
		"// OFFSET is discussed here but is not emitted.\n" +
		"type Filter struct{ Offset int }\n" +
		"type Tagged struct { First int `json:\"offset,omitempty\"`; Second int `json:\"offset\"` }\n" +
		"func use(filter Filter, args map[string]int) { _ = filter.Offset; _ = args[\"offset\"]; _, _, _ = \"OFFSETX\", \"myOFFSET\", \"offsetof\" }\n"
	if code := run(writeFixture(t, files), fixtureConfig()); code != 0 {
		t.Fatalf("guard exit = %d, want 0", code)
	}
}

func TestStaleMarkerFailsLoudNamingFileAndLine(t *testing.T) {
	files := cleanFixture()
	files["legacy.go"] = "package legacy\n// lint-allow:fixture exception\nvar query = \"SELECT 1\"\n"
	code, stderr := runCapturing(t, writeFixture(t, files), fixtureConfig())
	if code != 2 {
		t.Fatalf("guard exit = %d, want stale-marker exit 2; stderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "legacy.go:2") {
		t.Fatalf("stale-marker message does not name legacy.go:2; stderr:\n%s", stderr)
	}
}

func TestEmptyReasonMarkerIsRejected(t *testing.T) {
	// The marker sits above a real offending literal, so if the empty-reason
	// check were removed the marker would suppress it and the guard would exit
	// 0. That is what makes this test discriminate the check itself rather
	// than a stale-marker path.
	files := cleanFixture()
	files["internal/quest/store.go"] = "package store\n\nfunc list() {\n" +
		"\tquery := \"SELECT 1\"\n" +
		"\t// lint-allow:   \n" +
		"\tquery += \" OFFSET ?\"\n" +
		"\t_ = query\n}\n"
	code, stderr := runCapturing(t, writeFixture(t, files), fixtureConfig())
	if code != 2 {
		t.Fatalf("guard exit = %d, want empty-reason exit 2; stderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "internal/quest/store.go:5") {
		t.Fatalf("empty-reason message does not name the marker at internal/quest/store.go:5; stderr:\n%s", stderr)
	}
}

func TestMarkerScopesToItsOwnSite(t *testing.T) {
	t.Run("standalone marker exempts its own line and the next", func(t *testing.T) {
		report, err := scan(writeFixture(t, pagingFixture("// lint-allow:quest owns quest.db")), fixtureConfig())
		if err != nil {
			t.Fatal(err)
		}
		if len(report.violations) != 0 {
			t.Fatalf("marker did not suppress its own site: %+v", report.violations)
		}
	})
	t.Run("trailing marker exempts only its literal, not the next", func(t *testing.T) {
		files := cleanFixture()
		files["internal/quest/store.go"] = "package store\n\nfunc list() {\n" +
			"\tquery := \"SELECT 1\"\n" +
			"\tquery += \" OFFSET ?\" // lint-allow:first literal only\n" +
			"\tquery += \" OFFSET ?\"\n" +
			"\t_ = query\n}\n"
		report, err := scan(writeFixture(t, files), fixtureConfig())
		if err != nil {
			t.Fatal(err)
		}
		if len(report.violations) != 1 {
			t.Fatalf("expected exactly the second literal to remain flagged, got %+v", report.violations)
		}
		if report.violations[0].line != 6 {
			t.Fatalf("flagged line = %d, want 6", report.violations[0].line)
		}
	})
}

func TestVacuousTreesFailLoud(t *testing.T) {
	t.Run("no Go files", func(t *testing.T) {
		if code := run(t.TempDir(), fixtureConfig()); code != 2 {
			t.Fatalf("guard exit = %d, want vacuous exit 2", code)
		}
	})
	t.Run("no keyword literals", func(t *testing.T) {
		root := writeFixture(t, map[string]string{"clean.go": "package clean\nvar query = \"SELECT 1\"\n"})
		if code := run(root, fixtureConfig()); code != 2 {
			t.Fatalf("guard exit = %d, want vacuous exit 2", code)
		}
	})
}

func TestAuthorizedFunctionScope(t *testing.T) {
	t.Run("Append passes", func(t *testing.T) {
		if code := run(writeFixture(t, cleanFixture()), fixtureConfig()); code != 0 {
			t.Fatalf("guard exit = %d, want 0", code)
		}
	})
	t.Run("different function fails", func(t *testing.T) {
		files := cleanFixture()
		files["core/sqlpaging/paging.go"] +=
			"func list() { query := \" OFFSET ?\"; _ = query }\n"
		if code := run(writeFixture(t, files), fixtureConfig()); code != 1 {
			t.Fatalf("guard exit = %d, want violation exit 1", code)
		}
	})
}
