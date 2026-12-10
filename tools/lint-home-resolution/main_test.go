package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These self-tests run the scanner against synthetic trees, so the guard's
// firing behavior is proven without touching the real tree. A separate
// guardrail test scans the committed tree and asserts it is clean and
// non-vacuous.

// writeTree materializes files under a temp root and returns it.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, src := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// cleanSource keeps a fixture tree non-vacuous so a test can focus on one
// offending file. It never goes through os/user.
const cleanSource = "package clean\n\nimport \"os\"\n\nfunc Home() string { return os.Getenv(\"HOME\") }\n"

func baseline() map[string]string {
	return map[string]string{"pkg/clean.go": cleanSource}
}

// captureOutput runs f with os.Stdout and os.Stderr redirected to one pipe and
// returns what it wrote plus f's return code. The refusal text is what the
// self-test asserts on; the clean OK line is asserted for non-vacuity.
func captureOutput(t *testing.T, f func() int) (string, int) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	origOut, origErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	code := f()
	_ = w.Close()
	os.Stdout, os.Stderr = origOut, origErr
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	return string(data), code
}

// TestRun_OffenderOsUserImport is the acceptance-criteria offender: a
// non-vendored Go file importing os/user must be refused as exactly one finding
// naming the file and line.
func TestRun_OffenderOsUserImport(t *testing.T) {
	files := baseline()
	files["pkg/offender.go"] = "package offender\n\nimport \"os/user\"\n\nvar _ = user.Current\n"
	root := writeTree(t, files)

	out, code := captureOutput(t, func() int { return run(root) })
	if code != 1 {
		t.Fatalf("run(os/user import) = %d, want 1\n%s", code, out)
	}
	if !strings.Contains(out, filepath.FromSlash("pkg/offender.go:")) {
		t.Fatalf("refusal does not name the offender file:\n%s", out)
	}
	if !strings.Contains(out, "os/user") {
		t.Fatalf("refusal does not name the os/user bypass:\n%s", out)
	}
}

// TestRun_OffenderAliasedSelector proves an aliased import is resolved, so
// `u.LookupId` is caught rather than matching the bare identifier "user".
func TestRun_OffenderAliasedSelector(t *testing.T) {
	files := baseline()
	files["pkg/offender.go"] = "package offender\n\nimport u \"os/user\"\n\nvar _, _ = u.LookupId(\"0\")\n"
	root := writeTree(t, files)

	out, code := captureOutput(t, func() int { return run(root) })
	if code != 1 {
		t.Fatalf("run(aliased os/user lookup) = %d, want 1\n%s", code, out)
	}
	if !strings.Contains(out, "u.LookupId") {
		t.Fatalf("refusal does not name the aliased lookup:\n%s", out)
	}
}

// TestRun_OffenderDotImport proves a dot-import is still refused through the
// import itself even when the selector is unqualified.
func TestRun_OffenderDotImport(t *testing.T) {
	files := baseline()
	files["pkg/offender.go"] = "package offender\n\nimport . \"os/user\"\n\nvar _ = Current\n"
	root := writeTree(t, files)

	if out, code := captureOutput(t, func() int { return run(root) }); code != 1 {
		t.Fatalf("run(dot os/user import) = %d, want 1\n%s", code, out)
	}
}

// TestRun_OffenderGetpwuid covers the raw libc path that does not import
// os/user at all.
func TestRun_OffenderGetpwuid(t *testing.T) {
	files := baseline()
	files["pkg/offender.go"] = "package offender\n\nfunc getpwuid(uid int) int { return uid }\n"
	root := writeTree(t, files)

	out, code := captureOutput(t, func() int { return run(root) })
	if code != 1 {
		t.Fatalf("run(getpwuid) = %d, want 1\n%s", code, out)
	}
	if !strings.Contains(out, "getpwuid") {
		t.Fatalf("refusal does not name getpwuid:\n%s", out)
	}
}

// TestRun_CleanExitsZero is the acceptance-criteria clean case: resolving
// through $HOME must pass.
func TestRun_CleanExitsZero(t *testing.T) {
	root := writeTree(t, baseline())
	if out, code := captureOutput(t, func() int { return run(root) }); code != 0 {
		t.Fatalf("run(clean tree) = %d, want 0\n%s", code, out)
	}
}

// TestRun_CommentAndStringMentionsDoNotFire proves the AST scan does not flag
// prose or string literals that merely mention os/user — only real imports and
// calls. A raw-text guard would false-positive here.
func TestRun_CommentAndStringMentionsDoNotFire(t *testing.T) {
	files := baseline()
	files["pkg/prose.go"] = "package prose\n\n// historically this called os/user and user.Current\n" +
		"const note = \"os/user bypasses $HOME via user.Lookup and getpwuid\"\n\nvar _ = note\n"
	root := writeTree(t, files)
	if out, code := captureOutput(t, func() int { return run(root) }); code != 0 {
		t.Fatalf("run(prose mention) = %d, want 0 (AST guard must not scan comments/strings)\n%s", code, out)
	}
}

// TestRun_AllowTokenSuppresses proves the same-line escape token suppresses a
// genuine exception without disabling the rest of the file.
// TestRun_NoSuppressionPath proves the guard has no marker that suppresses a
// finding: an offender whose line also carries the text
// "weft:allow-home-resolution" is still reported.
func TestRun_NoSuppressionPath(t *testing.T) {
	files := baseline()
	files["pkg/waived.go"] = "package waived\n\nimport \"os/user\" // weft:allow-home-resolution\n"
	root := writeTree(t, files)
	out, code := captureOutput(t, func() int { return run(root) })
	if code != 1 {
		t.Fatalf("run(offender with weft:allow-home-resolution marker) = %d, want 1 (no suppression path)\n%s", code, out)
	}
	if !strings.Contains(out, filepath.FromSlash("pkg/waived.go:")) {
		t.Fatalf("refusal does not name the offender file:\n%s", out)
	}
}

// TestRun_VacuousExitsTwo proves an empty walk fails closed rather than
// reporting a vacuous clean.
func TestRun_VacuousExitsTwo(t *testing.T) {
	root := writeTree(t, map[string]string{"notes.txt": "no Go here\n"})
	if out, code := captureOutput(t, func() int { return run(root) }); code != 2 {
		t.Fatalf("run(no .go files) = %d, want 2\n%s", code, out)
	}
}

// TestRun_ExtraFileIsScanned proves the Makefile selftest injection path
// reaches the real scanner.
func TestRun_ExtraFileIsScanned(t *testing.T) {
	root := writeTree(t, map[string]string{"pkg/clean.go": cleanSource})
	extra := filepath.Join(t.TempDir(), "injected_offender.go")
	if err := os.WriteFile(extra, []byte("package injected\n\nimport \"os/user\"\n\nvar _ = user.Current\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(extraFilesEnv, extra)

	out, code := captureOutput(t, func() int { return run(root) })
	if code != 1 {
		t.Fatalf("run(injected offender) = %d, want 1\n%s", code, out)
	}
	if !strings.Contains(out, "injected_offender.go") {
		t.Fatalf("refusal does not name the injected file:\n%s", out)
	}
}

// TestRun_MissingExtraFileExitsTwo treats an unreadable injected file as an
// operational failure, never a finding.
func TestRun_MissingExtraFileExitsTwo(t *testing.T) {
	root := writeTree(t, map[string]string{"pkg/clean.go": cleanSource})
	t.Setenv(extraFilesEnv, filepath.Join(t.TempDir(), "missing.go"))
	if out, code := captureOutput(t, func() int { return run(root) }); code != 2 {
		t.Fatalf("run(missing injected file) = %d, want 2\n%s", code, out)
	}
}

// repoRoot walks up from the test's working directory to the module root, so
// the committed-tree guardrail does not depend on the package's depth.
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

// TestRun_RealTreeClean is the committed-tree guardrail: the real repository
// has no home-resolution bypass, and the walk is non-vacuous.
func TestRun_RealTreeClean(t *testing.T) {
	root := repoRoot(t)
	out, code := captureOutput(t, func() int { return run(root) })
	if code != 0 {
		t.Fatalf("run() on the real tree must exit 0, got %d\n%s", code, out)
	}
	if !strings.Contains(out, ".go files") {
		t.Fatalf("real-tree pass did not report a non-vacuous scan:\n%s", out)
	}
}
