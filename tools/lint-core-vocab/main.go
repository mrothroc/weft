// Command lint-core-vocab fails when a Go source file under core/ names a
// specific cloud backend — cloud / C2 / Cloud-Run vocabulary. It keeps the
// domain-neutral runner (module wefthq.dev/weft/core) from silently re-leaking a
// backend name in a comment, string literal, or identifier.
//
// # Why this guard exists
//
// The core-neutrality invariant is: weft core owns no domain and must not name a
// specific backend. The v10 core-neutrality work removed the typed WorkerShape
// leak and the C2-worded comments from core/ (e.g. "mark the task completed in
// C2", "C2 status endpoint"). But no guard stopped that vocabulary from coming
// back:
//
//   - tools/lint-core-purity checks Go IMPORTS (a forbidden dependency edge), not
//     the free TEXT of comments/strings/identifiers. Those C2 leaks were
//     comment-level, so an import guard cannot see them.
//   - tools/lint-comment-id-leak scans comments for provenance IDs / internal
//     process terms, and tracked text for work-item IDs — not backend vocabulary.
//
// This guard closes that gate class: a raw-text scan of every .go file under
// core/ for a curated set of backend-vocabulary tokens.
//
// # Raw-text scan (not AST)
//
// Unlike tools/lint-table-ownership (which scans only string-literal VALUES via
// go/ast because it wants schema DDL and deliberately excludes comments), this
// guard scans each file's raw lines. The primary leak site is COMMENTS, and a
// token can equally re-leak into a string literal or an identifier (e.g. a
// c2Client field), so a uniform raw-line scan is both simpler and stricter here.
// Precision comes from the per-token regexes (word boundaries + case
// sensitivity), not from AST scoping.
//
// # Token set and precision
//
// Every token below was verified ABSENT from the clean core/ tree at
// introduction. Matching catches both prose (comments/strings) AND the
// CamelCase-leading identifier form of each token, because a backend name can
// re-leak as an identifier (e.g. C2StatusEndpoint, GCSBucket, FirestoreStore),
// not only as prose:
//
//   - Ambiguous acronyms (C2, GCS, GCP) are matched CASE-SENSITIVELY as
//     `\b<TOK>(?:[A-Z0-9]|\b)`: the leading word boundary + uppercase form fires
//     on a standalone acronym AND on a CamelCase identifier that STARTS with it
//     (C2Status, GCSBucket, GCPProject), while the case sensitivity + boundary
//     rule keep it off lowercase identifiers, hex bytes, and underscore
//     constants. A lowercase continuation (e.g. GCStats — GC statistics) does
//     NOT fire, which is exactly the desired split from GCSBucket.
//   - Distinctive product names (c2client, Cloud Run, Firestore, BigQuery,
//     gcloud, Google Cloud) are matched case-insensitively with a LEADING
//     boundary and no trailing boundary, so identifier suffixes fire too
//     (FirestoreStore, BigQuerySink, gcloudClient). They are distinctive enough
//     that a trailing word char is still the backend.
//
// Known, accepted limitations (documented, not overclaimed): a token embedded
// AFTER a lowercase letter with no boundary (e.g. UseC2) and the separator-less
// CamelCase "CloudRun" (Cloud Run requires the space/hyphen so "CloudRunner"
// does not false-positive) are not matched. These are rarer leak forms; a real
// backend reference almost always also trips lint-core-purity's import guard.
//
// Deliberately NOT matched (each a verified false-positive source):
//
//   - The spelled-out phrase "command-and-control" — a legitimate SECURITY term
//     (malware data-exfiltration / C2 callbacks) in
//     core/executor/security_policy.go, unrelated to the weft backend. Case-
//     sensitive `\bC2` does not match the hyphenated lowercase words, by
//     construction.
//   - The bare word "cloud" — too generic to be a backend name.
//   - googleapis / storage.googleapis.com — core _test.go legitimately uses
//     https://storage.googleapis.com/... as a NEUTRAL egress-allowlist / tarball
//     test URL (core/executor/{tarball_security,runtime}_test.go). None of the
//     curated tokens match that string, and "googleapis" is intentionally NOT a
//     token because it would break those neutral tests. Real Google import edges
//     are already caught by lint-core-purity, so this vocab guard need not (and
//     must not) duplicate them at the cost of false positives.
//
// Note on C2 as security shorthand: uppercase "C2" can also be legitimate
// security shorthand for command-and-control. Core has zero such hits today; a
// genuine security-context reference must spell it out ("command-and-control",
// not matched) or use the escape token below. An unadorned uppercase C2 in the
// neutral core runner is treated as a backend leak.
//
// # SDLC-domain vocabulary (core-only)
//
// This guard also forbids SDLC hierarchy/ceremony words in core/: epic,
// journey, sprint, backlog, scrum, standup, kanban, and user-story. The SDLC
// list lives in tools/lint-core-vocab/sdlc.go, NOT in shared tools/lintvocab,
// because the docs guard must keep allowing SDLC words in committed docs.
// `sprint` is case-sensitive to avoid the fmt.Sprint collision.
//
// # Escape hatch
//
// A line containing the token "weft:allow-core-vocab" is suppressed (mirrors
// tools/lint-table-ownership's weft:allow-table-ownership). Use it only for a
// genuinely load-bearing exception — none exist today. The escape is line-scoped
// (suppresses only its own line), the same posture as the sibling guards.
//
// # What is scanned
//
// Every .go file under core/, INCLUDING _test.go (neutrality applies to core's
// tests too), EXCLUDING vendor/, node_modules/, testdata/, hidden dirs, and
// generated files (*.gen.go, *_generated.go). If the walk finds zero .go files
// under core/ (dir renamed/moved, wrong root), the tool exits 2 (fail loud) so
// the guard can never silently pass by scanning nothing.
//
// Exit codes: 0 = clean, 1 = one or more violations, 2 = operational/vacuous
// failure. Self-tests: tools/lint-core-vocab/main_test.go (Makefile target
// lint-core-vocab-selftest), following the same convention as the other guards.
package main

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"wefthq.dev/weft/tools/lintvocab"
)

// scanRoot is the repo-relative subtree this guard scans. Core neutrality is a
// property of the core module only.
const scanRoot = "core"

// The forbidden cloud/C2/Cloud-Run vocabulary + the same-line escape token are
// single-sourced in tools/lintvocab (lintvocab.BackendTerms / lintvocab.AllowToken)
// so this guard and the docs guard (tools/lint-docs-vocab) enforce ONE backend
// vocabulary. The core-only SDLC vocabulary is declared in sdlc.go.
// The rationale, per-token case-sensitivity, and accepted false positives are
// documented there and in the package doc above.

// violation is one backend-vocabulary hit.
type violation struct {
	file string
	line int
	term string
	why  string
	text string
}

func skipDir(name string) bool {
	if strings.HasPrefix(name, ".") && name != "." {
		return true
	}
	switch name {
	case "vendor", "node_modules", "testdata":
		return true
	}
	return false
}

func isGenerated(name string) bool {
	return strings.HasSuffix(name, ".gen.go") || strings.HasSuffix(name, "_generated.go")
}

// scanFile scans one .go file line-by-line and returns every forbidden-term hit
// not suppressed by the escape token on the same line. The combined term set is
// built once per scan by scanCore and passed in, so the regexes are neither
// recompiled nor the slice reallocated per file.
func scanFile(path string, terms []lintvocab.Term) ([]violation, error) {
	f, err := os.Open(path) //nolint:gosec // path is derived from a fixed WalkDir root, not user input
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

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
				out = append(out, violation{
					file: path,
					line: lineNo,
					term: t.Name,
					why:  t.Why,
					text: strings.TrimSpace(text),
				})
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// scanCore walks scanRoot under root and returns every violation plus the count
// of .go files actually scanned (used for the vacuous fail-loud check).
func scanCore(root string) (violations []violation, filesScanned int, err error) {
	// Build the combined forbidden vocabulary once per scan: the shared backend
	// list (tools/lintvocab) plus the core-only SDLC list (sdlc.go). BackendTerms
	// returns a fresh cap==len copy, so appending sdlcTerms allocates a new
	// backing array and never mutates either source slice.
	terms := append(lintvocab.BackendTerms(), sdlcTerms...)
	dirAbs := filepath.Join(root, scanRoot)
	walkErr := filepath.WalkDir(dirAbs, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dirAbs && skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || isGenerated(d.Name()) {
			return nil
		}
		filesScanned++
		vs, scanErr := scanFile(path, terms)
		if scanErr != nil {
			return scanErr
		}
		violations = append(violations, vs...)
		return nil
	})
	if walkErr != nil {
		return nil, 0, walkErr
	}
	return violations, filesScanned, nil
}

func main() {
	// Always scan from the repo root "." (the Makefile invokes this with no
	// arguments); a fixed root keeps the path untainted for gosec's
	// path-traversal analysis, matching the other lint guards.
	os.Exit(run("."))
}

// run scans <root>/core and returns the process exit code: 0 = clean, 1 = one or
// more violations, 2 = operational/vacuous failure. It is the single source of
// truth for the guard's pass/fail decision (main is just os.Exit(run("."))), so
// the self-test can assert the command REJECTS an offender (exit 1) and PASSES on
// a clean tree (exit 0) — proving the guard, not merely that scanCore returns
// rows. Diagnostics go to os.Stdout/os.Stderr, matching the sibling guards.
func run(root string) int {
	violations, filesScanned, err := scanCore(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-core-vocab:", err)
		return 2
	}

	if filesScanned == 0 {
		fmt.Fprintf(os.Stderr, "lint-core-vocab: scanned ZERO .go files under %q — the directory was moved/renamed "+
			"or the guard is pointed at the wrong root (it would be vacuous). Update scanRoot in "+
			"tools/lint-core-vocab/main.go.\n", scanRoot)
		return 2
	}

	if len(violations) == 0 {
		fmt.Printf("lint-core-vocab: OK (%d .go files under %s/; no cloud/C2/Cloud-Run or SDLC-domain vocabulary)\n", filesScanned, scanRoot)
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
	fmt.Fprintf(os.Stderr, "lint-core-vocab: %d cloud/C2/Cloud-Run or SDLC-domain vocabulary leak(s) in %s/ "+
		"(the neutral runner must not name a specific backend):\n", len(violations), scanRoot)
	for _, v := range violations {
		fmt.Fprintf(os.Stderr, "  %s:%d  names %q (%s): %s\n", v.file, v.line, v.term, v.why, v.text)
	}
	fmt.Fprintf(os.Stderr, "\nRemove the backend reference from core (keep the technical meaning neutral), "+
		"or — if it is genuinely load-bearing — add %q to the same line.\n", lintvocab.AllowToken)
	return 1
}
