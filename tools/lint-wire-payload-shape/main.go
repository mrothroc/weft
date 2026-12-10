// Command lint-wire-payload-shape enforces the wire-shape discipline:
// any code in the weft client that constructs (or hand-rolls a local
// mirror of) a cross-binary wire payload MUST route through the
// canonical type named in registry.go, not a private map[string]any or
// local struct.
//
// History
//
//   - An earlier change shipped a single-contract guard hard-coded to
//     CodeReviewProjectData. That contract is still in force; see
//     registry.go.
//
//   - A later change generalized the guard from a single hard-coded
//     shape into a registry of (CanonicalImport, FingerprintKeys,
//     NameSuffixes, ScanDirs, ExemptDirs) entries. Adding a contract
//     is now a one-entry diff to registry.go plus a paired Makefile
//     selftest target. The motivating second entry is ReviewUsage —
//     the SSEUsagePayload (cloud) ↔ pluginreview.Usage (weft)
//     cross-binary telemetry payload that an earlier change forced a
//     touch-rebuild for.
//
// What this guard checks (per registered contract)
//
//  1. map[string]any composite literals whose keys overlap the contract's
//     FingerprintKeys by 2+ keys.
//  2. Local struct type declarations whose JSON tags overlap the same
//     FingerprintKeys by 2+ tags.
//  3. Local struct type declarations whose name matches one of the
//     contract's NameSuffixes (e.g. *ProjectData / *ReviewPayload /
//     *WirePayload for CodeReviewProjectData).
//
// What this guard does NOT check
//
//   - The canonical owner package of each contract (ExemptDirs).
//   - Generated code (*.gen.go / *_generated.go).
//   - Test files (_test.go).
//   - Files annotated with `// weft:wire-shape-exempt KB:<id> reason: <why>`.
//
// This is the weft-side guard. A storage plugin that consumes the same wire
// contracts should keep an equivalent guard in lockstep when adding contracts
// that have a plugin-side scan surface.
//
// Self-tests: see Makefile targets lint-wire-payload-shape-selftest,
// lint-wire-payload-shape-name-selftest, lint-wire-payload-shape-usage-
// selftest. Each registry entry SHOULD have at least one selftest target.
package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
)

// exemptionMarker — same contract as the cloud guard. A later change
// generalized the guard to N wire contracts (see registry.go) but kept
// this marker single because exemption is a per-construction
// declaration, not a per-contract one.
const exemptionMarker = "weft:wire-shape-exempt"

type finding struct {
	file         string
	pos          token.Position
	pattern      string
	rationale    string
	identifier   string
	contractName string // which wireContract.Name fired this finding.
}

// selftestScratchSuffix is the reserved basename suffix for the Makefile
// lint-wire-payload-shape-*-selftest scratch offenders. The tree walk SKIPS any
// file with this suffix so a scratch file left transiently in a scanned dir by
// a CONCURRENT `make check` run (two runs on a machine without flock — e.g.
// macOS) is invisible to a real scan and cannot cause a false positive. The
// selftest still proves the guard fires by feeding its offender via
// -extra-file (scanned unconditionally below), so the guard's coverage is
// unchanged. Go's own toolchain already ignores leading-underscore files, so
// these names never enter a build.
const selftestScratchSuffix = "_selftest_offender.go"

func main() {
	root := flag.String("root", ".", "repository root to scan")
	// extraFiles lets a selftest feed an explicit offender file to the guard
	// WITHOUT placing it in a scanned tree directory (mirrors lint-file-length's
	// LINT_FILE_LENGTH_EXTRA_FILES). Extra files are scanned unconditionally
	// against EVERY contract — they are an explicit opt-in, so the reserved-name
	// tree skip above does NOT apply to them. Newline/space/comma separated.
	extraFiles := flag.String("extra-file", os.Getenv("LINT_WIRE_PAYLOAD_SHAPE_EXTRA_FILES"),
		"explicit offender file(s) to scan in addition to the tree (selftest hook; env LINT_WIRE_PAYLOAD_SHAPE_EXTRA_FILES)")
	flag.Parse()

	if _, err := os.Stat(*root); err != nil {
		fmt.Fprintf(os.Stderr, "lint-wire-payload-shape: cannot stat root %q: %v\n", *root, err)
		os.Exit(2)
	}

	var findings []finding
	scannedFiles := map[string]struct{}{} // dedup across contracts that share scan dirs
	processed := map[string]struct{}{}

	for _, absDir := range scanDirsToWalk(*root) {
		err := filepath.WalkDir(absDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if shouldSkipScanDir(*root, path) {
					return filepath.SkipDir
				}
				return nil
			}
			if shouldSkipTreeFile(path) {
				return nil
			}
			if _, ok := processed[path]; ok {
				return nil
			}
			processed[path] = struct{}{}

			contracts := relevantContractsForFile(*root, path)
			if len(contracts) == 0 {
				return nil
			}
			scannedFiles[path] = struct{}{}
			fileFindings, err := scanFileForContracts(path, contracts)
			if err != nil {
				return fmt.Errorf("scan %s: %w", path, err)
			}
			findings = append(findings, fileFindings...)
			return nil
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "lint-wire-payload-shape: walk %s: %v\n", absDir, err)
			os.Exit(2)
		}
	}

	// Explicit extra files (selftest hook): scan each against every contract,
	// unconditionally (no reserved-name skip — the caller opted in by naming it).
	// The path is an operator-supplied developer-tooling input (a selftest
	// offender), not attacker-controlled data; scanFile's read error surfaces a
	// missing/unreadable file. This is the same trust posture as -root above.
	for _, ef := range splitExtraFiles(*extraFiles) {
		for _, contract := range wireContracts {
			fileFindings, err := scanFile(ef, contract)
			if err != nil {
				fmt.Fprintf(os.Stderr, "lint-wire-payload-shape: scan extra-file %s for contract %s: %v\n", ef, contract.Name, err)
				os.Exit(2)
			}
			findings = append(findings, fileFindings...)
		}
		scannedFiles[ef] = struct{}{}
	}

	if len(scannedFiles) == 0 {
		// A scan that examined nothing cannot certify anything: refuse (exit 2,
		// "could not evaluate") rather than print a green OK over an empty set.
		// Missing contract scan dirs are skipped above, so a wrong -root or a
		// moved tree lands here instead of passing.
		fmt.Fprintf(os.Stderr, "lint-wire-payload-shape: scanned no files under %q across %d contract(s); refusing to report OK over an empty scan\n", *root, len(wireContracts))
		os.Exit(2)
	}

	if len(findings) == 0 {
		// Always state the denominator: a bare OK would claim more than the scan
		// established.
		fmt.Printf("lint-wire-payload-shape: OK (%d files scanned across %d contract(s))\n", len(scannedFiles), len(wireContracts))
		return
	}

	sort.Slice(findings, func(i, j int) bool {
		if findings[i].file != findings[j].file {
			return findings[i].file < findings[j].file
		}
		if findings[i].pos.Line != findings[j].pos.Line {
			return findings[i].pos.Line < findings[j].pos.Line
		}
		if findings[i].pos.Column != findings[j].pos.Column {
			return findings[i].pos.Column < findings[j].pos.Column
		}
		// Tie-break on contract name so output is fully deterministic
		// regardless of finding-generation order (the single-parse walk
		// emits per-AST-node across contracts; the prior per-contract walk
		// emitted contract-grouped). Findings at the same file:line:column
		// across different contracts therefore always sort the same way.
		return findings[i].contractName < findings[j].contractName
	})

	fmt.Fprintf(os.Stderr, "lint-wire-payload-shape: %d violation(s) found across %d contract(s):\n\n", len(findings), len(wireContracts))
	for _, f := range findings {
		fmt.Fprintf(os.Stderr, "  %s:%d:%d: [%s] %s %q — %s\n",
			f.file, f.pos.Line, f.pos.Column, f.contractName, f.pattern, f.identifier, f.rationale)
	}
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Each construction above is a hand-rolled cross-binary wire-shape that")
	fmt.Fprintln(os.Stderr, "bypasses the canonical type its contract names. Hand-rolled mirrors can")
	fmt.Fprintln(os.Stderr, "emit byte-different output for logically-identical input (different field")
	fmt.Fprintln(os.Stderr, "order, different omitempty discipline) and silently drift from the")
	fmt.Fprintln(os.Stderr, "producer when the canonical type's owner changes — exactly the")
	fmt.Fprintln(os.Stderr, "gates→review-service class of drift this guard exists to prevent.")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Fix by importing the canonical type named in each finding's contract, or")
	fmt.Fprintln(os.Stderr, "by calling its associated builder. If the shape is genuinely outside the")
	fmt.Fprintln(os.Stderr, "named contract, annotate the construction with:")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "    // weft:wire-shape-exempt KB:<id> reason: <why this is not the named wire shape>")
	os.Exit(1)
}

func scanDirsToWalk(root string) []string {
	seen := map[string]struct{}{}
	var dirs []string
	for _, contract := range wireContracts {
		for _, sub := range contract.ScanDirs {
			absDir := filepath.Join(root, sub)
			if _, err := os.Stat(absDir); err != nil {
				continue
			}
			if _, ok := seen[absDir]; ok {
				continue
			}
			seen[absDir] = struct{}{}
			dirs = append(dirs, absDir)
		}
	}
	return dirs
}

func shouldSkipScanDir(root, path string) bool {
	for _, contract := range wireContracts {
		if dirCanContainContractFiles(root, path, contract) && !isExemptDirFor(root, path, contract.ExemptDirs) {
			return false
		}
	}
	return true
}

func dirCanContainContractFiles(root, path string, contract wireContract) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	for _, sub := range contract.ScanDirs {
		// sub == "." (whole-repo scan dir) matches every directory; the
		// walk root itself (rel == ".") can contain any contract's files.
		if sub == "." || rel == "." || rel == sub || strings.HasPrefix(rel, sub+"/") || strings.HasPrefix(sub, rel+"/") {
			return true
		}
	}
	return false
}

func shouldSkipTreeFile(path string) bool {
	if !strings.HasSuffix(path, ".go") {
		return true
	}
	if strings.HasSuffix(path, "_test.go") {
		return true
	}
	if strings.HasSuffix(path, ".gen.go") || strings.HasSuffix(path, "_generated.go") {
		return true
	}
	// Reserved selftest-scratch name: skip so a concurrent run's
	// transient offender file cannot trip a real scan.
	return strings.HasSuffix(filepath.Base(path), selftestScratchSuffix)
}

func relevantContractsForFile(root, path string) []wireContract {
	var contracts []wireContract
	for _, contract := range wireContracts {
		if isUnderScanDir(root, path, contract.ScanDirs) && !isExemptDirFor(root, path, contract.ExemptDirs) {
			contracts = append(contracts, contract)
		}
	}
	return contracts
}

func isUnderScanDir(root, path string, scanDirs []string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	for _, sub := range scanDirs {
		// sub == "." denotes a whole-repo scan dir: every file is under it.
		// (filepath.Rel never returns a "./"-prefixed path, so a literal
		// "." scan dir would otherwise never match a real file.)
		if sub == "." || rel == sub || strings.HasPrefix(rel, sub+"/") {
			return true
		}
	}
	return false
}

// splitExtraFiles splits the -extra-file / LINT_WIRE_PAYLOAD_SHAPE_EXTRA_FILES
// value on whitespace and commas and drops empties. Returns nil for an empty
// input so the common no-extra-files path allocates nothing.
func splitExtraFiles(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ','
	})
	if len(fields) == 0 {
		return nil
	}
	return fields
}

// isExemptDirFor returns true if path falls under one of the contract's
// exempt subtrees. A prior refactor moved this from a global exemptDirs
// lookup so different contracts can carve out different exemptions.
func isExemptDirFor(root, path string, exemptDirs []string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	for _, ex := range exemptDirs {
		if rel == ex {
			return true
		}
		if strings.HasPrefix(rel, ex+"/") {
			return true
		}
	}
	return false
}

func scanFile(path string, contract wireContract) ([]finding, error) {
	return scanFileForContracts(path, []wireContract{contract})
}

func scanFileForContracts(path string, contracts []wireContract) ([]finding, error) {
	fset := token.NewFileSet()
	// #nosec G703 -- this is a developer-only lint tool. `path` comes from a
	// trusted source: either filepath.WalkDir over the repo, or an operator-
	// supplied -extra-file / LINT_WIRE_PAYLOAD_SHAPE_EXTRA_FILES selftest input.
	// There is no untrusted/attacker-controlled caller in this binary.
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}

	exempt := map[int]bool{}
	for _, group := range f.Comments {
		hasMarker := false
		for _, c := range group.List {
			if strings.Contains(c.Text, exemptionMarker) {
				hasMarker = true
				break
			}
		}
		if !hasMarker {
			continue
		}
		startLine := fset.Position(group.Pos()).Line
		endLine := fset.Position(group.End()).Line
		for line := startLine; line <= endLine; line++ {
			exempt[line] = true
		}
		// Cover up to 3 lines past the comment group (godoc-style
		// blocks have blank lines between the marker comment and the
		// next declaration).
		for line := endLine + 1; line <= endLine+3; line++ {
			exempt[line] = true
		}
	}

	var out []finding
	ast.Inspect(f, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			for _, contract := range contracts {
				fnd, ok := checkCompositeLit(fset, path, node, contract)
				if ok && !exempt[fnd.pos.Line] {
					out = append(out, fnd)
				}
			}
		case *ast.TypeSpec:
			for _, contract := range contracts {
				fnd, ok := checkTypeSpec(fset, path, node, contract)
				if ok && !exempt[fnd.pos.Line] {
					out = append(out, fnd)
				}
			}
		}
		return true
	})
	return out, nil
}

// checkCompositeLit and checkTypeSpec take a contract so the finding
// carries the contract name (for multi-contract diagnostics) and the
// rationale references the right canonical import path.
func checkCompositeLit(fset *token.FileSet, path string, lit *ast.CompositeLit, contract wireContract) (finding, bool) {
	mapType, ok := lit.Type.(*ast.MapType)
	if !ok {
		return finding{}, false
	}
	if ident, ok := mapType.Key.(*ast.Ident); !ok || ident.Name != "string" {
		return finding{}, false
	}
	matches := 0
	var sampleKey string
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		basicLit, ok := kv.Key.(*ast.BasicLit)
		if !ok || basicLit.Kind != token.STRING {
			continue
		}
		key := strings.Trim(basicLit.Value, `"`)
		if _, hit := contract.FingerprintKeys[key]; hit {
			matches++
			if sampleKey == "" {
				sampleKey = key
			}
		}
	}
	if matches < 2 {
		return finding{}, false
	}
	guidance := contract.ExtraGuidance
	if guidance == "" {
		guidance = fmt.Sprintf("import the canonical type from %s instead", contract.CanonicalImport)
	}
	return finding{
		file:         path,
		pos:          fset.Position(lit.Pos()),
		pattern:      fmt.Sprintf("map literal with %s wire keys", contract.Name),
		rationale:    fmt.Sprintf("%d %s keys present (e.g. %q); %s", matches, contract.Name, sampleKey, guidance),
		identifier:   fmt.Sprintf("map[string]...{%q, ...}", sampleKey),
		contractName: contract.Name,
	}, true
}

func checkTypeSpec(fset *token.FileSet, path string, spec *ast.TypeSpec, contract wireContract) (finding, bool) {
	structType, ok := spec.Type.(*ast.StructType)
	if !ok {
		return finding{}, false
	}
	for _, suffix := range contract.NameSuffixes {
		if strings.HasSuffix(spec.Name.Name, suffix) {
			return finding{
				file:         path,
				pos:          fset.Position(spec.Pos()),
				pattern:      fmt.Sprintf("struct with %s name suffix", contract.Name),
				rationale:    fmt.Sprintf("name suffix %q signals %s wire intent; import %s instead", suffix, contract.Name, contract.CanonicalImport),
				identifier:   spec.Name.Name,
				contractName: contract.Name,
			}, true
		}
	}
	matches := 0
	var sampleTag string
	for _, field := range structType.Fields.List {
		if field.Tag == nil {
			continue
		}
		tagStr := strings.Trim(field.Tag.Value, "`")
		jsonTag := extractJSONTag(tagStr)
		if comma := strings.Index(jsonTag, ","); comma >= 0 {
			jsonTag = jsonTag[:comma]
		}
		jsonTag = strings.TrimSpace(jsonTag)
		if _, hit := contract.FingerprintKeys[jsonTag]; hit {
			matches++
			if sampleTag == "" {
				sampleTag = jsonTag
			}
		}
	}
	if matches < 2 {
		return finding{}, false
	}
	guidance := contract.ExtraGuidance
	if guidance == "" {
		guidance = fmt.Sprintf("import the canonical type from %s instead", contract.CanonicalImport)
	}
	return finding{
		file:         path,
		pos:          fset.Position(spec.Pos()),
		pattern:      fmt.Sprintf("struct with %s JSON tags", contract.Name),
		rationale:    fmt.Sprintf("%d %s JSON tags present (e.g. %q); %s", matches, contract.Name, sampleTag, guidance),
		identifier:   spec.Name.Name,
		contractName: contract.Name,
	}, true
}

// extractJSONTag returns the value of the `json` key from a struct tag string.
// The caller passes the tag with surrounding backticks already trimmed, which
// is exactly the form reflect.StructTag.Get expects.
func extractJSONTag(tag string) string {
	return reflect.StructTag(tag).Get("json")
}
