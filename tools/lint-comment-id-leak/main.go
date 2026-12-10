// Command lint-comment-id-leak fails when committed text leaks internal
// provenance into the public open-source repository. It enforces three rules:
//
//   - WHOLE-TREE ID RULE (tree_ids.go): a run of 17 or more digits in ANY
//     tracked text file (docs, fixtures, JSON, SQL, hooks), outside hex tokens
//     and decimal fractions. The threshold was measured: every digit run in the
//     tree was checked against the project store, and real work-item IDs occur
//     at 17-19 digits but none at 16. Its only escape is an exact (path, value)
//     pair in treeIDExempt; the allow token below does not apply to it.
//
//   - DIGIT RULE: a run of 15 or more consecutive digits in a Go comment or a
//     scoped non-Go provenance file. Such runs are almost always leaked internal
//     work-item IDs (task/release/epic/journey/decision identifiers).
//
//   - INTERNAL-TERM RULE (Go comments only): high-precision internal process
//     vocabulary ("AC class", "Wave <n>", "<name>-track<n>", internal @wefthq
//     email addresses) — see internalTerms. These have no legitimate meaning in
//     published source. The rule is Go-comment-only on purpose: the scoped non-Go
//     provenance files (plan docs) legitimately discuss this vocabulary, and the
//     Go-comment tree was verified to contain zero matches at introduction, so
//     the rule is false-positive-free where it fires.
//
// Neither must ship in the public repository.
//
// Scope is deliberately narrow so the gate is false-positive-free:
//   - Go COMMENTS only. Comments are extracted via go/ast, so identical digit
//     runs in code or string literals are NOT matched (string-literal IDs are
//     overwhelmingly load-bearing test/tool data, not provenance leaks).
//   - Scoped non-Go provenance files only: the root Makefile, regular files
//     under internal/scripts/, and plugin manifests
//     (plugins/<name>/plugin.yaml and examples/<name>/plugin.yaml).
//     Plugin manifests are in scope because a leaked ID in a YAML comment rides
//     verbatim into the embedded bundled staging tree (internal/scripts/stage-
//     bundled-package copies plugins/weft-local/plugin.yaml byte-for-byte) and
//     thus into the published OSS binary. The staged copy itself is NOT scanned
//     separately: it is derived-only (a verbatim cp, enforced identical to the
//     source by `make verify-bundled-package`, which the pre-push hook runs), so
//     scanning the source manifest catches the leak at its origin without
//     double-reporting.
//   - Bare version/train PROSE ("v10", "v10.0", "release train", "the design-
//     review train") is still intentionally NOT gated: it cannot be distinguished
//     mechanically from legitimate product vocabulary without false positives —
//     weft's own product is release-train/label management, so "train" is domain
//     vocabulary throughout the tree. Only the high-precision internalTerms above
//     (each zero-hit at introduction) are gated; the residual is handled by the
//     periodic OSS-hygiene sweep.
//
// Escape hatch: add the token "weft:allow-long-id" to the same comment or
// scoped text line to suppress a genuinely load-bearing number or term (rare —
// prefer rewording).
package main

import (
	"bufio"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var longID = regexp.MustCompile(`[0-9]{15,}`)

// internalTerms matches high-precision internal process vocabulary that has no
// legitimate meaning in published OSS source. It is applied to Go COMMENTS ONLY
// (see scanFileComments) — the scoped non-Go provenance files legitimately
// discuss these terms, and free-form version/train prose is deliberately out of
// scope (see the package doc). Every alternative below was verified to have ZERO
// matches in the current Go-comment tree, so the rule is false-positive-free at
// introduction; weft:allow-long-id suppresses a genuine load-bearing case.
//
//	AC class                 internal acceptance-criteria-class jargon
//	Wave <n>                  internal burndown-wave marker
//	<name>-track<n>           internal work-train naming (e.g. python-executor-track2)
//	@wefthq.<tld>             internal email address
var internalTerms = regexp.MustCompile(`(?i)\bAC class\b|\bWave \d+\b|\b[a-z][a-z]*-track\d+\b|@wefthq\.(?:com|ai|io|dev)\b`)

const allowToken = "weft:allow-long-id"

type violation struct {
	File string
	Line int
	Text string
}

// scanFileComments parses one Go file and returns every comment that contains a
// 15+ digit run and is not suppressed by the allow token.
func scanFileComments(fset *token.FileSet, path string) ([]violation, error) {
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	// The internal-term rule legitimately appears in this gate's OWN source (it
	// defines and tests the patterns), so the term rule is skipped there; the
	// digit rule still applies. This mirrors how other self-referential lints
	// exempt their own fixtures.
	applyTerms := !isLintToolOwnSource(path)
	var out []violation
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if strings.Contains(c.Text, allowToken) {
				continue
			}
			if longID.MatchString(c.Text) || (applyTerms && internalTerms.MatchString(c.Text)) {
				pos := fset.Position(c.Pos())
				out = append(out, violation{File: path, Line: pos.Line, Text: strings.TrimSpace(c.Text)})
			}
		}
	}
	return out, nil
}

// isLintToolOwnSource reports whether path is this gate's own source directory,
// where the internal-term vocabulary appears only because the gate defines and
// tests those patterns. Only the internal-term rule is skipped for it; the digit
// rule still applies everywhere.
func isLintToolOwnSource(path string) bool {
	return strings.Contains(filepath.ToSlash(path), "tools/lint-comment-id-leak/")
}

// skipDir deliberately does NOT share tools/internal/lintwalk.SkipDir: the
// purity scanners exclude testdata/ because their fixtures intentionally
// contain violations, but leaked work-item IDs inside committed testdata are
// real OSS leaks, so this walker must scan testdata/ (and it additionally
// skips node_modules). Keep the two predicates separate on purpose.
func skipDir(name string) bool {
	// Hidden directories (".claude", ".git", ...) hold local tooling state —
	// agent worktrees under .claude/worktrees carry transient copies of the
	// tree that would double-report every violation.
	if strings.HasPrefix(name, ".") && name != "." {
		return true
	}
	return name == "vendor" || name == "node_modules"
}

// scanTree walks root and scans every non-vendored .go file.
func scanTree(root string) ([]violation, error) {
	fset := token.NewFileSet()
	var all []violation
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		vs, scanErr := scanFileComments(fset, path)
		if scanErr != nil {
			// Unparseable files are skipped: the build already guarantees the
			// tree parses, so this only guards against transient edge files.
			return nil
		}
		all = append(all, vs...)
		return nil
	})
	return all, err
}

// scanTextFile scans one non-Go provenance file line-by-line.
func scanTextFile(path string) ([]violation, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var out []violation
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	line := 0
	for scanner.Scan() {
		line++
		text := scanner.Text()
		if strings.Contains(text, allowToken) {
			continue
		}
		if longID.MatchString(text) {
			out = append(out, violation{File: path, Line: line, Text: strings.TrimSpace(text)})
		}
	}
	return out, scanner.Err()
}

func scanExistingTextFile(path string) ([]violation, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil
	}
	return scanTextFile(path)
}

func scanExistingDir(root string, include func(string, fs.DirEntry) bool) ([]violation, error) {
	var all []violation
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root && os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !include(path, d) {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		vs, scanErr := scanTextFile(path)
		if scanErr != nil {
			return scanErr
		}
		all = append(all, vs...)
		return nil
	})
	return all, err
}

// scanScopedTextFiles scans only the non-Go provenance files that are part of
// the OSS-hygiene contract. It deliberately does not scan every text file in the
// tree so fixtures, sums, generated data, and vendor content stay out of scope.
func scanScopedTextFiles(root string) ([]violation, error) {
	var all []violation

	makefileViolations, err := scanExistingTextFile(filepath.Join(root, "Makefile"))
	if err != nil {
		return nil, err
	}
	all = append(all, makefileViolations...)

	scriptViolations, err := scanExistingDir(filepath.Join(root, "internal", "scripts"), func(_ string, _ fs.DirEntry) bool {
		return true
	})
	if err != nil {
		return nil, err
	}
	all = append(all, scriptViolations...)

	// Plugin manifests: plugins/<name>/plugin.yaml and examples/<name>/plugin.yaml.
	// A leaked ID in a YAML comment here rides verbatim into the bundled staging
	// tree (stage-bundled-package cp's the source manifest byte-for-byte) and into
	// the published OSS binary, so the source manifest is the canonical place to
	// catch it. The staged copy is derived-only and intentionally NOT scanned
	// (verify-bundled-package enforces it is identical to the source).
	manifestViolations, err := scanGlobbedTextFiles(root,
		filepath.Join("plugins", "*", "plugin.yaml"),
		filepath.Join("examples", "*", "plugin.yaml"),
	)
	if err != nil {
		return nil, err
	}
	all = append(all, manifestViolations...)

	return all, nil
}

// scanGlobbedTextFiles scans every regular file matching one of the given
// root-relative glob patterns. Exact globs (not a tree walk) keep transient
// copies under .claude/worktrees and the derived bundled staging tree out of
// scope so a single leak is reported once, at its source.
func scanGlobbedTextFiles(root string, patterns ...string) ([]violation, error) {
	var all []violation
	for _, pattern := range patterns {
		matches, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			return nil, err
		}
		for _, path := range matches {
			vs, scanErr := scanExistingTextFile(path)
			if scanErr != nil {
				return nil, scanErr
			}
			all = append(all, vs...)
		}
	}
	return all, nil
}

func main() {
	// Always scan the current tree from the repo root (the Makefile invokes this
	// with no arguments). Avoiding an os.Args-derived root keeps the path
	// untainted for gosec's G703 path-traversal analysis.
	vs, err := scanTree(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-comment-id-leak: walk error:", err)
		os.Exit(2)
	}
	textViolations, err := scanScopedTextFiles(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-comment-id-leak: scoped text scan error:", err)
		os.Exit(2)
	}
	vs = append(vs, textViolations...)
	treeVs, scanned, err := scanTrackedIDs(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-comment-id-leak: whole-tree scan error:", err)
		os.Exit(2)
	}
	if scanned == 0 {
		fmt.Fprintln(os.Stderr, "lint-comment-id-leak: whole-tree rule scanned ZERO tracked text files; the guard is pointed at the wrong root (it would be vacuous).")
		os.Exit(2)
	}
	if len(vs) == 0 && len(treeVs) == 0 {
		fmt.Printf("lint-comment-id-leak: OK (no 15+ digit IDs or internal process terms in Go comments / scoped non-Go provenance files; no %d+ digit IDs in %d tracked text files)\n", minTreeIDDigits, scanned)
		return
	}
	if len(treeVs) > 0 {
		fmt.Fprintf(os.Stderr, "lint-comment-id-leak: %d possible work-item ID(s) of %d+ digits in tracked text (this repo ships as open source):\n", len(treeVs), minTreeIDDigits)
		for _, v := range treeVs {
			fmt.Fprintf(os.Stderr, "  %s:%d  %s\n", v.File, v.Line, v.Value)
		}
		fmt.Fprintf(os.Stderr, "\nRemove the ID or replace it with neutral prose; in a test fixture use a synthetic value. "+
			"If the value is provably not a work-item ID, add the exact (path, value) pair to treeIDExempt with its reason. "+
			"The %q token does not apply to this rule.\n", allowToken)
		if len(vs) == 0 {
			os.Exit(1)
		}
	}
	fmt.Fprintf(os.Stderr, "lint-comment-id-leak: %d comment/provenance line(s) leak internal provenance "+
		"(a 15+ digit work-item ID, or internal process vocabulary like \"AC class\"/\"Wave N\"/\"<name>-trackN\"/@wefthq email — this repo ships as open source):\n", len(vs))
	for _, v := range vs {
		fmt.Fprintf(os.Stderr, "  %s:%d  %s\n", v.File, v.Line, v.Text)
	}
	fmt.Fprintf(os.Stderr, "\nRewrite the comment/provenance text to drop the internal reference (keep the technical meaning), "+
		"or add %q to the same line if it is genuinely load-bearing.\n", allowToken)
	os.Exit(1)
}
