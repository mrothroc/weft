package main

// Allowlist loading shared by the production lint (main.go) and the pending
// tests (pending_test.go).
//
// The pending-fail purity gate introduced per-file allowlists under
// testdata/allowlist-internal-*.txt. A later change tightened enforcement
// so the lint's forbidden-domain-import check consults those same per-line
// allowlists for internal/app and internal/mcp, replacing the
// previously-broad `// purity-allow:domain-import:...` package-level
// escape hatch.
//
// A later change introduced a second tag flavor — `KEEP-PERMANENT-<CLASS>`
// — to formalize composition-root layers (internal/app, internal/cli,
// internal/mcp, internal/pluginruntime, internal/sync) that carry plugin
// imports BY DESIGN. The MIGRATE-V<N>-* tags on those entries were a
// historical fiction implying eventual removal; the imports are permanent.
// The two flavors are:
//
//   1. `MIGRATE-V<phase>: <reason>` — legacy transitional debt (preserved
//      for backward-compat parsing and for the negative test fixtures in
//      pending_test.go, but no live allowlist entry should use this form
//      after the KEEP-PERMANENT migration).
//
//   2. `KEEP-PERMANENT-<CLASS>: <reason>` — architecturally permanent
//      exemption. CLASS is uppercase (letters, digits, dashes, underscores)
//      and identifies the kind of permanence (COMPOSITION or TEST-FIXTURE;
//      the historical SYNC-COMPOSITION class was later abolished). The
//      reason text must still be non-empty and human-meaningful.
//
// Format of one entry line:
//
//	<file>:<line>:<import_path> # MIGRATE-V<phase>: <reason>
//	<file>:<line>:<import_path> # KEEP-PERMANENT-<CLASS>: <reason>
//
// where <phase> is one of validPhases below. Blank lines and lines starting
// with `#` are ignored. The regex and validators here MUST stay in sync with
// the test helper loadAllowlist in pending_test.go — both call into the same
// parseAllowlistLine routine to guarantee one source of truth.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// allowlistEntryShared is one parsed line from a pending-fail allowlist file.
// Both the lint binary (main.go) and the pending tests (pending_test.go)
// consume this representation.
//
// Exactly one of phase / permClass is set, never both. The tag flavor
// determines which:
//
//   - phase is set for MIGRATE-V<phase> entries (transitional debt).
//   - permClass is set for KEEP-PERMANENT-<CLASS> entries (permanent
//     composition surface).
type allowlistEntryShared struct {
	file       string // path relative to repo root, e.g. "internal/cli/code.go"
	line       int    // 1-based line number of the import spec
	importPath string // canonical import path
	phase      string // migration phase, e.g. "1.0" — empty for KEEP-PERMANENT entries
	permClass  string // permanent class, e.g. "COMPOSITION" — empty for MIGRATE entries
	reason     string // human-readable reason after the tag (must include task ID for transitional entries; describe the permanent role for KEEP-PERMANENT entries)
	srcLine    int    // 1-based line in the allowlist file (for diagnostics)
}

// isPermanent reports whether this entry uses the KEEP-PERMANENT-<CLASS>
// tag flavor (vs. the legacy MIGRATE-V<phase> form).
func (e allowlistEntryShared) isPermanent() bool {
	return e.permClass != ""
}

// tagLabel returns the canonical tag string for diagnostics ("MIGRATE-V1.0"
// or "KEEP-PERMANENT-COMPOSITION").
func (e allowlistEntryShared) tagLabel() string {
	if e.isPermanent() {
		return "KEEP-PERMANENT-" + e.permClass
	}
	return "MIGRATE-V" + e.phase
}

func (e allowlistEntryShared) key() string {
	return fmt.Sprintf("%s:%d:%s", e.file, e.line, e.importPath)
}

// allowlistLineRESrc matches one allowlist entry. Kept in package scope so
// pending_test.go can also reference it.
//
// Two tag flavors are accepted:
//
//	MIGRATE-V<phase>: <reason>          — legacy transitional debt
//	KEEP-PERMANENT-<CLASS>: <reason>    — permanent composition
//
// The named subgroup `phase` is populated for the first form; `permclass`
// for the second. Exactly one will be non-empty on a successful match.
var allowlistLineRESrc = regexp.MustCompile(`^\s*(?P<file>[^:\s]+):(?P<line>\d+):(?P<imp>\S+)\s+#\s+(?:MIGRATE-V(?P<phase>\d+(?:\.\d+)+(?:-[A-Z]\d+)?)|KEEP-PERMANENT-(?P<permclass>[A-Z][A-Z0-9_-]*)):\s*(?P<reason>.+?)\s*$`)

// validPhasesSet is intentionally near-empty. The no-privileged-plugin
// architecture no longer has migration-phase allowlist entries; every live
// exemption is classified as KEEP-PERMANENT-<CLASS>. The legacy MIGRATE-V
// parse path and validator remain for backward compatibility and to keep the
// unknown-phase negative test honest. A synthetic regex-valid sentinel keeps
// validPhases() non-empty without reintroducing dead release names.
var validPhasesSet = map[string]bool{
	"0.0": true, // synthetic sentinel; kept only for the unknown-phase negative test
}

func validPhases() []string {
	phases := make([]string, 0, len(validPhasesSet))
	for phase := range validPhasesSet {
		phases = append(phases, phase)
	}
	sort.Strings(phases)
	return phases
}

// validPermClassesSet enumerates the permanent classes accepted by
// KEEP-PERMANENT-<CLASS> entries. These classes were introduced to
// formalize the composition-root layers (see file header).
//
//   - COMPOSITION: a composition root (internal/app, internal/cli,
//     internal/mcp, internal/pluginruntime) that wires the plugin runtime
//     and is plugin-aware by design.
//   - TEST-FIXTURE: a shared test fixture (internal/servicetest) that
//     legitimately authors canonical plugin DTOs for fakes.
//
// SYNC-COMPOSITION was retired when the dev-test sync (`weft sync`, the
// in-process syncengine, the neutral internal/sync contract, the MCP `sync`
// tool) was deleted in favor of the plugin-owned `weft export`/`weft import`.
// The class is no longer valid: a `KEEP-PERMANENT-SYNC-COMPOSITION` tag now
// fails to parse.
//
// Adding a new class requires updating this set, the allowlist header
// comments, and the CONTRIBUTING.md documentation of permanent classes.
var validPermClassesSet = map[string]bool{
	"COMPOSITION":  true,
	"TEST-FIXTURE": true,
}

func validPermClasses() []string {
	classes := make([]string, 0, len(validPermClassesSet))
	for c := range validPermClassesSet {
		classes = append(classes, c)
	}
	sort.Strings(classes)
	return classes
}

// allowlistParseError captures a structured parse failure for a single line.
// Callers convert it to t.Fatalf in the test context or fmt.Errorf in the
// lint binary.
type allowlistParseError struct {
	Path    string
	SrcLine int
	Line    string
	Reason  string
}

func (e *allowlistParseError) Error() string {
	return fmt.Sprintf("%s:%d: %s: %q", e.Path, e.SrcLine, e.Reason, e.Line)
}

// parseAllowlistFile reads all entries from path. Comment lines (#) and blank
// lines are ignored. Every other line must match allowlistLineRESrc and carry
// a known phase + non-empty reason.
func parseAllowlistFile(path string) ([]allowlistEntryShared, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open allowlist %s: %w", path, err)
	}
	defer func() {
		// Close errors on read-only files have no recoverable handling
		// path; the parse result is already in memory by the time defer
		// fires. Swallowing is the documented golangci-lint guidance for
		// this pattern.
		_ = f.Close()
	}()
	return parseAllowlistReader(path, f)
}

func parseAllowlistReader(path string, r io.Reader) ([]allowlistEntryShared, error) {
	var out []allowlistEntryShared
	scanner := bufio.NewScanner(r)
	srcLine := 0
	for scanner.Scan() {
		srcLine++
		raw := scanner.Text()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		entry, perr := parseAllowlistLine(path, srcLine, raw)
		if perr != nil {
			return nil, perr
		}
		out = append(out, entry)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan allowlist %s: %w", path, err)
	}
	return out, nil
}

// parseAllowlistLine parses a single non-blank, non-comment line.
//
// Accepts both `MIGRATE-V<phase>: <reason>` (legacy transitional debt) and
// `KEEP-PERMANENT-<CLASS>: <reason>` (architecturally permanent composition)
// tag flavors. Exactly one of phase / permClass is set on the returned
// entry, never both.
func parseAllowlistLine(path string, srcLine int, raw string) (allowlistEntryShared, error) {
	m := allowlistLineRESrc.FindStringSubmatch(raw)
	if m == nil {
		return allowlistEntryShared{}, &allowlistParseError{
			Path: path, SrcLine: srcLine, Line: raw,
			Reason: "malformed allowlist entry (expected <file>:<line>:<import_path> # MIGRATE-V<phase>: <reason>  OR  <file>:<line>:<import_path> # KEEP-PERMANENT-<CLASS>: <reason>)",
		}
	}
	groups := map[string]string{}
	for i, name := range allowlistLineRESrc.SubexpNames() {
		if name != "" {
			groups[name] = m[i]
		}
	}
	lineNum, err := strconv.Atoi(groups["line"])
	if err != nil || lineNum <= 0 {
		return allowlistEntryShared{}, &allowlistParseError{
			Path: path, SrcLine: srcLine, Line: raw,
			Reason: fmt.Sprintf("invalid line number %q", groups["line"]),
		}
	}
	phase := groups["phase"]
	permClass := groups["permclass"]
	// Regex alternation guarantees exactly one of phase / permClass is
	// non-empty on a successful match; defensively assert that here.
	if (phase == "") == (permClass == "") {
		return allowlistEntryShared{}, &allowlistParseError{
			Path: path, SrcLine: srcLine, Line: raw,
			Reason: fmt.Sprintf("internal parser error: phase=%q permClass=%q (expected exactly one set)", phase, permClass),
		}
	}
	if phase != "" && !validPhasesSet[phase] {
		return allowlistEntryShared{}, &allowlistParseError{
			Path: path, SrcLine: srcLine, Line: raw,
			Reason: fmt.Sprintf("unknown migration phase %q (allowed: %s)", phase, strings.Join(validPhases(), ", ")),
		}
	}
	if permClass != "" && !validPermClassesSet[permClass] {
		return allowlistEntryShared{}, &allowlistParseError{
			Path: path, SrcLine: srcLine, Line: raw,
			Reason: fmt.Sprintf("unknown permanent class %q (allowed: %s)", permClass, strings.Join(validPermClasses(), ", ")),
		}
	}
	reason := strings.TrimSpace(groups["reason"])
	if reason == "" {
		tagKind := "migration"
		if permClass != "" {
			tagKind = "permanent-class"
		}
		return allowlistEntryShared{}, &allowlistParseError{
			Path: path, SrcLine: srcLine, Line: raw,
			Reason: fmt.Sprintf("%s reason is empty; generic TODO is not accepted", tagKind),
		}
	}
	if strings.EqualFold(reason, "todo") {
		return allowlistEntryShared{}, &allowlistParseError{
			Path: path, SrcLine: srcLine, Line: raw,
			Reason: fmt.Sprintf("reason %q is too generic; describe the migration target or composition role", reason),
		}
	}
	return allowlistEntryShared{
		file:       groups["file"],
		line:       lineNum,
		importPath: groups["imp"],
		phase:      phase,
		permClass:  permClass,
		reason:     reason,
		srcLine:    srcLine,
	}, nil
}

// allowlistIndex is a file-path-prefix → key-set map used by main.go to
// constant-time test whether a given (file,line,import) tuple is exempt.
type allowlistIndex struct {
	keys map[string]bool
}

func newAllowlistIndex() *allowlistIndex {
	return &allowlistIndex{keys: map[string]bool{}}
}

// addFromFile loads path and merges its entries into the index. Missing
// allowlist files are not errors — they simply contribute zero exemptions.
func (idx *allowlistIndex) addFromFile(path string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	entries, err := parseAllowlistFile(path)
	if err != nil {
		return err
	}
	for _, e := range entries {
		idx.keys[e.key()] = true
	}
	return nil
}

// allows reports whether the given (repo-relative file, 1-based line,
// canonical import path) tuple is on the allowlist.
func (idx *allowlistIndex) allows(file string, line int, importPath string) bool {
	if idx == nil {
		return false
	}
	return idx.keys[fmt.Sprintf("%s:%d:%s", file, line, importPath)]
}
