package main

import (
	"go/ast"
	"go/token"
	"strings"
)

// classify returns the bucket name for an import path, or "" if the
// import is not interesting. Domain imports take precedence over broad
// plugin imports because plugins/weft-local/storage is a public proxy for
// the SDLC storage surface and should stay in the domain-import bucket.
func classify(importPath string) string {
	for _, p := range domainPrefixes {
		if importPath == p || strings.HasPrefix(importPath, p+"/") {
			return "domain_imports"
		}
	}
	if importPath == pluginRoot || strings.HasPrefix(importPath, pluginPrefix) {
		return "direct_plugin_imports"
	}
	return ""
}

// buildAllowedLines collects every line-level purity-allow:<reason>
// marker in the file. The map is keyed by both the line the marker
// terminates on AND the line immediately after, to handle the
// doc-comment case where the marker sits in the comment block
// directly above the import line.
//
// Category-level markers (purity-allow:<category>:<reason>, where
// <category> is one of the lint guard's allowCategory tokens) are
// SKIPPED here so they cannot accidentally mask the wrong line; they
// are handled separately by buildCategoryAllowReasons and applied
// file-wide, matching lint-core-purity's behavior.
func buildAllowedLines(fset *token.FileSet, f *ast.File) map[int]string {
	allowed := map[int]string{}
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			text := c.Text
			idx := strings.Index(text, allowMarker)
			if idx < 0 {
				continue
			}
			reason := strings.TrimSpace(text[idx+len(allowMarker):])
			reason = strings.TrimSuffix(reason, "*/")
			reason = strings.TrimSpace(reason)
			if reason == "" {
				continue
			}
			if isCategoryMarker(reason) {
				continue
			}
			pos := fset.Position(c.End())
			if _, ok := allowed[pos.Line]; !ok {
				allowed[pos.Line] = reason
			}
			if _, ok := allowed[pos.Line+1]; !ok {
				allowed[pos.Line+1] = reason
			}
		}
	}
	return allowed
}

// buildCategoryAllowReasons returns a map from category token (e.g.
// "plugin-import") to the first reason found in any comment matching
// "purity-allow:<category>:<reason>". The lint guard treats the
// presence of such a marker as a file-wide exemption, so the
// inventory mirrors that: the category bucket is keyed once per file
// and applied to every matching import. Subsequent markers for the
// same category in the same file are not recorded — the lint guard
// short-circuits on the first match for parity.
func buildCategoryAllowReasons(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			text := c.Text
			idx := strings.Index(text, allowMarker)
			if idx < 0 {
				continue
			}
			tail := strings.TrimSpace(text[idx+len(allowMarker):])
			tail = strings.TrimSuffix(tail, "*/")
			tail = strings.TrimSpace(tail)
			// A category marker has the shape "<category>:<reason>";
			// without the second colon it's a line-level marker
			// already handled by buildAllowedLines.
			colon := strings.Index(tail, ":")
			if colon <= 0 {
				continue
			}
			cat := strings.TrimSpace(tail[:colon])
			reason := strings.TrimSpace(tail[colon+1:])
			if cat == "" || reason == "" {
				continue
			}
			if _, ok := out[cat]; !ok {
				out[cat] = reason
			}
		}
	}
	return out
}

// isCategoryMarker returns true if the trailing portion of a
// purity-allow marker begins with a known lint-core-purity category
// token followed by a colon. The set is duplicated here (rather than
// imported) because tools/lint-core-purity is in a separate package
// and we want to keep the inventory free of internal dependencies.
// If lint-core-purity adds a new category, mirror it here.
func isCategoryMarker(tail string) bool {
	colon := strings.Index(tail, ":")
	if colon <= 0 {
		return false
	}
	switch strings.TrimSpace(tail[:colon]) {
	case "plugin-import", "domain-import", "sdlc-contract-import", "deleted-internal-gate-import":
		return true
	}
	return false
}
