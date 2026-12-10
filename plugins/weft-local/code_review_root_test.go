package weftlocal_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// codeReviewResp is the subset of the code/review response envelope the tests
// assert on. The handler reads the named code_files from disk and runs the
// static gate over their content; the findings reference the caller's path.
type codeReviewResp struct {
	Status      string `json:"status"`
	Disposition string `json:"disposition"`
	Source      string `json:"source"`
	Provider    string `json:"provider"`
	Mode        string `json:"mode"`
	Findings    []struct {
		Severity string `json:"severity"`
		Message  string `json:"message"`
	} `json:"findings"`
}

// newCodeReviewPlugin builds an in-memory plugin (no SQLite file needed for
// code review — the handler only touches the filesystem) scoped to the given
// project root and review-roots allowlist.
func newCodeReviewPlugin(t *testing.T, projectRoot string, reviewRoots []string) *weftlocal.Plugin {
	t.Helper()
	opts := []weftlocal.Option{weftlocal.WithProjectRoot(projectRoot)}
	if reviewRoots != nil {
		opts = append(opts, weftlocal.WithReviewRoots(reviewRoots))
	}
	p, err := weftlocal.New(filepath.Join(t.TempDir(), "weft.db"), opts...)
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func codeReview(t *testing.T, p *weftlocal.Plugin, args map[string]any) (json.RawMessage, error) {
	t.Helper()
	args["action"] = "review"
	body, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return p.HandleRequest(context.Background(), "code", body)
}

// TestCodeReview_EmitsLocalSourceProvenance is the Mode 1 fallback contract:
// the deterministic local code-review handler must tag its response with
// source "local" (and provider weft-local / mode local). This is the
// discriminator the host surfaces verbatim and that lets callers and tests
// tell a deterministic local review apart from a cloud one — the cloud
// provider returns a non-local source (e.g. "cloud:code_review"). Keeping the
// two providers' provenance contracts symmetric is what makes the cloud
// review path observable through the neutral host passthrough.
func TestCodeReview_EmitsLocalSourceProvenance(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "review.go")
	if err := os.WriteFile(file, []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "review_test.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write companion test: %v", err)
	}

	p := newCodeReviewPlugin(t, root, nil)

	res, err := codeReview(t, p, map[string]any{
		"code_files": file + "," + filepath.Join(root, "review_test.go"),
		"guidance":   "assert local provenance",
	})
	if err != nil {
		t.Fatalf("code review failed: %v", err)
	}
	var resp codeReviewResp
	if err := json.Unmarshal(res, &resp); err != nil {
		t.Fatalf("unmarshal response: %v\nraw: %s", err, res)
	}
	if resp.Source != "local" {
		t.Fatalf("source = %q, want %q; raw: %s", resp.Source, "local", res)
	}
	if resp.Provider != "weft-local" {
		t.Fatalf("provider = %q, want %q; raw: %s", resp.Provider, "weft-local", res)
	}
	if resp.Mode != "local" {
		t.Fatalf("mode = %q, want %q; raw: %s", resp.Mode, "local", res)
	}
}

// TestCodeReview_HonorsRootParam is the verbatim acceptance-criteria
// regression: a review invoked with root=<branch-worktree> must read the
// reviewed files from THAT worktree's tree, not from the daemon's project
// root (the operator's frozen-at-startup checkout, typically pristine main).
//
// Before the fix, the handler ignored root entirely and confined all
// code_files to p.projectRoot, so a file living only in the branch worktree
// was rejected as "escapes the project root" — inverting ground truth and
// producing the PR #520 false-CRITICAL class.
func TestCodeReview_HonorsRootParam(t *testing.T) {
	mainCheckout := t.TempDir()   // daemon's WEFT_PROJECT_ROOT — pristine main
	branchWorktree := t.TempDir() // the feature branch, outside the project root

	// The branch worktree has a clean, finding-free file plus its companion
	// test (so the static gate's "missing companion test" check is satisfied
	// and any residual finding genuinely indicates the wrong tree was read).
	// The main checkout does NOT contain this file at all (the "deleted on
	// branch / present on branch only" shape) — confining to mainCheckout
	// would reject it.
	branchFile := filepath.Join(branchWorktree, "review.go")
	if err := os.WriteFile(branchFile, []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write branch file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(branchWorktree, "review_test.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write branch companion test: %v", err)
	}

	// branchWorktree is in the allowlist; mainCheckout is the project root.
	p := newCodeReviewPlugin(t, mainCheckout, []string{branchWorktree})

	res, err := codeReview(t, p, map[string]any{
		"root":       branchWorktree,
		"code_files": branchFile + "," + filepath.Join(branchWorktree, "review_test.go"),
		"guidance":   "review the branch worktree file",
	})
	if err != nil {
		t.Fatalf("code review with root=<worktree> failed (file should be read from the worktree, not rejected): %v", err)
	}

	var resp codeReviewResp
	if err := json.Unmarshal(res, &resp); err != nil {
		t.Fatalf("unmarshal response: %v\nraw: %s", err, res)
	}
	if resp.Status == "" {
		t.Fatalf("expected a review status, got empty; raw: %s", res)
	}
	// The branch file is clean, so the review must not invent findings from a
	// stale/other tree. Any finding here would mean the wrong bytes were read.
	if len(resp.Findings) != 0 {
		t.Fatalf("clean branch file produced findings (wrong tree read?): %+v", resp.Findings)
	}
}

// TestCodeReview_RootSeesBranchContentNotMainContent proves the diff is taken
// against the worktree's state: the SAME relative path exists in both trees
// with DIFFERENT content. With root=<worktree>, the worktree's (clean) content
// must be what is reviewed, not the main checkout's (dirty) content.
func TestCodeReview_RootSeesBranchContentNotMainContent(t *testing.T) {
	mainCheckout := t.TempDir()
	branchWorktree := t.TempDir()

	// Main checkout's copy has a hardcoded secret-like finding trigger.
	mainFile := filepath.Join(mainCheckout, "review.go")
	if err := os.WriteFile(mainFile, []byte("package x\n\nconst password = \"hunter2supersecret\"\n"), 0o600); err != nil {
		t.Fatalf("write main file: %v", err)
	}
	// Branch worktree's copy is clean (the secret was removed on the branch).
	branchFile := filepath.Join(branchWorktree, "review.go")
	if err := os.WriteFile(branchFile, []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write branch file: %v", err)
	}

	p := newCodeReviewPlugin(t, mainCheckout, []string{branchWorktree})

	res, err := codeReview(t, p, map[string]any{
		"root":       branchWorktree,
		"code_files": branchFile,
		"guidance":   "branch removed the secret; review must see the clean branch content",
	})
	if err != nil {
		t.Fatalf("code review failed: %v", err)
	}
	var resp codeReviewResp
	if err := json.Unmarshal(res, &resp); err != nil {
		t.Fatalf("unmarshal: %v\nraw: %s", err, res)
	}
	for _, f := range resp.Findings {
		if strings.Contains(strings.ToLower(f.Message), "secret") ||
			strings.Contains(strings.ToLower(f.Message), "password") {
			t.Fatalf("review surfaced a secret finding from the MAIN checkout content; "+
				"the branch worktree content is clean — wrong tree was read. finding: %+v", f)
		}
	}
}

// TestCodeReview_RootOutsideAllowlistRejected proves the fix does NOT widen
// the read surface: a root that clears neither the project root nor the
// review_roots allowlist must be rejected.
func TestCodeReview_RootOutsideAllowlistRejected(t *testing.T) {
	mainCheckout := t.TempDir()
	allowed := t.TempDir()
	forbidden := t.TempDir() // not project root, not in allowlist

	f := filepath.Join(forbidden, "review.go")
	if err := os.WriteFile(f, []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	p := newCodeReviewPlugin(t, mainCheckout, []string{allowed})

	_, err := codeReview(t, p, map[string]any{
		"root":       forbidden,
		"code_files": f,
		"guidance":   "root outside allowlist must be rejected",
	})
	if err == nil {
		t.Fatal("expected rejection for root outside the allowlist, got success")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "root") {
		t.Fatalf("rejection should mention the root parameter, got: %v", err)
	}
}

// TestCodeReview_RelativeRootRejected proves a relative root is rejected with
// an absolute-path diagnostic — a relative root would silently resolve against
// the daemon's frozen-at-startup cwd, re-opening the stale-tree class on a
// different parameter (mirrors tools/code.go TestCodeReview_RelativeRootRejected).
func TestCodeReview_RelativeRootRejected(t *testing.T) {
	mainCheckout := t.TempDir()
	p := newCodeReviewPlugin(t, mainCheckout, []string{t.TempDir()})

	_, err := codeReview(t, p, map[string]any{
		"root":       "./worktree",
		"code_files": filepath.Join(mainCheckout, "review.go"),
		"guidance":   "relative root must be rejected",
	})
	if err == nil {
		t.Fatal("expected rejection for relative root, got success")
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "root") || !strings.Contains(msg, "absolute") {
		t.Fatalf("rejection should explain the absolute-path requirement for root, got: %v", err)
	}
}

// TestCodeReview_SymlinkRootConfinedToResolvedTarget proves the confinement
// anchor is the single symlink-resolved form of the approved root (the TOCTOU
// fix): a symlinked root is allowed only because its resolved target is in the
// allowlist, and code_files are confined to that resolved target. A file that
// is NOT under the resolved target is rejected, proving the resolved root —
// not the raw symlink path — is the anchor used for confinement.
func TestCodeReview_SymlinkRootConfinedToResolvedTarget(t *testing.T) {
	mainCheckout := t.TempDir()
	realWorktree := t.TempDir() // the genuine allowlisted target
	otherDir := t.TempDir()     // outside the allowlist

	// A symlink whose target is the allowlisted worktree.
	linkRoot := filepath.Join(t.TempDir(), "link-to-worktree")
	if err := os.Symlink(realWorktree, linkRoot); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	inFile := filepath.Join(realWorktree, "review.go")
	if err := os.WriteFile(inFile, []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write in-target file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realWorktree, "review_test.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write companion: %v", err)
	}
	outFile := filepath.Join(otherDir, "evil.go")
	if err := os.WriteFile(outFile, []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write out file: %v", err)
	}

	// Allowlist the RESOLVED target (not the symlink path).
	p := newCodeReviewPlugin(t, mainCheckout, []string{realWorktree})

	// File under the resolved target is accepted via the symlinked root.
	if _, err := codeReview(t, p, map[string]any{
		"root":       linkRoot,
		"code_files": inFile + "," + filepath.Join(realWorktree, "review_test.go"),
		"guidance":   "symlinked root, file under resolved target",
	}); err != nil {
		t.Fatalf("file under the symlink-resolved target should be accepted: %v", err)
	}

	// File OUTSIDE the resolved target is rejected even though the symlinked
	// root was approved — proves the resolved target is the confinement anchor.
	if _, err := codeReview(t, p, map[string]any{
		"root":       linkRoot,
		"code_files": outFile,
		"guidance":   "file outside the resolved target must be rejected",
	}); err == nil {
		t.Fatal("file outside the symlink-resolved target should be rejected")
	}
}

// TestCodeReview_NoRootPreservesProjectRootBehavior proves that when root is
// omitted the handler behaves exactly as before: files are confined to the
// project root, and a file outside it is rejected.
func TestCodeReview_NoRootPreservesProjectRootBehavior(t *testing.T) {
	mainCheckout := t.TempDir()
	outside := t.TempDir()

	// File inside the project root is accepted.
	inFile := filepath.Join(mainCheckout, "review.go")
	if err := os.WriteFile(inFile, []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write in-root file: %v", err)
	}
	// File outside the project root is rejected when no root is supplied.
	outFile := filepath.Join(outside, "review.go")
	if err := os.WriteFile(outFile, []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write out-of-root file: %v", err)
	}

	p := newCodeReviewPlugin(t, mainCheckout, nil)

	if _, err := codeReview(t, p, map[string]any{
		"code_files": inFile,
		"guidance":   "in-root file, no root param",
	}); err != nil {
		t.Fatalf("in-root file with no root should be accepted: %v", err)
	}

	if _, err := codeReview(t, p, map[string]any{
		"code_files": outFile,
		"guidance":   "out-of-root file, no root param, must be rejected",
	}); err == nil {
		t.Fatal("out-of-root file with no root should be rejected (project-root confinement preserved)")
	}
}

// TestCodeReview_AcceptsJSONArrayCodeFiles proves the stdio handler accepts
// code_files as a JSON array of strings (the preferred encoding), and that a
// path whose DIRECTORY contains a comma — which the legacy comma-separated
// encoding cannot represent — is read correctly. With comma-splitting the
// "a,b" segment would be torn into two bogus paths and the review would fail.
func TestCodeReview_AcceptsJSONArrayCodeFiles(t *testing.T) {
	root := t.TempDir()
	// A subdirectory whose name legally contains a comma.
	commaDir := filepath.Join(root, "feature-a,b")
	if err := os.MkdirAll(commaDir, 0o755); err != nil {
		t.Fatalf("mkdir comma dir: %v", err)
	}
	f := filepath.Join(commaDir, "review.go")
	if err := os.WriteFile(f, []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(commaDir, "review_test.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write companion test: %v", err)
	}

	p := newCodeReviewPlugin(t, root, nil)

	jsonArray, err := json.Marshal([]string{f, filepath.Join(commaDir, "review_test.go")})
	if err != nil {
		t.Fatalf("marshal json array: %v", err)
	}

	res, err := codeReview(t, p, map[string]any{
		"code_files": string(jsonArray),
		"guidance":   "json array code_files with comma in directory name",
	})
	if err != nil {
		t.Fatalf("code review with JSON-array code_files failed (comma path should be read intact): %v", err)
	}

	var resp codeReviewResp
	if err := json.Unmarshal(res, &resp); err != nil {
		t.Fatalf("unmarshal response: %v\nraw: %s", err, res)
	}
	if resp.Status == "" {
		t.Fatalf("expected a review status, got empty; raw: %s", res)
	}
	if len(resp.Findings) != 0 {
		t.Fatalf("clean file produced findings (comma path split / wrong bytes read?): %+v", resp.Findings)
	}
}

// TestCodeReview_RejectsOverCapFile proves the in-root large-file DoS is
// closed: an in-root file whose size exceeds the (env-lowered) cumulative
// byte cap is rejected with the cap diagnostic. The file clears the CL1 #684
// root-confinement check, so without the cap it would be slurped whole into
// the plugin process — the rejection is the only thing preventing the
// unbounded allocation.
func TestCodeReview_RejectsOverCapFile(t *testing.T) {
	t.Setenv("WEFT_REVIEW_MAX_BYTES", "1024")

	root := t.TempDir()
	big := make([]byte, 4096) // 4 KiB > 1 KiB cap
	for i := range big {
		big[i] = 'x'
	}
	bigFile := filepath.Join(root, "big.go")
	if err := os.WriteFile(bigFile, big, 0o600); err != nil {
		t.Fatalf("write over-cap file: %v", err)
	}

	p := newCodeReviewPlugin(t, root, nil)

	_, err := codeReview(t, p, map[string]any{
		"code_files": bigFile,
		"guidance":   "over-cap in-root file must be rejected",
	})
	if err == nil {
		t.Fatal("over-cap in-root file was accepted; the byte cap did not reject it")
	}
	for _, want := range []string{"1024-byte in-memory cap", "4096", "WEFT_REVIEW_MAX_BYTES"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("over-cap error missing substring %q in:\n%s", want, err.Error())
		}
	}
}

// TestCodeReview_OverCapFileRejectedBeforeReadWhole proves the rejection
// happens on the Stat path, BEFORE os.ReadFile allocates the file content.
// The over-cap file is made unreadable (mode 0): if the handler reached
// os.ReadFile it would surface a permission error; getting the cap
// diagnostic instead proves Stat+PreCheck rejected it without reading the
// bytes into memory. (POSIX-only — Windows file permissions don't model an
// unreadable-but-statable regular file the same way.)
func TestCodeReview_OverCapFileRejectedBeforeReadWhole(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unreadable-but-statable file semantics require POSIX permission bits")
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root: mode-0 file is still readable, so the before-read proof is moot")
	}
	t.Setenv("WEFT_REVIEW_MAX_BYTES", "1024")

	root := t.TempDir()
	big := make([]byte, 4096)
	for i := range big {
		big[i] = 'x'
	}
	bigFile := filepath.Join(root, "big.go")
	if err := os.WriteFile(bigFile, big, 0o600); err != nil {
		t.Fatalf("write over-cap file: %v", err)
	}
	// Strip all read permission. os.Stat still succeeds (stat needs only
	// directory traverse + the inode); os.ReadFile would fail with EACCES.
	if err := os.Chmod(bigFile, 0o000); err != nil {
		t.Fatalf("chmod 000: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(bigFile, 0o600) })

	p := newCodeReviewPlugin(t, root, nil)

	_, err := codeReview(t, p, map[string]any{
		"code_files": bigFile,
		"guidance":   "over-cap unreadable file must be rejected on the stat path",
	})
	if err == nil {
		t.Fatal("over-cap unreadable file was accepted; cap did not reject it")
	}
	if !strings.Contains(err.Error(), "in-memory cap") {
		t.Fatalf("expected the cap diagnostic (proving rejection BEFORE os.ReadFile), got a different error "+
			"(the handler reached the read path): %v", err)
	}
	if strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("handler reached os.ReadFile (permission error) instead of rejecting on the stat path: %v", err)
	}
}

// TestCodeReview_ReviewRootResolutionCachedAtInit proves the trusted
// review-root allowlist is symlink-resolved ONCE at plugin construction and
// cached — not re-EvalSymlinks'd on every code.review request. The proof is a
// post-init symlink repoint: the allowlist entry is a symlink resolved at init,
// then the symlink is repointed to a different directory AFTER construction. A
// request that clears the ORIGINAL (cached) target must still be honored,
// because the boundary was frozen at startup. If the handler re-resolved the
// allowlist symlink per request, the repointed target would no longer contain
// the requested root and the request would be rejected — so a passing request
// here can ONLY mean the resolution was cached at init.
//
// Freezing the boundary at startup is also the safer posture: a symlink
// repointed at runtime cannot widen the allowlist to a new location.
func TestCodeReview_ReviewRootResolutionCachedAtInit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink review-root caching proof requires POSIX symlink semantics")
	}

	realRoot := t.TempDir() // the genuine target the symlink points at during init
	otherDir := t.TempDir() // where the symlink is repointed AFTER init

	inFile := filepath.Join(realRoot, "review.go")
	if err := os.WriteFile(inFile, []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write in-target file: %v", err)
	}
	companion := filepath.Join(realRoot, "review_test.go")
	if err := os.WriteFile(companion, []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write companion test: %v", err)
	}

	// The allowlist entry is a SYMLINK to realRoot. At New() the plugin
	// resolves it once to realRoot and caches that canonical form.
	linkRoot := filepath.Join(t.TempDir(), "review-root-link")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	p := newCodeReviewPlugin(t, t.TempDir(), []string{linkRoot})

	// Baseline: a request whose root is the real (resolved) target is honored
	// via the cached allowlist entry.
	if _, err := codeReview(t, p, map[string]any{
		"root":       realRoot,
		"code_files": inFile + "," + companion,
		"guidance":   "baseline: root within the cached allowlist target",
	}); err != nil {
		t.Fatalf("baseline request within the cached review-root target failed: %v", err)
	}

	// Repoint the allowlist symlink AFTER init. If the allowlist were resolved
	// per request, linkRoot would now resolve to otherDir and realRoot would no
	// longer clear it.
	if err := os.Remove(linkRoot); err != nil {
		t.Fatalf("remove symlink: %v", err)
	}
	if err := os.Symlink(otherDir, linkRoot); err != nil {
		t.Fatalf("repoint symlink: %v", err)
	}

	res, err := codeReview(t, p, map[string]any{
		"root":       realRoot,
		"code_files": inFile + "," + companion,
		"guidance":   "post-repoint: cached allowlist resolution must still honor the original target",
	})
	if err != nil {
		t.Fatalf("request within the ORIGINAL cached review-root target was rejected after the "+
			"symlink was repointed — the allowlist resolution is being recomputed per request instead "+
			"of cached at init: %v", err)
	}
	var resp codeReviewResp
	if err := json.Unmarshal(res, &resp); err != nil {
		t.Fatalf("unmarshal response: %v\nraw: %s", err, res)
	}
	if resp.Status == "" {
		t.Fatalf("expected a review status from the cached-root request, got empty; raw: %s", res)
	}
}

// TestCodeReview_CachedRootStillConfinesPerRequestPathEscape proves that
// caching the trusted allowlist resolution does NOT weaken the per-request
// TOCTOU confinement: each code_files entry is still resolved fresh and
// confined to the (per-request) approved root, so a code_files entry outside
// the approved root is rejected.
func TestCodeReview_CachedRootStillConfinesPerRequestPathEscape(t *testing.T) {
	realRoot := t.TempDir()
	inFile := filepath.Join(realRoot, "review.go")
	if err := os.WriteFile(inFile, []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write in-root file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realRoot, "review_test.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write companion: %v", err)
	}

	escapeDir := t.TempDir() // outside the approved root
	escapeFile := filepath.Join(escapeDir, "evil.go")
	if err := os.WriteFile(escapeFile, []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write escape file: %v", err)
	}

	p := newCodeReviewPlugin(t, t.TempDir(), []string{realRoot})

	_, err := codeReview(t, p, map[string]any{
		"root":       realRoot,
		"code_files": inFile + "," + escapeFile,
		"guidance":   "a code_files entry outside the approved root must be rejected even with a cached allowlist",
	})
	if err == nil {
		t.Fatal("a code_files entry outside the approved root was accepted; caching the allowlist " +
			"resolution must not weaken the per-request confinement check")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "escapes the review root") {
		t.Fatalf("rejection should be the per-request confinement error 'escapes the review root', got: %v", err)
	}
}
