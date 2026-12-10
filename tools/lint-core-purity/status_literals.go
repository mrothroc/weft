package main

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"strings"
)

// scopedStatusLiterals are SDLC/task lifecycle status NAMES that must never
// appear as a string literal — top-level OR inside a function body — in the
// generic process state machine (core/process) or the generic scheduler
// (internal/daemon/scheduler). Unlike forbiddenDomainTopLevelLiterals (which
// only inspects const/var declarations), this set is checked everywhere within
// the scoped production paths so a reintroduced name-inference switch — e.g.
// `switch name { case "cancelled", "failed": ... }` or `if status == "claimed"`
// — fails the lint. The neutralized ClaimableStates()/TerminalStates() read
// declared State.Claimable / State.TerminalKind metadata and contain NONE of
// these literals; this guard keeps it that way.
//
// Scope is deliberately narrow (status NAMES, scoped production paths only) so
// generic words don't false-positive elsewhere. These are DATA values that
// belong in workflow YAML and in the plugin's status→role mapping, not in
// generic Go.
var scopedStatusLiterals = map[string]string{
	"claimed":   "SDLC lifecycle status name; generic process/scheduler must read declared State metadata, not match this name",
	"deployed":  "SDLC release status name; generic process/scheduler must read declared State metadata, not match this name",
	"completed": "SDLC task status name; generic process/scheduler must read declared State metadata, not match this name",
	"done":      "task status name; generic process/scheduler must read declared State metadata, not match this name",
	"cancelled": "SDLC lifecycle status name; generic process/scheduler must classify terminals by declared terminal_kind, not match this name",
	"failed":    "lifecycle status name; generic process/scheduler must classify terminals by declared terminal_kind, not match this name",
}

// scopedStatusLiteralPaths are the production package path fragments where
// scopedStatusLiterals are forbidden. A file matches when its slash-normalized
// path contains one of these fragments.
var scopedStatusLiteralPaths = []string{
	"core/process/",
	"internal/daemon/scheduler/",
}

// inScopedStatusLiteralPath reports whether path is one of the production
// packages (core/process, internal/daemon/scheduler) where scopedStatusLiterals
// are forbidden anywhere in the source — not just in top-level declarations.
func inScopedStatusLiteralPath(path string) bool {
	slash := filepath.ToSlash(path)
	for _, frag := range scopedStatusLiteralPaths {
		if strings.Contains(slash, frag) {
			return true
		}
	}
	return false
}

// checkScopedStatusLiterals walks EVERY string literal in the file (including
// function bodies) and reports any that match scopedStatusLiterals. It is the
// guard that makes the R2.5 neutralization durable: a reintroduced name switch
// or status comparison in core/process or internal/daemon/scheduler — the exact
// pattern removed from ClaimableStates()/TerminalStates() — fails the lint.
//
// Callers MUST gate this on inScopedStatusLiteralPath(path) so the narrow scope
// holds; running it tree-wide would false-positive on legitimate data.
func checkScopedStatusLiterals(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	var out []violation
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		raw := strings.Trim(lit.Value, "`\"")
		reason, forbidden := scopedStatusLiterals[raw]
		if !forbidden {
			return true
		}
		pos := fset.Position(lit.Pos())
		if allowed[pos.Line] {
			return true
		}
		out = append(out, violation{
			file:    path,
			line:    pos.Line,
			kind:    "forbidden-scoped-status-literal",
			name:    raw,
			message: reason,
		})
		return true
	})
	return out
}
