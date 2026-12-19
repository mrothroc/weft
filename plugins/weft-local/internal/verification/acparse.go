package verification

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

// This file owns free-text acceptance-criteria parsing helpers that were
// previously private to plugins/weft-local/internal/gates/acceptance. They
// were converged here (R3, post-A7) so this package is the single owner of
// SDLC acceptance-criteria parsing; the acceptance gate package delegates
// via thin wrappers and its behavior is pinned by its existing tests.

// pathTokenRegexp matches conservative repo-relative file path tokens:
// at least one slash, ends in .ext (1-6 chars). It is intentionally
// strict to avoid flaking gates on prose that mentions vague names.
var pathTokenRegexp = regexp.MustCompile(`[A-Za-z0-9_./\-]+\/[A-Za-z0-9_.\-]+\.[A-Za-z0-9]{1,6}`)

// rootFileTokenRegexp keeps adjacent path, pattern and address characters in
// the same token so a root filename cannot match inside one of them.
var rootFileTokenRegexp = regexp.MustCompile(`[\pL\pN_./\\*?@+{}<>-]+`)

// ExtractACFilePaths pulls repo-relative file path tokens out of free
// text, including root files with known extensions and common build or license names.
//
// A zero result means no repo-relative path token was recognized in the text —
// it does not mean the text could not be evaluated. Unlike
// ParseAcceptanceCriteria, this function makes no section-format assumption:
// it scans the whole text, so the free-text numbered-prose format weft stores
// is fully expressible here. The acceptance gate uses zero to report that
// the criteria supplied no paths to compare against the diff; do not overload
// zero with an unparsed-input signal.
func ExtractACFilePaths(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}

	seen := make(map[string]struct{})
	for _, match := range pathTokenRegexp.FindAllString(text, -1) {
		token := strings.Trim(match, ".,;:'\"()`*")
		if looksLikeRepoPath(token) {
			seen[path.Clean(token)] = struct{}{}
		}
	}
	for _, match := range rootFileTokenRegexp.FindAllString(text, -1) {
		name := strings.TrimSuffix(strings.TrimPrefix(match, "./"), ".")
		if looksLikeRootFile(name) {
			seen[name] = struct{}{}
		}
	}

	return slices.Sorted(maps.Keys(seen))
}

// PathsIntersect reports whether any acceptance-criteria file reference
// matches a workspace diff path. Slash-containing references match only the
// exact slash-normalized path. A bare file name (no slash) stays in the
// compared set and matches a diff path by base name: a file genuinely at the
// repository root matches itself, and a nested file named in criteria prose by
// bare name matches any diff path with that base name instead of being
// misread as a repository-root path. When several diff paths share that base
// name, any one of them satisfies the reference. The bare name is not dropped,
// so naming a file the diff never touched still produces a finding.
func PathsIntersect(refs, diffPaths []string) bool {
	exact := make(map[string]struct{}, len(diffPaths))
	baseNames := make(map[string]struct{}, len(diffPaths))
	for _, h := range diffPaths {
		p := path.Clean(strings.ReplaceAll(h, "\\", "/"))
		exact[p] = struct{}{}
		baseNames[path.Base(p)] = struct{}{}
	}
	for _, n := range refs {
		p := path.Clean(strings.ReplaceAll(n, "\\", "/"))
		if _, ok := exact[p]; ok {
			return true
		}
		if !strings.Contains(p, "/") {
			if _, ok := baseNames[p]; ok {
				return true
			}
		}
	}
	return false
}

func looksLikeRootFile(name string) bool {
	if strings.ContainsAny(name, "/\\*?@+{}<>") || strings.Contains(name, "..") || strings.HasPrefix(name, "-") {
		return false
	}
	switch name {
	case "Makefile", "Dockerfile", "LICENSE":
		return true
	}

	// A bare Go test suffix, including in prose such as non-_test.go, names
	// a class of files. Require a stem before the suffix.
	if stem, ok := strings.CutSuffix(name, "_test.go"); ok && (stem == "" || strings.HasSuffix(stem, "-")) {
		return false
	}

	// Known, lowercase file extensions keep domains, dotted prose, version
	// numbers and qualified identifiers out of the new root-file matches.
	ext := path.Ext(name)
	if len(ext) == len(name) {
		return false
	}
	switch ext {
	case ".adoc", ".c", ".cfg", ".conf", ".cpp", ".css", ".csv", ".db", ".go", ".h", ".hpp",
		".html", ".ini", ".java", ".js", ".json", ".jsx", ".lock", ".log",
		".markdown", ".md", ".mod", ".proto", ".py", ".rb", ".rs", ".rst", ".sh", ".sql", ".sum",
		".tf", ".tfvars", ".toml", ".ts", ".tsx", ".txt", ".work", ".xml", ".yaml", ".yml":
		return true
	}
	return false
}

func looksLikeRepoPath(token string) bool {
	if token == "" {
		return false
	}
	// URLs / schemes.
	if strings.Contains(token, "://") {
		return false
	}
	// Absolute paths.
	if strings.HasPrefix(token, "/") {
		return false
	}
	// Path traversal — too ambiguous to pin down a real file.
	if strings.Contains(token, "..") {
		return false
	}
	// Wildcards.
	if strings.ContainsAny(token, "*?") {
		return false
	}
	// Must contain at least one slash and have an extension.
	if !strings.Contains(token, "/") {
		return false
	}
	ext := strings.ToLower(path.Ext(token))
	if ext == "" || ext == "." {
		return false
	}
	// Reject extensions that look like dotted version numbers or
	// trailing punctuation (e.g. "v1.12").
	for _, r := range ext[1:] {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return !isAllDigitsExt(ext)
}

func isAllDigitsExt(ext string) bool {
	if len(ext) < 2 {
		return false
	}
	for _, r := range ext[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// behavioralRegex matches free-text acceptance-criteria phrases that
// describe runtime/dynamic behavior — the kind a deterministic
// file-name match cannot evaluate. Keep this conservative: false
// positives waste an LLM call; false negatives just mean the prior
// behavior persists for that task.
//
// The pattern is the union of three groups:
//
//  1. Action verbs that describe side effects ("returns", "logs",
//     "auto-advances", "rolls back", ...).
//  2. HTTP-style status patterns ("200", "4xx", "5xx", "non-2xx").
//  3. Side-effect nouns commonly paired with assertions ("log",
//     "metric", "event", "queue", ...).
//
// All matching is case-insensitive and word-bounded so prose like
// "the file" does not trigger on the "i" in "skips".
var behavioralRegex = regexp.MustCompile(`(?i)\b(` +
	// Action verbs.
	`returns?|responds?|logs?|emits?|handles?|validates?|rejects?|accepts?|` +
	`calls?|sends?|creates?|updates?|deletes?|persists?|reads?|writes?|` +
	`publishes?|enqueues?|raises?|throws?|retries|times[- ]out|dispatches?|` +
	`fires?|skips?|blocks?|allows?|auto[- ]advances?|rolls?[- ]back|` +
	`marks?[- ]complete|notifies?|broadcasts?|streams?` +
	`|` +
	// HTTP/status patterns.
	`[1-5][0-9][0-9]|[1-5]xx|non-2xx` +
	`|` +
	// Side-effect nouns (require leading "a/an/the/each" or punctuation
	// to avoid hitting "log" inside arbitrary identifiers; matched as a
	// standalone word via \b).
	`log|metric|event|notification|queue|cache|webhook` +
	`)\b`)

// HasBehavioralPhrase reports whether the AC text contains at least one
// behavioral phrase that a deterministic file-name check cannot
// evaluate. Empty/whitespace text returns false.
func HasBehavioralPhrase(ac string) bool {
	if strings.TrimSpace(ac) == "" {
		return false
	}
	return behavioralRegex.MatchString(ac)
}
