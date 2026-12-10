package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitRoot creates a temp git work tree holding the given files and stages them,
// so trackedMarkdown (git ls-files) sees exactly those files. Tests never write
// into the checked-out repository.
func gitRoot(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v\n%s", root, err, out)
	}
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if len(files) > 0 {
		if out, err := exec.Command("git", "-C", root, "add", "-A").CombinedOutput(); err != nil {
			t.Fatalf("git add: %v\n%s", err, out)
		}
	}
	return root
}

// withProductHashes swaps in stand-in names for the injectable hashed product
// list for the duration of a test. Tests never use the real product names.
func withProductHashes(t *testing.T, labels ...string) {
	t.Helper()
	prev := productHashes
	productHashes = hashNames(labels...)
	t.Cleanup(func() { productHashes = prev })
}

// TestScanLine_EachTermFires proves every banned product reference fires,
// case-insensitively, on a representative line.
func TestScanLine_EachTermFires(t *testing.T) {
	withProductHashes(t, "acmewidget", "frobnicator pro")
	cases := map[string]string{
		"acmewidget":      "Install acmewidget to get reviews.",
		"frobnicator pro": "This was measured in Frobnicator Pro release O.",
		"cloud plugin":    "Under the installed Cloud Plugin, completion is refused.",
		"cloud provider":  "Use a cloud provider that advertises release_id.",
		"cloud repo":      "See the cloud repository's design doc.",
	}
	for want, line := range cases {
		got := scanLine(line, allMatchers())
		found := false
		for _, name := range got {
			if name == want {
				found = true
			}
		}
		if !found {
			t.Errorf("scanLine(%q) = %v, want it to name %q", line, got, want)
		}
	}
}

// TestScanLine_NeutralWordingSurvives pins that provider-neutral architecture
// statements and real OSS identifiers are not flagged.
func TestScanLine_NeutralWordingSurvives(t *testing.T) {
	for _, line := range []string{
		"An installed remote provider may supersede storage.",
		"`daemon:worker-operator` at `cloud` trust from a trusted source.",
		"not `storage:cloud`; storage and daemon ownership are independent.",
		"`internal/app/testdata/cloud-manifest.json` declares stdio.",
		"Cloud Run deployment shows the new revision serving traffic.",
		"a cloudy day; the cloud-native app",
	} {
		if got := scanLine(line, allMatchers()); len(got) != 0 {
			t.Errorf("scanLine(%q) = %v, want no hits", line, got)
		}
	}
}

func TestRun_CleanTreeExitsZero(t *testing.T) {
	root := gitRoot(t, map[string]string{
		"README.md":                  "# x\n\nAn installed provider may supersede storage.\n",
		"docs/adr/0001-x.md":         "Historical: the hosted provider plugin did this.\n",
		"plugins/a/skill.md":         "Run `weft code review --root <abs>`.\n",
		"internal/x/x.go":            "// a cloud plugin may supersede storage\npackage x\n",
		"docs/specs/2026-01-02-x.md": "Design history of the hosted provider plugin.\n",
	})
	if code := run(root); code != 0 {
		t.Fatalf("run(clean tree) = %d, want 0", code)
	}
}

// TestRun_ProductNameFlagsInEveryTextFile pins the widened scope: the product
// name is a leak in code, YAML and JSON, not only in Markdown.
func TestRun_ProductNameFlagsInEveryTextFile(t *testing.T) {
	withProductHashes(t, "acmewidget", "frobnicator pro")
	for rel, body := range map[string]string{
		"internal/x/x.go":    "// acmewidget vendors this package\npackage x\n",
		"workflows/w.yaml":   "allow_unresolved: \"frobnicator pro declares it\"\n",
		"testdata/a.json":    "{\"plugin\": \"acmewidget\"}\n",
		"scripts/hook.sh":    "# see acmewidget\n",
		"docs/adr/0001-x.md": "The acmewidget plugin did this.\n",
	} {
		root := gitRoot(t, map[string]string{rel: body})
		out, code := captureStderr(t, func() int { return run(root) })
		if code != 1 || !strings.Contains(out, rel+":1") {
			t.Errorf("run(%s) = %d, want 1 naming %s:1\n%s", rel, code, rel, out)
		}
	}
}

// TestRun_DocPhrasesDoNotMatchGoComments pins the term scope: the descriptive
// phrases are architecture vocabulary in code and only a leak in Markdown.
func TestRun_DocPhrasesDoNotMatchGoComments(t *testing.T) {
	root := gitRoot(t, map[string]string{"internal/x/x.go": "// any cloud plugin may serve this\npackage x\n"})
	if code := run(root); code != 0 {
		t.Fatalf("run(cloud phrase in .go) = %d, want 0", code)
	}
	root = gitRoot(t, map[string]string{"docs/x.md": "Any cloud plugin may serve this.\n"})
	if code := run(root); code != 1 {
		t.Fatalf("run(cloud phrase in .md) = %d, want 1", code)
	}
}

// TestRun_DatedRecordIsScanned pins that dated records are no longer exempt:
// for the publication they are redacted in place.
func TestRun_DatedRecordIsScanned(t *testing.T) {
	for _, rel := range []string{"docs/adr/0001-x.md", "docs/audits/a.md", "docs/specs/2026-01-02-x.md"} {
		root := gitRoot(t, map[string]string{rel: "Historical: the cloud plugin did this.\n"})
		if code := run(root); code != 1 {
			t.Errorf("run(dated record %s) = %d, want 1", rel, code)
		}
	}
}

// TestRun_OwnFilesAreNotExempt pins that removing the guard's self-exemption
// took effect: a stand-in product name in the guard's own source is reported.
func TestRun_OwnFilesAreNotExempt(t *testing.T) {
	withProductHashes(t, "acmewidget")
	body := "package main\n// acmewidget\n"
	root := gitRoot(t, map[string]string{"tools/lint-oss-product-refs/main.go": body, "README.md": "# x\n"})
	out, code := captureStderr(t, func() int { return run(root) })
	if code != 1 || !strings.Contains(out, "tools/lint-oss-product-refs/main.go:2") {
		t.Fatalf("run(guard's own source, stand-in) = %d, want 1 naming main.go:2\n%s", code, out)
	}
}

// TestRun_BinaryFileIsSkipped pins git grep -I semantics: a NUL byte in the
// first 8000 bytes marks a file binary, and it is not scanned.
func TestRun_BinaryFileIsSkipped(t *testing.T) {
	withProductHashes(t, "acmewidget")
	root := gitRoot(t, map[string]string{"img.bin": "\x00acmewidget\n", "README.md": "# x\n"})
	if code := run(root); code != 0 {
		t.Fatalf("run(binary with product name) = %d, want 0", code)
	}
}

func TestRun_OffenderExitsOneAndNamesFile(t *testing.T) {
	withProductHashes(t, "acmewidget")
	root := gitRoot(t, map[string]string{
		"README.md":                  "# x\n",
		"plugins/a/skills/deploy.md": "line one\nWhen acmewidget is active, pass root.\n",
	})
	out, code := captureStderr(t, func() int { return run(root) })
	if code != 1 {
		t.Fatalf("run(offender) = %d, want 1", code)
	}
	if !strings.Contains(out, "plugins/a/skills/deploy.md:2") {
		t.Fatalf("output does not name the offender file and line:\n%s", out)
	}
}

// TestRun_TermWrappedAcrossLinesFires pins that a multi-word term split by a
// hard wrap is still caught, and is reported at the line where it starts.
func TestRun_TermWrappedAcrossLinesFires(t *testing.T) {
	root := gitRoot(t, map[string]string{
		"docs/x.md": "intro\nWhen the installed cloud\nplugin is active, pass root.\n",
	})
	out, code := captureStderr(t, func() int { return run(root) })
	if code != 1 {
		t.Fatalf("run(wrapped term) = %d, want 1", code)
	}
	if !strings.Contains(out, "docs/x.md:2") || !strings.Contains(out, `"cloud plugin"`) {
		t.Fatalf("wrapped term not reported at its starting line:\n%s", out)
	}
}

// TestRun_ParagraphBreakDoesNotJoinTerms pins that only adjacent lines are
// joined: a blank line between "cloud" and "plugin" is not a term.
func TestRun_ParagraphBreakDoesNotJoinTerms(t *testing.T) {
	root := gitRoot(t, map[string]string{
		"docs/x.md": "data may leave the machine at trust cloud\n\nplugin authors read this.\n",
	})
	if code := run(root); code != 0 {
		t.Fatalf("run(paragraph break) = %d, want 0", code)
	}
}

// TestRun_StagedCopyIsScanned pins that generated staged copies are not exempt:
// they ship to users exactly like their sources.
func TestRun_StagedCopyIsScanned(t *testing.T) {
	root := gitRoot(t, map[string]string{
		"internal/plugin/bundled/staged/weft-local/docs/x.md": "the cloud plugin requires root\n",
	})
	if code := run(root); code != 1 {
		t.Fatalf("run(staged offender) = %d, want 1", code)
	}
}

func TestRun_NoTextFileExitsTwo(t *testing.T) {
	root := gitRoot(t, map[string]string{"img.bin": "\x00\x01\x02"})
	if code := run(root); code != 2 {
		t.Fatalf("run(no tracked text file) = %d, want 2 (vacuous scan must fail loudly)", code)
	}
}

// TestRun_ExtraFileIsScanned proves the selftest injection path reaches the
// real scanner and is not subject to exemptions.
func TestRun_ExtraFileIsScanned(t *testing.T) {
	withProductHashes(t, "acmewidget")
	root := gitRoot(t, map[string]string{"README.md": "# clean\n"})
	extra := filepath.Join(t.TempDir(), "docs", "adr", "offender.md")
	if err := os.MkdirAll(filepath.Dir(extra), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extra, []byte("acmewidget only\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(extraFilesEnv, extra)
	if code := run(root); code != 1 {
		t.Fatalf("run(injected offender) = %d, want 1", code)
	}
}

func TestRun_MissingExtraFileExitsTwo(t *testing.T) {
	root := gitRoot(t, map[string]string{"README.md": "# clean\n"})
	t.Setenv(extraFilesEnv, filepath.Join(t.TempDir(), "missing.md"))
	if code := run(root); code != 2 {
		t.Fatalf("run(missing injected file) = %d, want 2", code)
	}
}

// TestRun_RealTreeClean is the committed-tree guardrail.
func TestRun_RealTreeClean(t *testing.T) {
	if code := run(repoRoot(t)); code != 0 {
		t.Fatalf("run() on the real tree must exit 0, got %d", code)
	}
}

func captureStderr(t *testing.T, f func() int) (string, int) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = orig }()
	// Drain concurrently so output larger than the pipe buffer cannot block f.
	done := make(chan []byte)
	go func() {
		buf, _ := io.ReadAll(r)
		done <- buf
	}()
	code := f()
	_ = w.Close()
	out := <-done
	_ = r.Close()
	return string(out), code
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

func TestRun_GoUserFacingStrings(t *testing.T) {
	root := gitRoot(t, map[string]string{
		"internal/x/x.go": "package x\nconst a = \x60requires CLOUD mode\x60\nconst b = \"target=\" + \"cloud\"\nconst c = \"requires cloud\\x20mode\"\nconst d = \"--target cloud\"\nconst e = \"dispatch target: omit for local workers, or 'cloud' for push-based remote execution\"\n",
	})
	out, code := captureStderr(t, func() int { return run(root) })
	if code != 1 {
		t.Errorf("run(Go strings) = %d, want 1", code)
	}
	for _, line := range []string{"x.go:2", "x.go:3", "x.go:4", "x.go:5", "x.go:6"} {
		if !strings.Contains(out, line) {
			t.Errorf("missing %s diagnostic in %q", line, out)
		}
	}
}

func TestRun_GoCompatibilityValuesPass(t *testing.T) {
	root := gitRoot(t, map[string]string{
		"internal/x/x.go":        "package x\n// old help said target=cloud and required cloud mode\nconst alias = \"cloud\"\nconst trust = \"storage:cloud\"\n",
		"internal/x/x_test.go":   "package x\nconst expected = \"target=cloud requires cloud mode\"\n",
		"internal/x/plugin.json": "{\"trust\":\"cloud\"}\n",
	})
	if code := run(root); code != 0 {
		t.Fatalf("run(compatibility values) = %d, want 0", code)
	}
}

// TestRun_HashedStandInFires proves the matcher works from the injectable hash
// list rather than any plain-text term table: stand-in names supplied only as
// SHA-256 hashes are still reported in every text file, case-insensitively.
func TestRun_HashedStandInFires(t *testing.T) {
	prev := productHashes
	productHashes = hashNames("acmewidget", "frobnicator pro")
	defer func() { productHashes = prev }()

	root := gitRoot(t, map[string]string{
		"README.md":       "# x\n",
		"internal/x/x.go": "package x\n// acmewidget vendors this package\n",
		"docs/x.md":       "When Frobnicator Pro is active, pass root.\n",
	})
	out, code := captureStderr(t, func() int { return run(root) })
	if code != 1 {
		t.Fatalf("run(hashed stand-ins) = %d, want 1\n%s", code, out)
	}
	for _, loc := range []string{"internal/x/x.go:2", "docs/x.md:1"} {
		if !strings.Contains(out, loc) {
			t.Errorf("missing %s in %q", loc, out)
		}
	}
}
