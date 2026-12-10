package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/tools/lintvocab"
)

// writeFile materializes rel under tmp and returns (tmpRoot, rel).
func writeFile(t *testing.T, rel, src string) (string, string) {
	t.Helper()
	root := t.TempDir()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, rel
}

// TestScanFile_EachTokenFires proves every shared backend token fires on a
// representative offender line in a Markdown doc.
func TestScanFile_EachTokenFires(t *testing.T) {
	offenders := map[string]string{
		"C2":           "The C2 decides whether to reassign.",
		"c2client":     "It calls c2client to reach the fleet.",
		"Cloud Run":    "Deployed as a Cloud Run Job.",
		"GCS":          "Archived to a GCS bucket.",
		"Firestore":    "Stored in the Firestore suspended_contexts collection.",
		"Firebase":     "Verified as a Firebase ID token.",
		"BigQuery":     "One row per review in BigQuery.",
		"gcloud":       "Run gcloud to deploy.",
		"GCP":          "Hosted on GCP.",
		"Google Cloud": "Backed by Google Cloud.",
	}
	terms := lintvocab.BackendTerms()
	if len(offenders) != len(terms) {
		t.Fatalf("offender map has %d entries but BackendTerms has %d — keep them in lockstep", len(offenders), len(terms))
	}
	for _, tm := range terms {
		line, ok := offenders[tm.Name]
		if !ok {
			t.Fatalf("no offender fixture for token %q", tm.Name)
		}
		t.Run(tm.Name, func(t *testing.T) {
			root, rel := writeFile(t, "docs/off.md", "# Doc\n\n"+line+"\n")
			vs, err := scanFile(root, rel)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, v := range vs {
				if v.term == tm.Name {
					found = true
				}
			}
			if !found {
				t.Fatalf("token %q did not fire on %q; got %+v", tm.Name, line, vs)
			}
		})
	}
}

// TestScanFile_LowercaseCodeSymbolsSurvive: accurate lowercase host code-symbol
// references (a `worker:c2` capability, a `pkg/c2/...` path) are NOT provider
// leaks and must not fire — that is what lets neutralized docs keep them.
func TestScanFile_LowercaseCodeSymbolsSurvive(t *testing.T) {
	root, rel := writeFile(t, "docs/x.md",
		"# Doc\n\nSame path cloud `worker:remote`/`worker:c2` uses; see `pkg/c2/gen` and\n"+
			"`daemon_worker_c2_plugin_backend.go`; the c2 handlers ship to both repos.\n")
	vs, err := scanFile(root, rel)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 0 {
		t.Fatalf("lowercase c2 code symbols must not fire, got %+v", vs)
	}
}

// TestScanFile_AbsolutePathReportsViolation pins that an absolute selftest path
// is opened verbatim and retained verbatim in the reported violation.
func TestScanFile_AbsolutePathReportsViolation(t *testing.T) {
	root, rel := writeFile(t, "offender.md", "# Offender\n\nThis doc names Firestore.\n")
	abs := filepath.Join(root, rel)
	vs, err := scanFile(".", abs)
	if err != nil {
		t.Fatalf("scanFile() must open an absolute path verbatim: %v", err)
	}
	if len(vs) != 1 || vs[0].term != "Firestore" {
		t.Fatalf("absolute-path offender must report the Firestore violation, got %+v", vs)
	}
	if vs[0].file != abs {
		t.Fatalf("violation file = %q, want absolute path %q", vs[0].file, abs)
	}
}

// TestAcceptedPathsAreKnown pins the accepted-historical exclusion set so a
// silent addition/removal is caught in review. Update this list AND the PR
// rationale together.
func TestAcceptedPathsAreKnown(t *testing.T) {
	want := []string{
		"docs/superpowers/specs/2026-03-23-multi-executor-routing-design.md",
		"docs/superpowers/specs/2026-04-07-local-worker-queue-separation-design.md",
		"docs/audits/v7.17-weft-local-field-diff.md",
	}
	if len(acceptedPaths) != len(want) {
		t.Fatalf("acceptedPaths has %d entries, want %d: %v", len(acceptedPaths), len(want), acceptedPaths)
	}
	for _, p := range want {
		if reason, ok := acceptedPaths[p]; !ok || reason == "" {
			t.Fatalf("accepted path %q missing or has empty rationale", p)
		}
	}
}

// TestAcceptedPathsAreDatedRecords ties this guard's narrow accepted list to the
// shared dated-record class (lintvocab.DatedRecordReason) that every
// documentation guard uses, so the two guards cannot disagree about what a
// historical record is. The list stays explicit: only these records are excused.
func TestAcceptedPathsAreDatedRecords(t *testing.T) {
	for p := range acceptedPaths {
		if _, ok := lintvocab.DatedRecordReason(p); !ok {
			t.Errorf("accepted path %q is not a dated record under lintvocab.DatedRecordReason", p)
		}
	}
}

// TestRun_RejectsInjectedOffender is the acceptance-criteria proof at the
// COMMAND level: an intentionally-leaky doc injected via LINT_DOCS_VOCAB_EXTRA_FILES
// must make run() exit 1. This exercises the exact gate path the Makefile
// selftest uses.
//
// The injected doc is written into a TEMP root, not the checked-out tree. The
// scan root must be a git work tree (trackedMarkdown shells `git ls-files`), so
// the temp root is `git init`-ed with empty docs/ and specs/ — the extra file
// carries the scanned count, so the result is not vacuous. Writing the offender
// into the repository raced every other package that walks the real tree under
// `go test`: a walker could list the file and then fail with "no such file or
// directory" when the cleanup removed it.
func TestRun_RejectsInjectedOffender(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "specs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", root, "init").CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v\n%s", root, err, out)
	}
	rel := filepath.Join("tools", "lint-docs-vocab", "_offender_selftest.md")
	abs := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("# Offender\n\nThis doc names Firestore and a Pub/Sub topic.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("LINT_DOCS_VOCAB_EXTRA_FILES", rel)

	// Poll the real checkout while the guard runs: the offender must never be
	// observed there. A tight os.Stat loop, not a ticker — the window is short.
	stray := filepath.Join(repoRoot(t), rel)
	poll := startRealTreePoll(stray)
	code := run(root)
	observed := poll.stop()
	if code != 1 {
		t.Fatalf("run() must exit 1 on an injected offender, got %d", code)
	}
	if observed {
		t.Fatalf("injected offender was observed inside the repository during the run: %s", stray)
	}
	if _, err := os.Stat(stray); !os.IsNotExist(err) {
		t.Fatalf("injected offender must not be written into the repository: %s exists (err=%v)", stray, err)
	}
}

// realTreePoll polls a path in the real checkout on its own goroutine.
// startRealTreePoll returns it primed and running; stop() halts it and reports
// whether the path was ever observed.
type realTreePoll struct {
	mu       sync.Mutex
	observed bool
	stop     func() bool
}

// startRealTreePoll starts a tight os.Stat poller over path. A tight loop, not
// a ticker: the window is short enough that a coarse poll can miss it.
func startRealTreePoll(path string) *realTreePoll {
	p := &realTreePoll{}
	stopped := make(chan struct{})
	done := make(chan struct{})
	started := make(chan struct{})
	go func() {
		defer close(done)
		first := true
		for {
			select {
			case <-stopped:
				return
			default:
			}
			if first {
				first = false
				close(started)
			}
			if _, err := os.Stat(path); err == nil {
				p.mu.Lock()
				p.observed = true
				p.mu.Unlock()
			}
		}
	}()
	<-started
	p.stop = func() bool {
		close(stopped)
		<-done
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.observed
	}
	return p
}

// TestRun_AbsoluteInjectedOffenderExitsOne pins that an absolute injected
// offender is scanned as a real violation rather than failing to open.
func TestRun_AbsoluteInjectedOffenderExitsOne(t *testing.T) {
	root, rel := writeFile(t, "offender.md", "# Offender\n\nThis doc names Firestore.\n")
	abs := filepath.Join(root, rel)
	t.Setenv("LINT_DOCS_VOCAB_EXTRA_FILES", abs)
	if code := run(repoRoot(t)); code != 1 {
		t.Fatalf("run() on an absolute injected offender = %d, want 1; exit 2 means the guard never opened the file", code)
	}
}

// TestRun_MissingInjectedFileExitsTwo pins that genuine injected-file open
// failures remain operational errors distinguishable from vocabulary leaks.
func TestRun_MissingInjectedFileExitsTwo(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.md")
	t.Setenv("LINT_DOCS_VOCAB_EXTRA_FILES", missing)
	if code := run(repoRoot(t)); code != 2 {
		t.Fatalf("run() on a missing injected file = %d, want 2 for an operational/file-open failure", code)
	}
}

// TestEnsureScanRootsExist_FailsClosedOnMissingRoot pins the ACCEPTED-scope
// guardrail added for the guard-scope sweep: scanRoots IS the policy authority
// for this guard (docs/ and specs/ are the declared public-doc trees), but a
// root that has been moved or renamed must REFUSE (exit 2) rather than let the
// walk resolve to nothing and report OK over zero docs.
func TestEnsureScanRootsExist_FailsClosedOnMissingRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := ensureScanRootsExist(root, scanRoots)
	if err == nil {
		t.Fatal("ensureScanRootsExist(missing specs/) = nil, want an error")
	}
	if !strings.Contains(err.Error(), "refusing to scan a scope that resolves to nothing") {
		t.Fatalf("missing-root error does not name the cause: %v", err)
	}
	// The real tree declares both roots and must pass.
	if err := ensureScanRootsExist(repoRoot(t), scanRoots); err != nil {
		t.Fatalf("ensureScanRootsExist(real tree) = %v, want nil", err)
	}
}

// repoRoot walks up from the test's working directory until it finds go.mod.
// TestRun_RealTreeClean is the committed-tree guardrail: scanning the ACTUAL
// docs/ + specs/ trees must be clean and non-vacuous, so `go test` alone proves
// the real record carries no provider-product vocabulary (outside accepted
// paths).
func TestRun_RealTreeClean(t *testing.T) {
	if code := run(repoRoot(t)); code != 0 {
		t.Fatalf("run() on the real docs/specs tree must exit 0 (clean), got %d", code)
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
