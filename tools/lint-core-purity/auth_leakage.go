package main

// auth_leakage.go is the auth-and-worker boundary guard for the
// core-purity lint. It exists as a focused module (separate from main.go) so
// the auth-leakage vocabulary, its precomputed rule set, and the
// identifier/field/json-tag walker live together.
//
// AUDIT CONTEXT: the daemon decoupling left core worker
// orchestration (internal/daemon, internal/executor, core/worker,
// core/executor) with ZERO plugin-specific auth coupling — no cloud-tenant-id
// leakage, no SDLC user-role enums, no plugin-specific session keys. Auth is
// isolated to the neutral core/auth contract and the PluginAuthClient routing
// adapter. This guard ensures that property cannot silently regress: a
// provider-specific session shape or SDLC role taxonomy reintroduced into a
// core-scanned production file is rejected at lint time.

import (
	"go/ast"
	"go/token"
	"sort"
	"strings"
)

// authLeakageTerms are the auth-and-worker boundary guards.
// Identity-provider-specific session vocabulary and SDLC user-role enums
// must not leak into core's neutral auth contract. The neutral auth surface
// (core/auth) carries only opaque token/tenant/membership primitives; the
// concrete provider (firebase, auth0, okta, cognito, workos, saml, ldap) and
// any role taxonomy belong to the auth plugin that owns the session shape.
//
// "tenant" is intentionally NOT here: it is a neutral, optional
// auth.Session field a plugin may populate (see core/auth/session.go).
//
// Unlike most forbidden semantic terms (checked only in strings/comments),
// these are also enforced against identifiers, struct field names, and JSON
// tags via checkAuthLeakageNames, closing the "type Auth0Session" /
// `json:"auth0_token"` leak vector. The firebase term is folded into
// forbiddenSemanticTerms (string/comment coverage) so its identifier/field
// coverage is upgraded too.
var authLeakageTerms = map[string]string{
	"firebase":        "identity-provider-specific auth vocabulary belongs to the auth plugin",
	"auth0":           "identity-provider-specific auth vocabulary belongs to the auth plugin",
	"okta":            "identity-provider-specific auth vocabulary belongs to the auth plugin",
	"cognito":         "identity-provider-specific auth vocabulary belongs to the auth plugin",
	"workos":          "identity-provider-specific auth vocabulary belongs to the auth plugin",
	"saml":            "identity-provider-specific auth vocabulary belongs to the auth plugin",
	"ldap":            "identity-provider-specific auth vocabulary belongs to the auth plugin",
	"sdlc_role":       "SDLC user-role enum belongs to the SDLC plugin, not the neutral core auth contract",
	"sdlc-role":       "SDLC user-role enum belongs to the SDLC plugin, not the neutral core auth contract",
	"role_developer":  "SDLC user-role enum belongs to the SDLC plugin, not the neutral core auth contract",
	"role_maintainer": "SDLC user-role enum belongs to the SDLC plugin, not the neutral core auth contract",
}

// authLeakageRule is a precomputed auth-leakage term: the original term, its
// reason, and its normalized segment split. Computed once at init so
// authLeakageTerm does no per-call sort/split allocation.
type authLeakageRule struct {
	term     string
	reason   string
	segments []string
}

// sortedAuthLeakageRules is the deterministically-ordered, pre-split rule set
// consumed by authLeakageTerm. Populated in init().
var sortedAuthLeakageRules []authLeakageRule

func init() {
	// Fold auth-leakage terms into the string/comment semantic guard so
	// they are caught everywhere the existing semantic checks run, in
	// addition to the identifier/field/json-tag coverage in
	// checkAuthLeakageNames. firebase already lives in forbiddenSemanticTerms.
	for term, reason := range authLeakageTerms {
		if _, exists := forbiddenSemanticTerms[term]; !exists {
			forbiddenSemanticTerms[term] = reason
		}
	}

	terms := make([]string, 0, len(authLeakageTerms))
	for term := range authLeakageTerms {
		terms = append(terms, term)
	}
	sort.Strings(terms)
	sortedAuthLeakageRules = make([]authLeakageRule, 0, len(terms))
	for _, term := range terms {
		sortedAuthLeakageRules = append(sortedAuthLeakageRules, authLeakageRule{
			term:     term,
			reason:   authLeakageTerms[term],
			segments: splitSemanticSegments(term),
		})
	}
}

// splitSemanticSegments splits text into lowercase alphanumeric segments,
// dropping word separators (underscore, hyphen, space, case boundaries via
// prior normalization).
func splitSemanticSegments(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		isLowerAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		return !isLowerAlnum
	})
}

// authLeakageTerm matches an auth-leakage term against an identifier or tag.
// It is token-aware: CamelCase ("Auth0Session") and snake/kebab/space forms
// ("auth0_token", "saml-token", "okta session") are normalized then split on
// word separators, and a violation fires when any segment equals a forbidden
// term. This catches the compound-token vectors (e.g. "auth0_token") that the
// underscore-as-word-char semantic matcher deliberately skips, without
// enumerating every <provider>_<suffix> permutation. Multi-word terms
// (e.g. "sdlc-role" → "sdlc_role" after normalization) are matched whole.
func authLeakageTerm(text string) (string, string, bool) {
	segments := splitSemanticSegments(normalizeSemanticIdentifierText(text))
	if len(segments) == 0 {
		return "", "", false
	}
	for _, rule := range sortedAuthLeakageRules {
		if len(rule.segments) == 1 {
			for _, seg := range segments {
				if seg == rule.segments[0] {
					return rule.term, rule.reason, true
				}
			}
			continue
		}
		if containsContiguousSegments(segments, rule.segments) {
			return rule.term, rule.reason, true
		}
	}
	return "", "", false
}

// containsContiguousSegments reports whether want appears as a contiguous
// run inside have.
func containsContiguousSegments(have, want []string) bool {
	if len(want) == 0 || len(want) > len(have) {
		return false
	}
	for i := 0; i+len(want) <= len(have); i++ {
		match := true
		for j := range want {
			if have[i+j] != want[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// checkAuthLeakageNames enforces the auth-and-worker boundary against top-level
// identifiers, struct field names, and JSON tag names — the leak vectors the
// string/comment semantic checks do not cover. Scope matches
// checkForbiddenIdentifiers/checkTopLevelLiterals: only file-scope type, const,
// var, and func declarations (plus the struct types they declare and their
// nested fields/tags) are inspected. Function-body locals are intentionally
// NOT flagged — a re-leak of a provider session shape happens at a declared
// type/field/tag, not an ephemeral local. Together with the init()-folded
// semantic-string coverage, this guards every realistic way a provider-specific
// session shape or SDLC role taxonomy could re-enter core.
func checkAuthLeakageNames(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	return checkDeclaredNames(fset, f, path, allowed, "forbidden-auth-leakage", authLeakageTerm)
}
