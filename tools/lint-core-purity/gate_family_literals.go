package main

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"strings"
)

// sdlcGateFamilyLiterals are the SDLC gate-family NAMES whose hard-coded
// ordering list was removed from internal/process in the OSS core-neutrality
// work. Core treats gate families as opaque and derives cross-family iteration
// order from registration order (see internal/process.GateRegistry.familyOrder);
// it must never re-acquire a baked-in, SDLC-shaped family ordering. A
// reintroduced ordering list such as
//
//	var gateFamily = []string{"design", "code", "plan", "release", "escalation", "verification"}
//
// would re-couple the generic registry to SDLC vocabulary. This guard catches
// that reintroduction.
var sdlcGateFamilyLiterals = map[string]string{
	"design":       "SDLC gate-family name; generic gate registry must derive ordering from registration order, not a hard-coded family list",
	"code":         "SDLC gate-family name; generic gate registry must derive ordering from registration order, not a hard-coded family list",
	"plan":         "SDLC gate-family name; generic gate registry must derive ordering from registration order, not a hard-coded family list",
	"release":      "SDLC gate-family name; generic gate registry must derive ordering from registration order, not a hard-coded family list",
	"escalation":   "SDLC gate-family name; generic gate registry must derive ordering from registration order, not a hard-coded family list",
	"verification": "SDLC gate-family name; generic gate registry must derive ordering from registration order, not a hard-coded family list",
}

// gateFamilyLiteralPaths are the production package path fragments where a
// hard-coded gate-family ordering list is forbidden. A file matches when its
// slash-normalized path contains one of these fragments.
var gateFamilyLiteralPaths = []string{
	"internal/process/",
}

// inGateFamilyLiteralPath reports whether path is one of the production packages
// (internal/process) where a hard-coded SDLC gate-family ordering list is
// forbidden.
func inGateFamilyLiteralPath(path string) bool {
	slash := filepath.ToSlash(path)
	for _, frag := range gateFamilyLiteralPaths {
		if strings.Contains(slash, frag) {
			return true
		}
	}
	return false
}

// checkGateFamilyOrderingLiterals reports a violation when an SDLC gate-family
// name appears as a direct element of a slice/array composite literal — the
// shape of a hard-coded family ordering list — anywhere (top-level or function
// body) in a scoped production file.
//
// The check is intentionally restricted to DIRECT string-literal elements of a
// composite literal. This precisely targets the removed
// `[]string{"design", "code", ...}` construct and any inline re-add, while NOT
// flagging:
//   - map-keyed or struct-keyed composites (their elements are *ast.KeyValueExpr,
//     not bare *ast.BasicLit), e.g. registration maps keyed by family name; and
//   - switch-case tags and equality comparisons (not composite-literal elements),
//     e.g. the legitimate `case "verification":` escalation-strategy switch in
//     internal/process/escalation.go.
//
// Callers MUST gate this on inGateFamilyLiteralPath(path) so the narrow scope
// holds; running it tree-wide would false-positive on legitimate slice data.
func checkGateFamilyOrderingLiterals(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	var out []violation
	ast.Inspect(f, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		for _, elt := range cl.Elts {
			lit, ok := elt.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			raw := strings.Trim(lit.Value, "`\"")
			reason, forbidden := sdlcGateFamilyLiterals[raw]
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
				kind:    "forbidden-gate-family-literal",
				name:    raw,
				message: reason,
			})
		}
		return true
	})
	return out
}
