package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Every long digit run in this file is built at run time, so the whole-tree
// rule finds no literal here. The values are synthetic.
func digits(n int) string { return strings.Repeat("7", n) }

func TestLongDigitRuns_Threshold(t *testing.T) {
	if got := longDigitRuns("id " + digits(16) + " end"); len(got) != 0 {
		t.Fatalf("16 digits = %v, want none", got)
	}
	for _, n := range []int{17, 18, 19, 40} {
		if got := longDigitRuns("id " + digits(n) + " end"); len(got) != 1 || got[0] != digits(n) {
			t.Fatalf("%d digits = %v, want the run", n, got)
		}
	}
}

// TestLongDigitRuns_AdjacentIDsBothFound pins maximal-run matching: a bounded
// regexp would consume the separator and miss the second ID.
func TestLongDigitRuns_AdjacentIDsBothFound(t *testing.T) {
	a, b := digits(19), strings.Repeat("8", 19)
	for _, line := range []string{"tasks " + a + " " + b, "a," + a + "," + b + ","} {
		got := longDigitRuns(line)
		if len(got) != 2 || got[0] != a || got[1] != b {
			t.Fatalf("longDigitRuns(%q) = %v, want both IDs", line, got)
		}
	}
}

// TestLongDigitRuns_HexTokenSkipped pins that a digit run inside a hex token
// with a letter (a git SHA or sha256 digest) is not an ID.
func TestLongDigitRuns_HexTokenSkipped(t *testing.T) {
	for _, line := range []string{
		`"revision": "afcb1d00af` + digits(20) + `"`,
		"sha256 " + digits(30) + "deadbeef",
		"x=" + "F" + digits(18),
	} {
		if got := longDigitRuns(line); len(got) != 0 {
			t.Fatalf("longDigitRuns(%q) = %v, want none (hex token)", line, got)
		}
	}
}

// TestLongDigitRuns_UnderscoreBoundaryStillFires pins the real-ID boundary
// case: an underscore is not a hex character, so the run is an ID.
func TestLongDigitRuns_UnderscoreBoundaryStillFires(t *testing.T) {
	if got := longDigitRuns("task_" + digits(19)); len(got) != 1 {
		t.Fatalf("underscore boundary = %v, want the ID", got)
	}
	if got := longDigitRuns("task-" + digits(19) + "-x"); len(got) != 1 {
		t.Fatalf("hyphen boundary = %v, want the ID", got)
	}
}

func TestLongDigitRuns_DecimalFractionSkipped(t *testing.T) {
	if got := longDigitRuns(`"seconds": 0.` + digits(17)); len(got) != 0 {
		t.Fatalf("decimal fraction = %v, want none", got)
	}
	if got := longDigitRuns("version ." + digits(17)); len(got) != 1 {
		t.Fatalf("a dot without a leading digit is not a fraction: %v", got)
	}
}

// gitTree creates a temp git work tree holding the given files, staged, so
// trackedFiles (git ls-files) sees exactly those files.
func gitTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	for rel, body := range files {
		writeFile(t, root, rel, body)
	}
	if len(files) > 0 {
		if out, err := exec.Command("git", "-C", root, "add", "-A").CombinedOutput(); err != nil {
			t.Fatalf("git add: %v\n%s", err, out)
		}
	}
	return root
}

func TestScanTrackedIDs_EveryTextFileType(t *testing.T) {
	id := digits(19)
	for _, rel := range []string{"docs/x.md", "testdata/x.json", "internal/x/x.go", "migrations/x.sql", "hooks/pre-push", "w.yaml"} {
		root := gitTree(t, map[string]string{rel: "ref " + id + "\n"})
		vs, scanned, err := scanTrackedIDs(root)
		if err != nil || scanned != 1 || len(vs) != 1 || vs[0].File != rel || vs[0].Value != id {
			t.Fatalf("%s: vs=%v scanned=%d err=%v, want one finding", rel, vs, scanned, err)
		}
	}
}

func TestScanTrackedIDs_AllowTokenDoesNotSuppress(t *testing.T) {
	root := gitTree(t, map[string]string{"x.md": "ref " + digits(19) + " " + allowToken + "\n"})
	if vs, _, _ := scanTrackedIDs(root); len(vs) != 1 {
		t.Fatalf("allow token suppressed the whole-tree rule: %v", vs)
	}
}

// TestScanTrackedIDs_ExemptionIsExactPair pins that an exemption names a path
// AND a value: the same value elsewhere, and another value in the same file,
// both still fail.
func TestScanTrackedIDs_ExemptionIsExactPair(t *testing.T) {
	ok, other := digits(19), strings.Repeat("6", 19)
	orig := treeIDExempt
	t.Cleanup(func() { treeIDExempt = orig })
	treeIDExempt = map[string]map[string]string{"fixtures/a.txt": {ok: "synthetic"}}

	root := gitTree(t, map[string]string{"fixtures/a.txt": ok + "\n"})
	if vs, _, _ := scanTrackedIDs(root); len(vs) != 0 {
		t.Fatalf("exempt pair reported: %v", vs)
	}
	root = gitTree(t, map[string]string{"fixtures/b.txt": ok + "\n"})
	if vs, _, _ := scanTrackedIDs(root); len(vs) != 1 {
		t.Fatalf("same value at another path not reported: %v", vs)
	}
	root = gitTree(t, map[string]string{"fixtures/a.txt": ok + " " + other + "\n"})
	if vs, _, _ := scanTrackedIDs(root); len(vs) != 1 || vs[0].Value != other {
		t.Fatalf("another value in an exempt file not reported: %v", vs)
	}
}

func TestScanTrackedIDs_BinarySkipped(t *testing.T) {
	root := gitTree(t, map[string]string{"img.bin": "\x00" + digits(19), "x.md": "clean\n"})
	vs, scanned, err := scanTrackedIDs(root)
	if err != nil || scanned != 1 || len(vs) != 0 {
		t.Fatalf("binary file: vs=%v scanned=%d err=%v", vs, scanned, err)
	}
}

func TestScanTrackedIDs_ZeroTextFilesIsVacuous(t *testing.T) {
	root := gitTree(t, nil)
	if _, scanned, err := scanTrackedIDs(root); err != nil || scanned != 0 {
		t.Fatalf("empty tree: scanned=%d err=%v, want 0 (main exits 2)", scanned, err)
	}
}

// TestScanTrackedIDs_ExtraFileSeam pins the selftest injection path: an extra
// file is scanned without exemptions, and a missing one is an error.
func TestScanTrackedIDs_ExtraFileSeam(t *testing.T) {
	root := gitTree(t, map[string]string{"x.md": "clean\n"})
	extra := filepath.Join(t.TempDir(), "offender.json")
	if err := os.WriteFile(extra, []byte(`{"id": "`+digits(19)+`"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(treeIDExtraFilesEnv, extra)
	vs, _, err := scanTrackedIDs(root)
	if err != nil || len(vs) != 1 || vs[0].File != extra {
		t.Fatalf("extra file: vs=%v err=%v", vs, err)
	}
	t.Setenv(treeIDExtraFilesEnv, filepath.Join(t.TempDir(), "missing.json"))
	if _, _, err := scanTrackedIDs(root); err == nil {
		t.Fatal("missing extra file must be an error (exit 2)")
	}
}

// TestScanTrackedIDs_OnlyTheExemptionFileIsSkipped pins that the skip is the
// exact exemption-table path: the same content elsewhere is reported.
func TestScanTrackedIDs_OnlyTheExemptionFileIsSkipped(t *testing.T) {
	body := "ref " + digits(19) + "\n"
	root := gitTree(t, map[string]string{treeIDExemptionsFile: body, "x.md": "clean\n"})
	if vs, _, _ := scanTrackedIDs(root); len(vs) != 0 {
		t.Fatalf("exemption table reported: %v", vs)
	}
	root = gitTree(t, map[string]string{"tools/lint-comment-id-leak/other.go": body})
	if vs, _, _ := scanTrackedIDs(root); len(vs) != 1 {
		t.Fatalf("same content at another path not reported: %v", vs)
	}
}

// TestTreeIDExemptionsAreReasoned pins that every exemption carries a reason.
func TestTreeIDExemptionsAreReasoned(t *testing.T) {
	for path, values := range treeIDExempt {
		for v, reason := range values {
			if strings.TrimSpace(reason) == "" || len(v) < minTreeIDDigits {
				t.Errorf("exemption %s|%s needs a reason and a value of at least %d digits", path, v, minTreeIDDigits)
			}
		}
	}
}
