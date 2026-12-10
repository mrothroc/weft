// Command lint-docs-vocab fails when a committed Markdown doc under docs/ or
// specs/ names a specific closed-source cloud backend — the cloud / C2 /
// Cloud-Run / Firestore / BigQuery / Pub-Sub / GCS vocabulary. weft is
// open-source-bound: public docs may say that a cloud/remote provider EXISTS
// and may document host-owned extension-point protocols, but they must not
// document the closed-source provider's Google Cloud PRODUCT internals (a
// Firestore collection schema, a Pub/Sub topic, a BigQuery table, a GCS URI,
// a Cloud Run Job) or its internal control-plane name ("C2") as first-class
// weft concepts.
//
// # Relationship to lint-core-vocab
//
// tools/lint-core-vocab enforces the SAME vocabulary on core/ Go source.
// Both guards consume the single source of truth in tools/lintvocab
// (lintvocab.BackendTerms / lintvocab.AllowToken), so the docs record and the
// neutral runner can never enforce divergent vocabularies. The regexes are
// case-sensitive for the ambiguous acronyms (C2, GCS, GCP), which is what lets
// accurate LOWERCASE host code-symbol references (a `worker:c2` capability, a
// `pkg/c2/...` path, a `daemon_worker_c2_plugin_backend.go` filename) remain in
// a neutralized doc — those are real host-owned identifiers in the OSS binary,
// not provider-product leaks.
//
// # What is scanned
//
// Every TRACKED (`git ls-files`) *.md file under docs/ and specs/, EXCEPT the
// accepted-historical / accepted-non-provider paths in acceptedPaths below.
// git ls-files lists only tracked files, so untracked local notes
// (AGENTS.local.md) are never scanned — the same scope contract as
// internal/scripts/lint-docs-identifiers. If the scan finds zero
// eligible files (docs/specs moved/renamed, or run from the wrong root) the
// tool exits 2 (fail loud) so the guard can never silently pass by scanning
// nothing.
//
// # Accepted paths (excluded, with recorded rationale)
//
// A small set of dated, point-in-time artifacts legitimately carry the
// vocabulary and are excluded (rewriting them would misrepresent the record):
// dated design-history specs and audit artifacts. Each entry names its
// reason. To hold the line, keep this list SHORT — prefer neutralizing a doc
// over excluding it.
//
// # Selftest input
//
// LINT_DOCS_VOCAB_EXTRA_FILES (newline/space/comma-separated) appends extra
// files to the scan WITHOUT requiring them to be tracked. Injected files may
// be absolute or repo-relative; absolute paths are opened verbatim. This lets
// the Makefile selftest feed an intentionally-leaky doc at a unique temp path
// through the real gate path and stay concurrency-safe.
//
// Exit codes: 0 = clean, 1 = one or more violations, 2 = operational/vacuous
// failure. Self-tests: tools/lint-docs-vocab/main_test.go (Makefile target
// lint-docs-vocab-selftest), following the lint-core-vocab convention.
package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"wefthq.dev/weft/tools/lintvocab"
)

// scanRoots are the repo-relative subtrees this guard scans. This list IS the
// policy authority for the guard: OSS-doc neutrality is a property of the two
// committed public-doc trees (docs/ and specs/), so the scope is stated here
// rather than derived (there is no other source that says which trees are
// public). ACCEPTED — see docs/architecture/guard-scope-inventory.md.
var scanRoots = []string{"docs", "specs"}

// ensureScanRootsExist fails closed (returns an error, exit 2) when a declared
// root is absent. Without it a moved/renamed docs tree would make the walk
// resolve to nothing and the guard would report OK having scanned no docs — the
// vacuity the filesScanned==0 check catches only for the whole set, not per root.
func ensureScanRootsExist(root string, roots []string) error {
	for _, rel := range roots {
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || !info.IsDir() {
			return fmt.Errorf("declared scan root %q is not a directory under %s; refusing to scan a scope that resolves to nothing", rel, root)
		}
	}
	return nil
}

// acceptedPaths are repo-relative Markdown files excluded from the scan. Each is
// a dated, point-in-time artifact (or a doc whose matched token is a
// non-provider label) where the vocabulary is legitimate. Keep this list SHORT.
var acceptedPaths = map[string]string{
	// Dated design-history specs (superpowers/specs archive).
	"docs/superpowers/specs/2026-03-23-multi-executor-routing-design.md":        "dated design-history spec",
	"docs/superpowers/specs/2026-04-07-local-worker-queue-separation-design.md": "dated design-history spec",
	// Dated audit artifact that quotes a real code comment verbatim as evidence;
	// altering the quoted evidence would undermine the audit record.
	"docs/audits/v7.17-weft-local-field-diff.md": "dated audit artifact quoting a code comment as evidence",
}

// violation is one backend-vocabulary hit.
type violation struct {
	file string
	line int
	term string
	why  string
	text string
}

// trackedMarkdown returns the repo-relative paths of every tracked *.md file
// under the given roots, via `git ls-files` (tracked files only — gitignored
// local docs are never listed).
func trackedMarkdown(root string, roots []string) ([]string, error) {
	args := append([]string{"-C", root, "ls-files", "-z"}, patterns(roots)...)
	out, err := exec.Command("git", args...).Output() //nolint:gosec // args are fixed literals
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var files []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			files = append(files, p)
		}
	}
	return files, nil
}

// patterns builds the git ls-files pathspecs. In a git pathspec `*` matches
// `/` too, so `docs/*.md` recursively lists every .md at any depth under docs/.
func patterns(roots []string) []string {
	ps := make([]string, 0, len(roots))
	for _, r := range roots {
		ps = append(ps, r+"/*.md")
	}
	return ps
}

// openDoc preserves absolute selftest paths verbatim; tracked and injected
// repo-relative paths remain rooted at the repository passed to the guard.
func openDoc(root, rel string) (*os.File, error) {
	p := rel
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, rel)
	}
	return os.Open(p) //nolint:gosec // rel comes from git ls-files / selftest env, not arbitrary input
}

// scanFile scans one Markdown file line-by-line and returns every forbidden-term
// hit not suppressed by the escape token on the same line.
func scanFile(root, rel string) ([]violation, error) {
	f, err := openDoc(root, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	terms := lintvocab.BackendTerms()
	var out []violation
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		text := scanner.Text()
		if strings.Contains(text, lintvocab.AllowToken) {
			continue
		}
		for _, t := range terms {
			if t.Re.MatchString(text) {
				out = append(out, violation{file: rel, line: lineNo, term: t.Name, why: t.Why, text: strings.TrimSpace(text)})
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// extraFiles parses LINT_DOCS_VOCAB_EXTRA_FILES into absolute-or-relative paths
// scanned in addition to the tracked set (selftest injection point).
func extraFiles() []string {
	raw := os.Getenv("LINT_DOCS_VOCAB_EXTRA_FILES")
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == ' ' || r == '\t' || r == ','
	})
	return fields
}

// scanDocs walks the tracked Markdown under scanRoots (plus any injected extra
// files), applies the shared vocabulary, and returns every violation plus the
// count of files actually scanned (for the vacuous fail-loud check).
func scanDocs(root string) (violations []violation, filesScanned int, err error) {
	if err := ensureScanRootsExist(root, scanRoots); err != nil {
		return nil, 0, err
	}
	tracked, err := trackedMarkdown(root, scanRoots)
	if err != nil {
		return nil, 0, err
	}
	for _, rel := range tracked {
		if _, ok := acceptedPaths[filepath.ToSlash(rel)]; ok {
			continue
		}
		filesScanned++
		vs, scanErr := scanFile(root, rel)
		if scanErr != nil {
			return nil, 0, scanErr
		}
		violations = append(violations, vs...)
	}
	// Extra (selftest) files are opened verbatim when absolute or relative to
	// root otherwise, and are NOT subject to the accepted-path exclusion.
	for _, rel := range extraFiles() {
		filesScanned++
		vs, scanErr := scanFile(root, rel)
		if scanErr != nil {
			return nil, 0, scanErr
		}
		violations = append(violations, vs...)
	}
	return violations, filesScanned, nil
}

func main() {
	os.Exit(run("."))
}

// run scans <root>/{docs,specs} and returns the process exit code: 0 = clean,
// 1 = one or more violations, 2 = operational/vacuous failure. main is just
// os.Exit(run(".")) so the self-test can assert the command's pass/fail
// behavior directly.
func run(root string) int {
	violations, filesScanned, err := scanDocs(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-docs-vocab:", err)
		return 2
	}

	if filesScanned == 0 {
		fmt.Fprintf(os.Stderr, "lint-docs-vocab: scanned ZERO tracked .md files under %v — the docs/specs trees were "+
			"moved/renamed or the guard is pointed at the wrong root (it would be vacuous). Update scanRoots in "+
			"tools/lint-docs-vocab/main.go.\n", scanRoots)
		return 2
	}

	if len(violations) == 0 {
		fmt.Printf("lint-docs-vocab: OK (%d tracked .md files under %v; no cloud/C2/Cloud-Run vocabulary)\n", filesScanned, scanRoots)
		return 0
	}

	sort.Slice(violations, func(i, j int) bool {
		if violations[i].file != violations[j].file {
			return violations[i].file < violations[j].file
		}
		if violations[i].line != violations[j].line {
			return violations[i].line < violations[j].line
		}
		return violations[i].term < violations[j].term
	})
	fmt.Fprintf(os.Stderr, "lint-docs-vocab: %d cloud/C2/Cloud-Run vocabulary leak(s) in committed docs/specs "+
		"(public docs must not name a specific closed-source cloud backend):\n", len(violations))
	for _, v := range violations {
		fmt.Fprintf(os.Stderr, "  %s:%d  names %q (%s): %s\n", v.file, v.line, v.term, v.why, v.text)
	}
	fmt.Fprintf(os.Stderr, "\nNeutralize the reference (say \"a remote provider / the active plugin\", keep the technical "+
		"meaning), RELOCATE a provider-internals doc to that provider's own repository, or — if it is a genuinely dated "+
		"historical artifact — add it to acceptedPaths in tools/lint-docs-vocab/main.go with a recorded reason.\n")
	return 1
}
