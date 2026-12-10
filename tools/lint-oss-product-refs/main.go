// Command lint-oss-product-refs fails when tracked text in weft OSS names the
// paid, opt-in cloud product, or when a tracked Markdown file describes it as
// "the cloud plugin" / "a cloud provider" / "the cloud repository".
//
// weft OSS is free and must be fully usable with the bundled weft-local plugin
// without knowing anything about the paid product (operator decision,
// 2026-10-08). Docs and skills may say that other providers can be installed
// and describe capability ownership in provider-neutral terms; they may not
// name the product, point at it, or branch on it. Real OSS identifiers such as
// the trust value `cloud`, `storage:cloud` or `cloud-manifest.json` are not
// product references and do not match.
//
// # Relationship to lint-docs-vocab
//
// tools/lint-docs-vocab keeps a cloud backend's PLATFORM vocabulary (Firestore,
// Pub/Sub, Cloud Run, C2, …) out of docs/ and specs/. This guard is about the
// PRODUCT and covers every tracked .md, including AGENTS.md files, skills and
// the staged bundled copies, which ship to users exactly like their sources.
//
// # Scope
//
// Every tracked (`git ls-files`) text file; a file whose first 8000 bytes hold
// a NUL byte is binary and skipped, as `git grep -I` does. The product names
// are matched in every text file from SHA-256 digests of their normalized
// forms (productHashes), because the name is a leak wherever it appears.
// Descriptive phrases are matched in Markdown and in shipping Go string
// literals, which also have rules for legacy dispatch options and mode
// guidance. Test sources, fixtures and maintainer tools are outside the Go
// string rule. Dated records (ADRs, audits, dated specs) are scanned like any
// other file: for the publication they are redacted in place with a
// publication note rather than exempted. The exemption table is empty: hashing
// the names removed the guard's only self-exemption, and a future entry still
// needs a reason. Untracked local notes are never scanned.
//
// LINT_OSS_PRODUCT_REFS_EXTRA_FILES (newline/space/comma-separated) appends
// extra files, absolute or root-relative, scanned without exemptions; the
// Makefile selftest uses it to inject an offender at a temp path.
//
// Exit codes: 0 = clean, 1 = one or more references, 2 = operational or vacuous
// failure (no tracked text scanned, git failure, unreadable injected file).
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const extraFilesEnv = "LINT_OSS_PRODUCT_REFS_EXTRA_FILES"

// term is one banned descriptive phrase, matched with a regexp.
type term struct {
	name string
	re   *regexp.Regexp
}

// hashedName is one banned product name, stored only as the lowercase-hex
// SHA-256 digest of its normalized (lowercased) form plus that form's byte
// length. The plaintext name never appears in the tree. The matcher rebuilds
// each word-boundary candidate, normalizes it the same way, hashes it, and
// compares digests.
type hashedName struct {
	name   string // diagnostic label; never the plaintext product name
	digest string // lowercase hex SHA-256 of the normalized name
	length int    // byte length of the normalized name
}

// lineMatcher reports the byte ranges a term matches on one line. Both the
// regexp phrases and the hashed product names implement it, so the line scan
// and the cross-line spanning check stay uniform.
type lineMatcher interface {
	label() string
	matches(text string) [][]int
}

func (t term) label() string { return t.name }

func (t term) matches(text string) [][]int {
	return t.re.FindAllStringIndex(text, -1)
}

func (h hashedName) label() string { return h.name }

// matches mirrors the old `(?i)\b<name>\b` regexp for a name whose first and
// last bytes are word bytes: a candidate starts at a word byte whose
// predecessor is not a word byte, has the stored normalized length, and ends
// before a non-word byte. Each candidate is lowercased and hashed, so matching
// stays case-insensitive and no plaintext comparison happens.
func (h hashedName) matches(text string) [][]int {
	if h.length == 0 || h.length > len(text) {
		return nil
	}
	var out [][]int
	for p := 0; p+h.length <= len(text); p++ {
		if p > 0 && isWordByte(text[p-1]) {
			continue
		}
		if !isWordByte(text[p]) {
			continue
		}
		end := p + h.length
		if end < len(text) && isWordByte(text[end]) {
			continue
		}
		sum := sha256.Sum256([]byte(strings.ToLower(text[p:end])))
		if hex.EncodeToString(sum[:]) == h.digest {
			out = append(out, []int{p, end})
		}
	}
	return out
}

// isWordByte reports the ASCII word bytes Go's regexp \b is built from.
func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// hashNames builds the injectable hashed list from names. Tests use it with
// stand-ins; production spells its list out as digests instead.
func hashNames(names ...string) []hashedName {
	out := make([]hashedName, 0, len(names))
	for _, name := range names {
		norm := strings.ToLower(name)
		sum := sha256.Sum256([]byte(norm))
		out = append(out, hashedName{name: name, digest: hex.EncodeToString(sum[:]), length: len(norm)})
	}
	return out
}

// productHashes holds the banned product names as SHA-256 digests of their
// normalized forms. It is a package var so tests can inject stand-ins through
// hashNames; production never holds the plaintext names.
var productHashes = []hashedName{
	{name: "sha256:3ed2279799bb", digest: "3ed2279799bb927206321260292264bf1dd52834f4ea75ed999886afe02d92c4", length: 15},
	{name: "sha256:b641480376a2", digest: "b641480376a282d0b926d02e8c2640bdf0b26276d92c4978ab6d1cac8d893b72", length: 10},
}

// docTerms are the descriptive phrases. They stay regexps because they are
// multi-word with optional plural/whitespace variation, not literal names.
var docTerms = []term{
	{"cloud plugin", regexp.MustCompile(`(?i)\bcloud\s+plugins?\b`)},
	{"cloud provider", regexp.MustCompile(`(?i)\bcloud\s+providers?\b`)},
	{"cloud repo", regexp.MustCompile(`(?i)\bcloud\s+repo(sitory|sitories|s)?\b`)},
}

// allMatchers is every term that applies in Markdown: the hashed product names
// plus the descriptive phrases.
func allMatchers() []lineMatcher {
	out := make([]lineMatcher, 0, len(productHashes)+len(docTerms))
	for _, h := range productHashes {
		out = append(out, h)
	}
	for _, d := range docTerms {
		out = append(out, d)
	}
	return out
}

// goStringTerms are the descriptive phrases and legacy-placement phrases
// matched in decoded shipping Go string literals. Product names are caught by
// the per-line scan for every text file, so they are not repeated here.
var goStringTerms = func() []lineMatcher {
	out := make([]lineMatcher, 0, len(docTerms)+3)
	for _, d := range docTerms {
		out = append(out, d)
	}
	out = append(out,
		term{"cloud mode", regexp.MustCompile(`(?i)\bcloud\s+mode\b`)},
		term{"target=cloud", regexp.MustCompile(`(?i)(?:(?:\btarget\s*=\s*|--target\s+)['"\x60]?cloud\b|\btarget\s*:[^\n]*['"\x60]cloud['"\x60])`)},
		term{"cloud product wording", regexp.MustCompile(`(?i)\bcloud\s+(?:authentication|backend|code\s+review|dispatch|enqueue|gate|redispatch|review\s+provider|services|trust|workers?)\b`)},
	)
	return out
}()

// exempt lists files that are not scanned, each with its reason. It is empty:
// the guard's own sources no longer need an exemption because they carry the
// product names only as digests. There are no wildcards, so a new file is
// scanned until someone adds it here with a reason.
var exempt = map[string]string{}

// termsFor returns the terms that apply to a file: every matcher in Markdown,
// the hashed product names elsewhere.
func termsFor(rel string) []lineMatcher {
	if strings.EqualFold(filepath.Ext(rel), ".md") {
		return allMatchers()
	}
	out := make([]lineMatcher, 0, len(productHashes))
	for _, h := range productHashes {
		out = append(out, h)
	}
	return out
}

type violation struct {
	file string
	line int
	term string
	text string
}

// scanLine returns the labels of every banned term on one line.
func scanLine(text string, terms []lineMatcher) []string {
	var hits []string
	for _, t := range terms {
		if len(t.matches(text)) > 0 {
			hits = append(hits, t.label())
		}
	}
	return hits
}

func trackedFiles(root string) ([]string, error) {
	out, err := exec.Command("git", "-C", root, "ls-files", "-z").Output() //nolint:gosec // fixed argv
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var files []string
	for _, p := range bytes.Split(out, []byte{0}) {
		if len(p) > 0 {
			files = append(files, string(p))
		}
	}
	return files, nil
}

func extraFiles() []string {
	return strings.FieldsFunc(os.Getenv(extraFilesEnv), func(r rune) bool {
		return r == '\n' || r == ' ' || r == '\t' || r == ','
	})
}

// binarySniffLen matches git's own heuristic (`git grep -I`): a NUL byte in the
// first 8000 bytes marks a file as binary.
const binarySniffLen = 8000

// scanFile scans one file. text reports whether it was a text file; a binary
// file is skipped and does not count as scanned.
func scanFile(root, rel string) (out []violation, text bool, err error) {
	p := rel
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, rel)
	}
	data, err := os.ReadFile(p) //nolint:gosec // path comes from git ls-files or the selftest env
	if err != nil {
		return nil, false, err
	}
	if bytes.IndexByte(data[:min(len(data), binarySniffLen)], 0) >= 0 {
		return nil, false, nil
	}
	terms := termsFor(rel)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	prev := ""
	for lineNo := 1; scanner.Scan(); lineNo++ {
		line := scanner.Text()
		for _, name := range scanLine(line, terms) {
			out = append(out, violation{file: rel, line: lineNo, term: name, text: strings.TrimSpace(line)})
		}
		// Docs are hard-wrapped, so a multi-word term can straddle two lines.
		for _, name := range spanningTerms(prev, line, terms) {
			out = append(out, violation{file: rel, line: lineNo - 1, term: name, text: strings.TrimSpace(prev) + " / " + strings.TrimSpace(line)})
		}
		prev = line
	}
	if err := scanner.Err(); err != nil {
		return nil, false, err
	}
	if isShippingGo(rel) {
		goViolations, err := scanGoStrings(rel, data)
		return append(out, goViolations...), true, err
	}
	return out, true, nil
}

func isShippingGo(rel string) bool {
	path := filepath.ToSlash(rel)
	return filepath.Ext(path) == ".go" &&
		!strings.HasSuffix(path, "_test.go") &&
		!strings.HasPrefix(path, "tools/") &&
		!strings.HasPrefix(path, "test/") &&
		!strings.Contains("/"+path, "/vendor/") &&
		!strings.Contains("/"+path, "/testdata/")
}

func scanGoStrings(rel string, data []byte) ([]violation, error) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, rel, data, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []violation
	ast.Inspect(file, func(node ast.Node) bool {
		expr, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		value, ok := literalString(expr)
		if !ok {
			return true
		}
		for _, name := range scanLine(value, goStringTerms) {
			out = append(out, violation{file: rel, line: files.Position(expr.Pos()).Line, term: name, text: strconv.Quote(value)})
		}
		// The decoded expression already includes its component literals.
		return false
	})
	return out, nil
}

// literalString decodes a single literal or a concatenation of literals.
func literalString(expr ast.Expr) (string, bool) {
	switch v := expr.(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			s, err := strconv.Unquote(v.Value)
			return s, err == nil
		}
	case *ast.ParenExpr:
		return literalString(v.X)
	case *ast.BinaryExpr:
		if v.Op == token.ADD {
			left, ok := literalString(v.X)
			if ok {
				right, ok := literalString(v.Y)
				return left + right, ok
			}
		}
	}
	return "", false
}

// spanningTerms returns the terms that match only across the boundary between
// two adjacent lines: each match starts in prev and ends in next. A term wholly
// inside one line is reported by scanLine instead, and a blank line between two
// words is a paragraph break, not a wrap.
func spanningTerms(prev, next string, terms []lineMatcher) []string {
	prev = strings.TrimRight(prev, " \t")
	next = strings.TrimLeft(next, " \t")
	if prev == "" || next == "" {
		return nil
	}
	joined := prev + " " + next
	boundary := len(prev)
	var hits []string
	for _, t := range terms {
		for _, loc := range t.matches(joined) {
			if loc[0] < boundary && loc[1] > boundary+1 {
				hits = append(hits, t.label())
				break
			}
		}
	}
	return hits
}

func scan(root string) (violations []violation, scanned int, err error) {
	tracked, err := trackedFiles(root)
	if err != nil {
		return nil, 0, err
	}
	for _, rel := range tracked {
		if _, ok := exempt[rel]; ok {
			continue
		}
		vs, text, err := scanFile(root, rel)
		if err != nil {
			return nil, 0, err
		}
		if text {
			scanned++
		}
		violations = append(violations, vs...)
	}
	for _, rel := range extraFiles() {
		vs, _, err := scanFile(root, rel)
		if err != nil {
			return nil, 0, err
		}
		scanned++
		violations = append(violations, vs...)
	}
	return violations, scanned, nil
}

func main() {
	os.Exit(run("."))
}

// run scans root and returns the process exit code.
func run(root string) int {
	violations, scanned, err := scan(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-oss-product-refs:", err)
		return 2
	}
	if scanned == 0 {
		fmt.Fprintln(os.Stderr, "lint-oss-product-refs: scanned ZERO tracked text files; the guard is pointed at the wrong root or everything is exempt (it would be vacuous).")
		return 2
	}
	if len(violations) == 0 {
		fmt.Printf("lint-oss-product-refs: OK (%d tracked text files; no paid-product references)\n", scanned)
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
	fmt.Fprintf(os.Stderr, "lint-oss-product-refs: %d paid-product reference(s) in tracked OSS text:\n", len(violations))
	for _, v := range violations {
		fmt.Fprintf(os.Stderr, "  %s:%d  names %q: %s\n", v.file, v.line, v.term, v.text)
	}
	fmt.Fprintln(os.Stderr, "\nweft OSS must stand alone on weft-local. Remove a step, parameter or branch that only works with "+
		"another product, rewrite an example to the weft-local form, or state an architecture fact provider-neutrally "+
		"(\"an installed provider\", \"a downstream consumer\"). In a dated record, redact the name in place and add its "+
		"publication note. If weft-local lacks what the doc needs, report it as a weft-local gap instead.")
	return 1
}
