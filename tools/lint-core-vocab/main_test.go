package main

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/tools/lintvocab"
)

// The self-tests run the scanner against synthetic trees so the guard's firing
// behavior is proven without depending on (or polluting) the real core/ tree
// (the offender is injected into a temp fixture, per the acceptance criteria). A
// separate guardrail test scans the REAL core/ tree and asserts it is clean and
// non-vacuous.

// writeCoreTree materializes files under <tmp>/core/... (plus any other relative
// paths given verbatim) and returns the tmp root to hand to scanCore.
func writeCoreTree(t *testing.T, files map[string]string) string {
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

// scanFixture runs scanCore against a synthetic tree.
func scanFixture(t *testing.T, files map[string]string) (violations []violation, filesScanned int) {
	t.Helper()
	root := writeCoreTree(t, files)
	vs, n, err := scanCore(root)
	if err != nil {
		t.Fatalf("scanCore: %v", err)
	}
	return vs, n
}

// cleanCoreSrc is a neutral core file that keeps the tree non-vacuous so a test
// can focus on one offending file.
const cleanCoreSrc = "package worker\n\n// WorkerLoop is a domain-neutral run loop; it names no backend.\nfunc Run() {}\n"

func baseline() map[string]string {
	return map[string]string{
		"core/worker/loop.go": cleanCoreSrc,
	}
}

// TestRejectsOffender_C2InCore is the acceptance-criteria offender: a core/ file
// naming the C2 backend must be rejected as exactly one violation naming C2.
func TestRejectsOffender_C2InCore(t *testing.T) {
	files := baseline()
	files["core/worker/workflow.go"] = "package worker\n\n// mark the task completed in C2\nfunc done() {}\n"

	violations, n := scanFixture(t, files)
	if n == 0 {
		t.Fatal("expected the fixture core/ tree to be non-vacuous")
	}
	if len(violations) != 1 {
		t.Fatalf("want exactly 1 violation for a C2 reference in core, got %d: %+v", len(violations), violations)
	}
	if violations[0].term != "C2" {
		t.Fatalf("want the violation to name %q, got %q", "C2", violations[0].term)
	}
	if violations[0].file != filepath.FromSlash("core/worker/workflow.go") &&
		!hasSuffix(violations[0].file, filepath.FromSlash("core/worker/workflow.go")) {
		t.Fatalf("want the violation attributed to core/worker/workflow.go, got %q", violations[0].file)
	}
}

func hasSuffix(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}

// TestEachTokenFires proves every entry in the forbiddenTerms table is actually
// wired into the scan: one offender per token must produce a violation naming
// that token. A token added to the table but never matched would fail here.
func TestEachTokenFires(t *testing.T) {
	// One representative offending line per token. The line is placed in a
	// comment so it exercises the raw-text (non-AST) scan.
	offenders := map[string]string{
		"C2":           "// completed in C2",
		"c2client":     "// uses c2client to reach the fleet",
		"Cloud Run":    "// deployed to Cloud Run",
		"GCS":          "// artifacts land in GCS",
		"Firestore":    "// persisted to Firestore",
		"Firebase":     "// verified as a Firebase ID token",
		"BigQuery":     "// analytics via BigQuery",
		"gcloud":       "// run gcloud to deploy",
		"GCP":          "// hosted on GCP",
		"Google Cloud": "// backed by Google Cloud",
	}
	terms := lintvocab.BackendTerms()
	if len(offenders) != len(terms) {
		t.Fatalf("offender map has %d entries but lintvocab.BackendTerms has %d — keep them in lockstep", len(offenders), len(terms))
	}
	for _, tm := range terms {
		line, ok := offenders[tm.Name]
		if !ok {
			t.Fatalf("no offender fixture for token %q — add one so the token is proven to fire", tm.Name)
		}
		t.Run(tm.Name, func(t *testing.T) {
			files := baseline()
			files["core/worker/offender.go"] = "package worker\n\n" + line + "\nfunc x() {}\n"
			violations, _ := scanFixture(t, files)
			found := false
			for _, v := range violations {
				if v.term == tm.Name {
					found = true
				}
			}
			if !found {
				t.Fatalf("token %q did not fire on offender %q; got %+v", tm.Name, line, violations)
			}
		})
	}
}

func TestEachSDLCTokenFires(t *testing.T) {
	// One representative offending comment line per SDLC-domain token.
	offenders := map[string]string{
		"epic":       "// tracked under an epic",
		"journey":    "// part of the user journey",
		"sprint":     "// planned for this sprint",
		"backlog":    "// sitting in the backlog",
		"scrum":      "// discussed at scrum",
		"standup":    "// raised at standup",
		"kanban":     "// moved on the kanban board",
		"user story": "// derived from a user story",
	}
	if len(offenders) != len(sdlcTerms) {
		t.Fatalf("offender map has %d entries but sdlcTerms has %d — keep them in lockstep", len(offenders), len(sdlcTerms))
	}
	for _, tm := range sdlcTerms {
		line, ok := offenders[tm.Name]
		if !ok {
			t.Fatalf("no offender fixture for SDLC token %q — add one so the token is proven to fire", tm.Name)
		}
		t.Run(tm.Name, func(t *testing.T) {
			files := baseline()
			files["core/worker/offender.go"] = "package worker\n\n" + line + "\nfunc x() {}\n"
			violations, _ := scanFixture(t, files)
			found := false
			for _, v := range violations {
				if v.term == tm.Name {
					found = true
				}
			}
			if !found {
				t.Fatalf("SDLC token %q did not fire on offender %q; got %+v", tm.Name, line, violations)
			}
		})
	}
}

// TestPassesOnCleanFixture is the acceptance-criteria clean case.
func TestPassesOnCleanFixture(t *testing.T) {
	violations, n := scanFixture(t, baseline())
	if n == 0 {
		t.Fatal("clean fixture must be non-vacuous")
	}
	if len(violations) != 0 {
		t.Fatalf("clean core fixture must have zero violations, got %+v", violations)
	}
}

// TestDoesNotFireOnCommandAndControlProse is the key precision case: the
// spelled-out security term must NOT fire (it is the malware sense used in
// core/executor/security_policy.go, not the weft backend).
func TestDoesNotFireOnCommandAndControlProse(t *testing.T) {
	files := baseline()
	files["core/executor/security_policy.go"] =
		"package executor\n\n// unrestricted egress could permit data exfiltration, command-and-control callbacks.\nfunc v() {}\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("spelled-out \"command-and-control\" must not fire, got %+v", violations)
	}
}

// TestDoesNotFireOnLowercaseC2Identifier: a lowercase c2 identifier is not the
// backend token (case-sensitive \bC2\b).
func TestDoesNotFireOnLowercaseC2Identifier(t *testing.T) {
	files := baseline()
	files["core/worker/ids.go"] = "package worker\n\nvar c2 = 0 // lowercase loop/index var\nfunc _() int { return c2 }\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("lowercase c2 identifier must not fire, got %+v", violations)
	}
}

// TestDoesNotFireOnHexByte: 0xC2 has no word boundary between x and C, so
// \bC2\b must not fire.
func TestDoesNotFireOnHexByte(t *testing.T) {
	files := baseline()
	files["core/worker/hex.go"] = "package worker\n\nvar b = 0xC2 // a byte value, not the backend\nfunc _() byte { return b }\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("0xC2 hex byte must not fire, got %+v", violations)
	}
}

// TestDoesNotFireOnUnderscoreConstant: MAX_C2 — '_' is a word char, so there is
// no boundary before C2 and \bC2\b must not fire.
func TestDoesNotFireOnUnderscoreConstant(t *testing.T) {
	files := baseline()
	files["core/worker/consts.go"] = "package worker\n\nconst MAX_C2 = 10 // underscore-joined, not the backend\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("MAX_C2 underscore constant must not fire, got %+v", violations)
	}
}

// TestDoesNotFireOnNearMisses: CloudRunner (no space/hyphen separator), GCStats
// (GCS + lowercase continuation, i.e. GC statistics), and storage.googleapis.com
// (a NEUTRAL egress/tarball test URL core legitimately uses) are near-misses that
// must NOT fire. NB: GCSBucket is deliberately NOT here — GCS + uppercase B is
// Google Cloud Storage and SHOULD fire (see TestFiresOnCamelCaseIdentifiers).
func TestDoesNotFireOnNearMisses(t *testing.T) {
	files := baseline()
	files["core/worker/nearmiss.go"] = "package worker\n\n" +
		"// CloudRunner is a neutral name; GCStats is GC statistics.\n" +
		"var url = \"https://storage.googleapis.com/bucket/ws.tar.gz\"\n" +
		"func _() string { return url }\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("near-miss tokens must not fire, got %+v", violations)
	}
}

// TestFiresOnCamelCaseIdentifiers proves the guard catches backend vocabulary
// that re-leaks as a CamelCase IDENTIFIER (not only as prose) — the leak form
// codex flagged. Each identifier below is a backend name and must fire.
func TestFiresOnCamelCaseIdentifiers(t *testing.T) {
	cases := map[string]string{ // identifier -> expected token
		"C2StatusEndpoint":   "C2",
		"GCSBucket":          "GCS",
		"GCPProject":         "GCP",
		"FirestoreStore":     "Firestore",
		"BigQuerySink":       "BigQuery",
		"gcloudClient":       "gcloud",
		"GoogleCloudBackend": "Google Cloud",
	}
	for ident, wantTerm := range cases {
		t.Run(ident, func(t *testing.T) {
			files := baseline()
			files["core/worker/ident.go"] = "package worker\n\ntype " + ident + " struct{}\n"
			violations, _ := scanFixture(t, files)
			found := false
			for _, v := range violations {
				if v.term == wantTerm {
					found = true
				}
			}
			if !found {
				t.Fatalf("CamelCase identifier %q must fire token %q, got %+v", ident, wantTerm, violations)
			}
		})
	}
}

// TestAllowTokenSuppresses: a load-bearing exception on the same line is
// suppressed by the escape token.
func TestAllowTokenSuppresses(t *testing.T) {
	files := baseline()
	files["core/worker/exception.go"] =
		"package worker\n\n// completed in C2 // weft:allow-core-vocab KB: selftest fixture\nfunc _() {}\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("allow-token line must be suppressed, got %+v", violations)
	}
}

// TestAllowTokenIsLineScoped: the escape on one line must NOT suppress an
// offender on the NEXT line (the escape is line-scoped, not block/file scoped).
func TestAllowTokenIsLineScoped(t *testing.T) {
	files := baseline()
	files["core/worker/scoped.go"] = "package worker\n\n" +
		"// completed in C2 // weft:allow-core-vocab KB: allowed here\n" +
		"// but this C2 reference on the next line is still a leak\n" +
		"func _() {}\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 1 || violations[0].term != "C2" {
		t.Fatalf("escape must suppress only its own line; the next-line C2 must still fire, got %+v", violations)
	}
}

// TestSkipsGenerated: an offender in a generated file must be ignored.
func TestSkipsGenerated(t *testing.T) {
	files := baseline()
	files["core/worker/client.gen.go"] = "package worker\n\n// generated C2 client\nfunc _() {}\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("generated-file offenders must be ignored, got %+v", violations)
	}
}

// TestSkipsVendorAndTestdata: offenders under vendor/, node_modules/, or
// testdata/ under core/ must be ignored.
func TestSkipsVendorAndTestdata(t *testing.T) {
	for _, dir := range []string{"vendor", "node_modules", "testdata"} {
		t.Run(dir, func(t *testing.T) {
			files := baseline()
			files["core/worker/"+dir+"/x/off.go"] = "package x\n\n// completed in C2\nfunc _() {}\n"
			violations, _ := scanFixture(t, files)
			if len(violations) != 0 {
				t.Fatalf("offender under core/worker/%s must be ignored, got %+v", dir, violations)
			}
		})
	}
}

// TestScansTestFiles: neutrality applies to core's own tests, so an offender in
// a _test.go file under core/ must fire.
func TestScansTestFiles(t *testing.T) {
	files := baseline()
	files["core/worker/leak_test.go"] = "package worker\n\n// completed in C2\nfunc _() {}\n"

	violations, _ := scanFixture(t, files)
	if len(violations) != 1 || violations[0].term != "C2" {
		t.Fatalf("a C2 reference in a core _test.go must fire, got %+v", violations)
	}
}

// TestVacuousFailsLoud: a core dir that yields no .go files must be reported as
// vacuous (filesScanned == 0) — the fail-loud condition main() turns into exit 2.
func TestVacuousFailsLoud(t *testing.T) {
	files := map[string]string{
		"core/README.md":          "# core\n",
		"core/worker/notes.txt":   "not a go file with C2 in it\n",
		"core/testdata/skip/x.go": "package skip\n// C2\n",
		"core/vendor/dep/y.go":    "package dep\n// C2\n",
	}
	violations, n := scanFixture(t, files)
	if n != 0 {
		t.Fatalf("expected zero .go files scanned (vacuous), got %d", n)
	}
	if len(violations) != 0 {
		t.Fatalf("expected no violations from a vacuous tree, got %+v", violations)
	}
}

// TestCommandRejectsOffender is the acceptance-criteria proof at the COMMAND
// level: run() (the exact pass/fail + exit-code logic main() delegates to) must
// return exit code 1 on a tree whose core/ contains a C2 offender. A broken run()
// that returned 0 on violations would fail here — this closes the gap that a
// scanCore-only test leaves (scanCore returning rows does not prove the command
// exits non-zero).
func TestCommandRejectsOffender(t *testing.T) {
	root := writeCoreTree(t, map[string]string{
		"core/worker/loop.go":     cleanCoreSrc,
		"core/worker/workflow.go": "package worker\n\n// mark the task completed in C2\nfunc done() {}\n",
	})
	if code := run(root); code != 1 {
		t.Fatalf("run() must exit 1 (reject) on a C2 offender, got %d", code)
	}
}

func TestCommandRejectsSDLCOffender(t *testing.T) {
	root := writeCoreTree(t, map[string]string{
		"core/worker/loop.go": cleanCoreSrc,
		"core/worker/plan.go": "package worker\n\n// pulled from the backlog\nfunc done() {}\n",
	})
	if code := run(root); code != 1 {
		t.Fatalf("run() must exit 1 (reject) on an SDLC offender, got %d", code)
	}
}

func TestSprintTokenDoesNotFireOnFmtSprint(t *testing.T) {
	files := baseline()
	files["core/worker/fmtuse.go"] = `package worker

import "fmt"

func msgs() (string, string, string) {
	return fmt.Sprintf("n=%d", 1), fmt.Sprint("x"), fmt.Sprintln("y")
}
`

	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("fmt.Sprint/Sprintf/Sprintln must not fire the sprint token, got %+v", violations)
	}
}

func TestNeutralAbsenceUsesAreSuppressed(t *testing.T) {
	files := baseline()
	files["core/worker/absence.go"] = "package worker\n\n// entity terms task, release, journey, epic are absent // weft:allow-core-vocab\nfunc _() {}\n"
	violations, _ := scanFixture(t, files)
	if len(violations) != 0 {
		t.Fatalf("allow-token neutral absence line must be suppressed, got %+v", violations)
	}

	files = baseline()
	files["core/worker/absence.go"] = "package worker\n\n// entity terms task, release, journey, epic are absent\nfunc _() {}\n"
	violations, _ = scanFixture(t, files)
	if len(violations) == 0 {
		t.Fatal("neutral absence line without allow-token must produce at least one violation")
	}
}

// TestCommandPassesOnCleanTree: run() must exit 0 on a clean, non-vacuous tree.
func TestCommandPassesOnCleanTree(t *testing.T) {
	root := writeCoreTree(t, baseline())
	if code := run(root); code != 0 {
		t.Fatalf("run() must exit 0 on a clean tree, got %d", code)
	}
}

// TestCommandFailsLoudOnVacuous: run() must exit 2 when core/ yields no .go files.
func TestCommandFailsLoudOnVacuous(t *testing.T) {
	root := writeCoreTree(t, map[string]string{"core/README.md": "# core\n"})
	if code := run(root); code != 2 {
		t.Fatalf("run() must exit 2 (fail loud) on a vacuous tree, got %d", code)
	}
}

// TestRealCoreTreePasses is the committed-tree guardrail (AC clean-tree): scanning
// the ACTUAL core/ tree must yield zero violations AND be non-vacuous
// (filesScanned > 0), so `go test` alone proves the real tree is clean — not just
// the synthetic fixtures.
func TestRealCoreTreePasses(t *testing.T) {
	root := repoRoot(t)
	violations, n, err := scanCore(root)
	if err != nil {
		t.Fatalf("scanCore(real): %v", err)
	}
	if n == 0 {
		t.Fatalf("real core/ tree yielded zero .go files (vacuous — core moved/renamed?)")
	}
	if len(violations) != 0 {
		t.Fatalf("real core/ tree must be clean, got %d violation(s): %+v", len(violations), violations)
	}
}

// repoRoot returns the repository root by walking up from the test's working
// directory (tools/lint-core-vocab) until it finds go.mod.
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
