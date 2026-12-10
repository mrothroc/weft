package main

// provider_cloud.go is the provider/cloud boundary guard for the core-purity
// lint. The neutral host orchestrates provider/cloud backends through the
// daemon component protocol and the plugin seams; it must never OWN
// provider/cloud vocabulary. This module is the enforcement half of the
// OSS-readiness core-neutrality R2 work that moved the provider/cloud wire
// payloads (#858 executor wire contracts, #859 task-watch event_poll, #860
// enqueue workspace-upload/patch_policy) behind the plugin.
//
// It mirrors auth_leakage.go exactly: a vocabulary map, a precomputed
// token-aware rule set, a segment matcher, and a name-vector walker. The
// vocabulary is split across TWO coverage planes by collateral risk:
//
//  1. OWNERSHIP vectors (identifiers, struct field names, JSON tags) —
//     checkProviderCloudNames. A provider/cloud token here means core OWNS the
//     concept (e.g. type C2Client, a CloudWorker field, json:"bff_url",
//     json:"patch_policy"). This is the real leak surface and is enforced for
//     ALL the provider/cloud terms.
//
//  2. PROSE (string literals + comments) — only the two unambiguous GCP product
//     proper-nouns "gcs" and "cloud run", folded into forbiddenSemanticTerms in
//     init(). These should never appear as core-owned semantics even in prose.
//
// Deliberately NOT in the prose plane: c2, bff, cloud-worker. Core legitimately
// documents the provider boundary it routes to in ~40 comments ("core no longer
// holds a C2 client", "route through the BFF dashboard", "dispatch to local or
// cloud workers"); banning those in prose would force rewriting neutrality
// documentation, not catch a leak. Those terms are enforced only in the
// ownership vectors.
//
// Deliberately NOT a provider/cloud term at all: bare "tenant". It is a neutral,
// optional auth.Session primitive (see auth_leakage.go and core/auth/session.go).
// The provider-specific tenant compounds (TenantID, TenantMemberships,
// TenantResolver) are already enforced by forbiddenFieldNames.

import (
	"go/ast"
	"go/token"
	"sort"
)

// providerCloudOwnershipTerms are enforced against top-level identifiers,
// struct field names, and JSON tags via checkProviderCloudNames. Each term is
// normalized then split into word segments; a single-segment term matches any
// equal segment, a multi-segment term matches a contiguous segment run (so
// "cloud run" catches CloudRun / cloud_run / cloud-run, "patch policy" catches
// PatchPolicy / patch_policy, etc.).
var providerCloudOwnershipTerms = map[string]string{
	"c2":              "command-and-control backend vocabulary; the host routes to C2 through the daemon component protocol and must not own C2 identifiers/fields/tags",
	"bff":             "backend-for-frontend wire vocabulary belongs to the cloud plugin, not core",
	"gcs":             "Google Cloud Storage provider vocabulary belongs to the cloud plugin/adapter",
	"cloud run":       "GCP Cloud Run provider vocabulary belongs to the cloud-worker adapter, not core",
	"cloud worker":    "cloud-worker provider runtime vocabulary belongs to the cloud plugin; core owns a neutral worker loop",
	"patch policy":    "provider patch-upload policy vocabulary; the enqueue payload moved behind the plugin in #860",
	"delegated token": "delegated-token provider-auth vocabulary; the neutral host carries a task-scoped TaskToken",
}

// providerCloudProseTerms are the GCP product proper-nouns enforced in string
// literals and comments. They are folded into forbiddenSemanticTerms in init()
// so they ride the existing checkSemanticStrings/checkSemanticComments walkers.
var providerCloudProseTerms = map[string]string{
	"gcs":       "Google Cloud Storage provider vocabulary belongs to the cloud plugin; describe the neutral object-store seam in core",
	"cloud run": "GCP Cloud Run provider vocabulary belongs to the cloud-worker adapter; describe the neutral ephemeral-sandbox seam in core",
}

// providerCloudRule is a precomputed ownership term: the original term, its
// reason, and its normalized segment split.
type providerCloudRule struct {
	term     string
	reason   string
	segments []string
}

// sortedProviderCloudRules is the deterministically-ordered, pre-split rule set
// consumed by providerCloudTerm. Populated in init().
var sortedProviderCloudRules []providerCloudRule

func init() {
	// Fold the prose terms into the string/comment semantic guard.
	for term, reason := range providerCloudProseTerms {
		if _, exists := forbiddenSemanticTerms[term]; !exists {
			forbiddenSemanticTerms[term] = reason
		}
	}

	terms := make([]string, 0, len(providerCloudOwnershipTerms))
	for term := range providerCloudOwnershipTerms {
		terms = append(terms, term)
	}
	sort.Strings(terms)
	sortedProviderCloudRules = make([]providerCloudRule, 0, len(terms))
	for _, term := range terms {
		sortedProviderCloudRules = append(sortedProviderCloudRules, providerCloudRule{
			term:     term,
			reason:   providerCloudOwnershipTerms[term],
			segments: splitSemanticSegments(term),
		})
	}
}

// providerCloudTerm matches a provider/cloud ownership term against an
// identifier or JSON tag. It is token-aware in the same way as authLeakageTerm:
// CamelCase / snake / kebab / space forms are normalized then split on word
// separators, and a violation fires when a single-segment term equals any
// segment, or a multi-segment term appears as a contiguous segment run.
func providerCloudTerm(text string) (string, string, bool) {
	segments := splitSemanticSegments(normalizeSemanticIdentifierText(text))
	if len(segments) == 0 {
		return "", "", false
	}
	for _, rule := range sortedProviderCloudRules {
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

// checkProviderCloudNames enforces the provider/cloud ownership boundary against
// top-level identifiers, struct field names, and JSON tag names — the leak
// vectors that mean core OWNS the provider/cloud concept. It shares the
// declared-name walker with the auth-leakage guard (checkDeclaredNames);
// function-body locals are intentionally NOT flagged.
func checkProviderCloudNames(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	return checkDeclaredNames(fset, f, path, allowed, "forbidden-provider-cloud", providerCloudTerm)
}
