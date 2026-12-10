// Command lint-core-purity is a core-purity guard.
//
// It walks the generic host packages, parses each file with go/parser, and
// reports a violation when any of the following appear without an allowlist
// marker:
//
//  1. An import whose path points from a generic host package into a plugin
//     implementation or SDLC-only contract.
//
//  2. A struct field whose name matches a forbidden token. Forbidden tokens
//     are SDLC-shaped concepts that an earlier refactoring sequence removed
//     from core. Re-adding them without explanation reverses that work.
//
//  3. A top-level constant or var declaration whose string value matches a
//     forbidden HITL action-class label. Function-body uses (e.g., a switch
//     case comparing against the label string) are allowed because they
//     implement the worker contract — the plugin produces the label, core
//     compares it. Top-level typed constants would re-introduce the symbol
//     that was previously deleted.
//
//  4. A field of pointer-to-Usage type when the local Usage struct carries
//     LLM-cost-shaped fields (PromptTokens / CompletionTokens / CostUSD).
//     This catches the pattern removed in an earlier refactor, regardless of the field name.
//
// Allowlist marker: a comment containing "purity-allow:<reason>" on the same
// line as the offending token, or in the doc comment immediately attached to
// the offending declaration, exempts that line. The reason must be non-empty.
// Reviewers see every exemption in the diff because the marker is in source.
//
// Enforce mode exit code: 0 if no violations, 1 otherwise. Violations print
// one per line in the format <file>:<line>: <kind>: <name> <message>.
// Report mode prints every violation to stdout, marks allowlisted rows, and
// exits 0 so the full-host residual coupling surface can be committed as an
// inventory artifact. Both modes exit 2 if the scan cannot be completed.
//
// The host-scope-interpretation pass additionally checks the explicit production
// file budget in default enforce mode. It is a syntax/type-informed guard, not
// an information-flow proof. Scope-named definitions/uses and aliases of the
// exact workspace forwarding object are rejected. General alias flow through
// neutrally named objects, dynamic keys, reflection, encoded strings and
// interprocedural flow still require source review. The scope pass has no inline
// exemption; its single transport exception is documented in workspaceProxyObjects.
//
// Usage:
//
//	go run ./tools/lint-core-purity                                                 # enforce hard-gate scope (incl. host-test plugin imports)
//	go run ./tools/lint-core-purity -mode=report -scope=full-host -format=markdown  # emit dry-run inventory
//	go run ./tools/lint-core-purity -mode=host-test-report                          # inventory host test imports from weft-local (exit 0)
//	go run ./tools/lint-core-purity -dir DIR                                        # walk DIR (used by tests)
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// allowMarker is the inline comment that exempts a line from purity checks.
// Format: "purity-allow:<reason>" where reason is non-empty.
const allowMarker = "purity-allow:"

// lint walks root, parses every Go file, and returns any violations.
//
// Convenience wrapper used by tests that don't need allowlist exemption
// (most synthetic-fixture tests live in temp dirs that won't match any
// allowlist entry anyway). Production walks should use lintWithAllowlist
// so per-line domain-import exemptions are honoured.
func lint(root string) ([]violation, error) {
	return lintWithAllowlist(root, "", nil)
}

// findRepoRoot ascends from the current working directory looking for go.mod.
// It is used by main() to resolve the location of the pending allowlist
// files regardless of where the binary is invoked.
func findRepoRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	root := wd
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			return root, nil
		}
		parent := filepath.Dir(root)
		if parent == root {
			return "", fmt.Errorf("no go.mod found ascending from %s", wd)
		}
		root = parent
	}
}

// lintWithAllowlist is lint() with explicit per-line domain-import exemption
// support. repoRoot, when non-empty, is used to convert absolute file paths
// into repo-relative keys for allowlist lookup.
func lintWithAllowlist(root, repoRoot string, idx *allowlistIndex) ([]violation, error) {
	return lintWithOptions(root, repoRoot, idx, true, false)
}

func lintWithOptions(root, repoRoot string, idx *allowlistIndex, honorAllowlist, required bool) ([]violation, error) {
	var found []violation

	walkErr := walkGoFiles(root, required, isGoFile, func(path string) error {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}

		isTest := isGoTestFile(path)
		isPluginOwned := inPluginOwnedTree(path)

		// Build a position->comment map keyed by line for fast allowlist
		// lookup. The map covers the line each comment terminates on.
		allowed := buildAllowedLines(fset, f)
		noAllowedLines := map[int]bool{}
		var fileViolations []violation

		// Field-name check: only on non-test files. Tests legitimately
		// use forbidden tokens in fixtures and fakes.
		if !isTest {
			fileViolations = append(fileViolations, checkForbiddenImports(fset, f, path)...)
			fileViolations = append(fileViolations, checkStructFields(fset, f, path, noAllowedLines)...)
			fileViolations = append(fileViolations, checkUsageShape(fset, f, path, noAllowedLines)...)
			if !isPluginOwned {
				fileViolations = append(fileViolations, checkJSONTags(fset, f, path, noAllowedLines)...)
				fileViolations = append(fileViolations, checkKnowledgeOntologyJSONTags(fset, f, path, noAllowedLines)...)
				fileViolations = append(fileViolations, checkKnowledgeOntologyIdentifiers(fset, f, path, noAllowedLines)...)
				fileViolations = append(fileViolations, checkSemanticStrings(fset, f, path, noAllowedLines)...)
				fileViolations = append(fileViolations, checkSemanticComments(fset, f, path, noAllowedLines)...)
				fileViolations = append(fileViolations, checkAuthLeakageNames(fset, f, path, noAllowedLines)...)
				fileViolations = append(fileViolations, checkProviderCloudNames(fset, f, path, noAllowedLines)...)
				fileViolations = append(fileViolations, checkHostComposedPluginWire(fset, f, path, noAllowedLines)...)
				fileViolations = append(fileViolations, checkKnowledgeOntologyStrings(fset, f, path, noAllowedLines)...)
				fileViolations = append(fileViolations, checkKnowledgeOntologyComments(fset, f, path, noAllowedLines)...)
			}
		}

		// Top-level literal check: applies to all files. A test file
		// that redeclares a forbidden constant is just as much a leak
		// as a non-test file.
		fileViolations = append(fileViolations, checkTopLevelLiterals(fset, f, path, noAllowedLines, forbiddenTopLevelLiterals)...)
		if !isTest {
			fileViolations = append(fileViolations, checkTopLevelLiterals(fset, f, path, noAllowedLines, forbiddenDomainTopLevelLiterals)...)
		}

		// Scoped status-literal check: SDLC/task lifecycle status NAMES are
		// forbidden anywhere (incl. function bodies) in the generic process
		// state machine and scheduler production files, so a reintroduced
		// name-inference switch fails the lint. Production files only — test
		// fixtures legitimately use these names as workflow data.
		if !isTest && inScopedStatusLiteralPath(path) {
			fileViolations = append(fileViolations, checkScopedStatusLiterals(fset, f, path, noAllowedLines)...)
		}

		// Scoped gate-family-literal check: a hard-coded SDLC gate-family
		// ordering list (e.g. []string{"design","code",...}) must not reappear
		// in internal/process production files. Core derives family ordering
		// from registration order, so the literal list was removed; this guard
		// catches its reintroduction. Production files only.
		if !isTest && inGateFamilyLiteralPath(path) {
			fileViolations = append(fileViolations, checkGateFamilyOrderingLiterals(fset, f, path, noAllowedLines)...)
		}

		// Top-level identifier check: applies to non-test files. Tests
		// may legitimately reference forbidden identifiers via the
		// purity-allow marker on imported names; declaring them at
		// top-level inside core/internal/plugin/internal/process is
		// always a leak.
		if !isTest {
			fileViolations = append(fileViolations, checkForbiddenIdentifiers(fset, f, path, noAllowedLines)...)
		}

		markAllowlisted(fileViolations, f, path, allowed, repoRoot, idx)
		for _, v := range fileViolations {
			if honorAllowlist && v.allowlisted {
				continue
			}
			found = append(found, v)
		}

		return nil
	})

	if walkErr != nil {
		return nil, walkErr
	}
	return found, nil
}

func inPluginOwnedTree(path string) bool {
	slash := filepath.ToSlash(path)
	return strings.Contains(slash, "/plugins/") || strings.HasPrefix(slash, "plugins/")
}

// buildAllowedLines returns the set of line numbers exempted by a
// purity-allow marker with a non-empty reason. Trailing line comments exempt
// only their own line. Doc comments exempt their own line and the declaration
// line they document.
func buildAllowedLines(fset *token.FileSet, f *ast.File) map[int]bool {
	allowed := map[int]bool{}
	docTargets := docCommentTargetLines(fset, f)
	for _, cg := range f.Comments {
		groupHasMarker := false
		for _, c := range cg.List {
			text := c.Text
			idx := strings.Index(text, allowMarker)
			if idx < 0 {
				continue
			}
			reason := strings.TrimSpace(text[idx+len(allowMarker):])
			// Strip closing "*/" if it's a /* */ comment.
			reason = strings.TrimSuffix(reason, "*/")
			reason = strings.TrimSpace(reason)
			if reason == "" {
				continue
			}
			pos := fset.Position(c.End())
			allowed[pos.Line] = true
			groupHasMarker = true
		}
		if !groupHasMarker {
			continue
		}
		declLine, ok := docTargets[cg]
		if !ok {
			continue
		}
		groupEnd := fset.Position(cg.End()).Line
		if groupEnd < declLine {
			allowed[declLine] = true
		}
	}
	return allowed
}

func docCommentTargetLines(fset *token.FileSet, f *ast.File) map[*ast.CommentGroup]int {
	targets := map[*ast.CommentGroup]int{}
	add := func(cg *ast.CommentGroup, pos token.Pos) {
		if cg == nil || pos == token.NoPos {
			return
		}
		targets[cg] = fset.Position(pos).Line
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			add(x.Doc, x.Name.Pos())
		case *ast.GenDecl:
			add(x.Doc, x.Pos())
		case *ast.ImportSpec:
			add(x.Doc, x.Pos())
		case *ast.TypeSpec:
			add(x.Doc, x.Name.Pos())
		case *ast.ValueSpec:
			if len(x.Names) > 0 {
				add(x.Doc, x.Names[0].Pos())
			} else {
				add(x.Doc, x.Pos())
			}
		case *ast.Field:
			if len(x.Names) > 0 {
				add(x.Doc, x.Names[0].Pos())
			} else {
				add(x.Doc, x.Type.Pos())
			}
		}
		return true
	})
	return targets
}

// checkForbiddenImports reports production imports from generic host packages
// into plugin implementations or SDLC-only contracts.
//
// For the `domain-import` rule category (covers internal/model,
// internal/storage, internal/service, internal/review), both escape hatches
// that previously hid transitional debt from review were retired:
//
//   - The package-level `// purity-allow:domain-import:<reason>` marker.
//   - The line-adjacent `// purity-allow:<reason>` marker.
//
// Exemptions for transitional domain imports must now appear as per-line
// entries in tools/lint-core-purity/testdata/allowlist-internal-<dir>.txt
// — the same file consulted by the pending-fail gate in pending_test.go.
// That allowlist is bidirectionally enforced (new imports without an entry
// fail; stale entries without a matching import also fail), so every
// transitional import shows up exactly once in code review.
//
// All other rule categories (plugin-import, sdlc-contract-import,
// deleted-internal-gate-import) keep their file-level allow markers because
// they describe categorical, structural escapes rather than per-call-site
// migration debt.
func checkForbiddenImports(fset *token.FileSet, f *ast.File, path string) []violation {
	var out []violation
	for _, spec := range f.Imports {
		importPath := strings.Trim(spec.Path.Value, "`\"")
		var matches []forbiddenImportRule
		longestPrefix := 0
		for _, rule := range forbiddenImportRules {
			if !importPathMatchesRule(importPath, rule.prefix) {
				continue
			}
			prefixLen := len(rule.prefix)
			if prefixLen > longestPrefix {
				longestPrefix = prefixLen
				matches = matches[:0]
			}
			if prefixLen == longestPrefix {
				matches = append(matches, rule)
			}
		}
		for _, rule := range matches {
			pos := fset.Position(spec.Path.Pos())
			out = append(out, violation{
				file:    path,
				line:    pos.Line,
				kind:    rule.kind,
				name:    importPath,
				message: rule.message,
			})
		}
	}
	return out
}

func importPathMatchesRule(importPath, prefix string) bool {
	if strings.HasSuffix(prefix, "/") {
		return strings.HasPrefix(importPath, prefix)
	}
	return importPath == prefix || strings.HasPrefix(importPath, prefix+"/")
}

func markAllowlisted(violations []violation, f *ast.File, path string, allowed map[int]bool, repoRoot string, idx *allowlistIndex) {
	rel, hasRel := repoRelPath(repoRoot, path)
	for i := range violations {
		v := &violations[i]
		category := allowCategoryForViolation(*v)
		if hasRel && hardFailNoExemptionCategory(category) && isHardFailNoExemptionFile(rel) {
			continue
		}
		if allowlistAllowsImport(*v, path, repoRoot, idx) {
			v.allowlisted = true
			continue
		}
		if hasRel && category == "plugin-import" && isForceToAllowlistPluginImportFile(rel) {
			// Force-to-allowlist: in these exit-gate packages, inline
			// purity-allow:plugin-import markers are ignored; exemptions must
			// live in an allowlist file (already checked above) so the exit gate
			// can audit them. Do NOT honor inline or line-adjacent markers.
			continue
		}
		if category == "domain-import" {
			// Domain-import exemptions live exclusively in the
			// pending-purity allowlist files. Inline
			// `// purity-allow:...` markers and file-level
			// `purity-allow:domain-import:...` markers are
			// intentionally NOT consulted here.
			continue
		}
		if category != "" && hasCategoryAllow(f, category) {
			v.allowlisted = true
			continue
		}
		if allowed[v.line] {
			v.allowlisted = true
		}
	}
}

func allowlistAllowsImport(v violation, path, repoRoot string, idx *allowlistIndex) bool {
	if idx == nil || repoRoot == "" || allowCategoryForViolation(v) == "" {
		return false
	}
	rel, ok := repoRelPath(repoRoot, path)
	if !ok {
		return false
	}
	return idx.allows(rel, v.line, v.name)
}

func allowCategoryForViolation(v violation) string {
	switch v.kind {
	case "forbidden-import":
		return "deleted-internal-gate-import"
	case "forbidden-plugin-import":
		return "plugin-import"
	case "forbidden-sdlc-contract-import":
		return "sdlc-contract-import"
	case "forbidden-domain-import":
		return "domain-import"
	default:
		return ""
	}
}

func hardFailNoExemptionCategory(category string) bool {
	switch category {
	case "plugin-import", "domain-import", "sdlc-contract-import":
		return true
	default:
		return false
	}
}

func hasCategoryAllow(f *ast.File, category string) bool {
	needle := "purity-allow:" + category + ":"
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if strings.Contains(c.Text, needle) {
				return true
			}
		}
	}
	return false
}

// checkStructFields walks every struct type literal in the file and reports
// fields whose names match the forbidden set.
func checkStructFields(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	var out []violation
	ast.Inspect(f, func(n ast.Node) bool {
		st, ok := n.(*ast.StructType)
		if !ok || st.Fields == nil {
			return true
		}
		for _, field := range st.Fields.List {
			for _, name := range field.Names {
				reason, forbidden := forbiddenFieldNames[name.Name]
				if !forbidden {
					continue
				}
				pos := fset.Position(name.Pos())
				if allowed[pos.Line] {
					continue
				}
				out = append(out, violation{
					file:    path,
					line:    pos.Line,
					kind:    "forbidden-field",
					name:    name.Name,
					message: reason,
				})
			}
		}
		return true
	})
	return out
}

func checkJSONTags(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	return checkJSONTagsAgainst(fset, f, path, allowed, forbiddenJSONTags, "forbidden-json-tag")
}

func checkSemanticStrings(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	var out []violation
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		pos := fset.Position(lit.Pos())
		if allowed[pos.Line] {
			return true
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		if strings.Contains(value, "json:") {
			return true
		}
		if term, reason, ok := forbiddenSemanticTerm(value); ok {
			out = append(out, violation{
				file:    path,
				line:    pos.Line,
				kind:    "forbidden-string",
				name:    term,
				message: reason,
			})
		}
		return true
	})
	return out
}

func checkSemanticComments(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	var out []violation
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			pos := fset.Position(c.Pos())
			if allowed[pos.Line] {
				continue
			}
			if term, reason, ok := forbiddenSemanticTerm(c.Text); ok {
				out = append(out, violation{
					file:    path,
					line:    pos.Line,
					kind:    "forbidden-comment",
					name:    term,
					message: reason,
				})
			}
		}
	}
	return out
}

func forbiddenSemanticTerm(text string) (string, string, bool) {
	return forbiddenTerm(text, forbiddenSemanticTerms, false)
}

// checkTopLevelLiterals walks GenDecls (const, var) at file scope and reports
// string literal values that match the forbidden set. Function-body literals
// are intentionally NOT inspected — that is where the worker contract reads
// the labels emitted by plugins.
func checkTopLevelLiterals(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool, forbidden map[string]string) []violation {
	var out []violation
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		if gd.Tok != token.CONST && gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, value := range vs.Values {
				lit, ok := value.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				// Strip surrounding quotes.
				raw := strings.Trim(lit.Value, "`\"")
				reason, forbidden := forbidden[raw]
				if !forbidden {
					continue
				}
				pos := fset.Position(lit.Pos())
				if allowed[pos.Line] {
					continue
				}
				out = append(out, violation{
					file:    path,
					line:    pos.Line,
					kind:    "forbidden-literal",
					name:    raw,
					message: reason,
				})
			}
		}
	}
	return out
}

// checkUsageShape detects the LLM-cost-shaped Usage struct re-introduction.
// A struct named "Usage" in the file with any of the usageShapeFields, OR
// any field of type *Usage when such a Usage type exists in the same file,
// counts as a violation. This catches the pattern that was extracted from
// core in an earlier refactor, even when the carrier struct is renamed.
func checkUsageShape(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	var out []violation

	// First pass: locate any "Usage" type declaration with the cost shape.
	var usageDecl *ast.TypeSpec
	hasShape := false
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || ts.Name.Name != "Usage" {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok || st.Fields == nil {
				continue
			}
			for _, field := range st.Fields.List {
				for _, name := range field.Names {
					if usageShapeFields[name.Name] {
						hasShape = true
					}
				}
			}
			usageDecl = ts
		}
	}

	if !hasShape || usageDecl == nil {
		return out
	}

	pos := fset.Position(usageDecl.Pos())
	if !allowed[pos.Line] {
		out = append(out, violation{
			file:    path,
			line:    pos.Line,
			kind:    "forbidden-usage-shape",
			name:    "Usage",
			message: "Usage struct carries LLM-cost-shaped fields (PromptTokens/CompletionTokens/CostUSD); extracted from core in an earlier refactor",
		})
	}
	return out
}

// checkForbiddenIdentifiers walks top-level type, var, const, and func
// declarations and reports any whose declared name matches the forbidden
// set. Non-declaration uses (e.g. method calls on imported names) are
// intentionally NOT inspected — those are caller-side and handled by the
// import-boundary guard in internal/scripts/lint-core-purity-imports.
func checkForbiddenIdentifiers(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	var out []violation
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					reason, forbidden := forbiddenIdentifiers[s.Name.Name]
					if !forbidden {
						continue
					}
					pos := fset.Position(s.Name.Pos())
					if allowed[pos.Line] {
						continue
					}
					out = append(out, violation{
						file:    path,
						line:    pos.Line,
						kind:    "forbidden-identifier",
						name:    s.Name.Name,
						message: reason,
					})
				case *ast.ValueSpec:
					for _, name := range s.Names {
						reason, forbidden := forbiddenIdentifiers[name.Name]
						if !forbidden {
							continue
						}
						pos := fset.Position(name.Pos())
						if allowed[pos.Line] {
							continue
						}
						out = append(out, violation{
							file:    path,
							line:    pos.Line,
							kind:    "forbidden-identifier",
							name:    name.Name,
							message: reason,
						})
					}
				}
			}
		case *ast.FuncDecl:
			// Skip methods (functions with a receiver) — only report
			// top-level function declarations.
			if d.Recv != nil && len(d.Recv.List) > 0 {
				continue
			}
			reason, forbidden := forbiddenIdentifiers[d.Name.Name]
			if !forbidden {
				continue
			}
			pos := fset.Position(d.Name.Pos())
			if allowed[pos.Line] {
				continue
			}
			out = append(out, violation{
				file:    path,
				line:    pos.Line,
				kind:    "forbidden-identifier",
				name:    d.Name.Name,
				message: reason,
			})
		}
	}
	return out
}
