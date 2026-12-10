// registry.go — generalization of the single-shape lint guard into a
// registry of cross-binary wire contracts.
//
// Background: an earlier single-shape guard hard-coded one
// contract — CodeReviewProjectData — into top-level variables. That
// approach scales linearly with N contracts because each new shape
// requires extending the wire-key set with conflicting fingerprints
// (e.g. adding the Usage shape's "prompt_tokens" alongside
// CodeReviewProjectData's "file_path" would cause cross-shape false
// positives in the error message for an SSE Usage struct).
//
// The registry decomposes the guard into N independent (contract, scan-
// scope) pairs. Each pair carries:
//
//   - Name           — human label for diagnostics.
//   - CanonicalImport — the import path consumers MUST use instead of
//     hand-rolling. Surfaced verbatim in the violation message.
//   - FingerprintKeys — JSON tag set; 2+ overlapping tags in a local
//     struct (or 2+ overlapping keys in a map[string]any composite lit)
//     triggers a finding for THIS contract.
//   - NameSuffixes   — struct-name suffixes that signal wire-shape intent
//     even without overlapping tags (e.g. "ProjectData", "WirePayload").
//   - ScanDirs       — repo-relative subtrees this contract is scanned
//     against. A contract that only applies to internal/cli/ skips
//     plugins/weft-local/ to avoid noise.
//   - ExemptDirs     — subtrees explicitly skipped (typically the
//     canonical type's own package + any neighboring known-safe areas).
//
// Adding a new contract = appending one entry to wireContracts in this
// file. No changes to the scan loop, AST walkers, or diagnostic
// formatting. The Makefile selftest pattern (one offender per contract)
// extends 1:1 with each entry.
//
// SCOPE NOTE: this file ships TWO contracts:
//  1. CodeReviewProjectData — preserved verbatim from the original
//     hard-coded behavior so existing selftests keep passing.
//  2. ReviewUsage — the POC subject; covers the SSEUsagePayload
//     (cloud) ↔ pluginreview.Usage (weft) ↔ acceptance.Usage (weft)
//     triple-mirror identified in the initial wire-shape inventory.
//
// The eventual canonical type for ReviewUsage lives in
// plugins/weft-local/internal/review.Usage (already present, already
// stable). Migrating SSEUsagePayload to import that type via codegen
// or hand-mirror is a SEPARATE burndown task — this guard's only job
// is to PREVENT a third hand-roll from being introduced.
package main

// wireContract describes a single cross-binary wire shape that the lint
// guard enforces. See package doc for field semantics.
type wireContract struct {
	Name            string
	CanonicalImport string
	FingerprintKeys map[string]struct{}
	NameSuffixes    []string
	ScanDirs        []string
	ExemptDirs      []string
	ExtraGuidance   string
}

// wireContracts is the single source of truth for which cross-binary
// wire shapes are enforced. ORDER MATTERS for diagnostic output only —
// findings from earlier entries print first.
var wireContracts = []wireContract{
	// CodeReviewProjectData — preserved verbatim from the original
	// hard-coded behavior. DO NOT change keys/dirs without updating the
	// cross-repo mirror.
	{
		Name:            "CodeReviewProjectData",
		CanonicalImport: "wefthq.dev/weft/plugins/weft-local/reviewadapter/codereviewwire",
		FingerprintKeys: map[string]struct{}{
			"file_path":       {},
			"file_content":    {},
			"files":           {},
			"submitted_files": {},
			"base_ref":        {},
			"scope":           {},
			"encoding":        {},
			"diff":            {},
		},
		NameSuffixes: []string{
			"ProjectData",
			"ReviewPayload",
			"WirePayload",
		},
		ScanDirs: []string{
			"internal/cli",
			"internal/plugin",
			"plugins/weft-local/gates/code",
		},
		ExemptDirs: []string{
			"plugins/weft-local/reviewadapter/codereviewwire",
		},
		ExtraGuidance: "the canonical builder is plugins/weft-local/reviewadapter/codereviewwire.MarshalInline / MarshalSlim",
	},

	// ReviewUsage — SSE telemetry payload.
	//
	// Producer: the cloud review-service SSE handler — emits event:usage SSE frames.
	// Consumer: weft plugins/weft-local/internal/review/types.go::Usage —
	//   decodes the same frame into the local plugin's Usage type, then
	//   re-marshals into core/result.Result.Details (where the
	//   downstream acceptance.Usage alias in plugins/weft-local/internal/
	//   gates/acceptance/ reads it back).
	//
	// The cloud producer and local canonical DTO have overlapping JSON tags.
	// The cloud SSE producer does not import the consumer's
	// Go type — so go list -deps cannot catch a field-rename drift.
	// This is the textbook cross-binary drift class this guard is meant to catch.
	//
	// Fingerprint tags chosen as the shared public token fields of the two
	// payloads so a hit means "this is definitely the same payload" and
	// not "this is some other token-counting struct" (e.g. costs/
	// tracking.go::UsageRecord shares total_cost_usd but not
	// completion_tokens — so it would NOT trip the 2-tag threshold).
	{
		Name:            "ReviewUsage",
		CanonicalImport: "wefthq.dev/weft/plugins/weft-local/internal/review.Usage",
		FingerprintKeys: map[string]struct{}{
			"prompt_tokens":     {},
			"completion_tokens": {},
			"total_tokens":      {},
		},
		NameSuffixes: nil, // No reliable suffix — "Usage" is too generic.
		ScanDirs: []string{
			// weft-side scan: any hand-rolled re-decode site outside
			// the canonical owner package.
			"internal/cli",
			"internal/plugin",
			"plugins/weft-local/gates",
			"plugins/weft-local/runtimegates",
		},
		ExemptDirs: []string{
			// Canonical owner — the consumer-side Usage type itself.
			"plugins/weft-local/internal/review",
			// The downstream acceptance.Usage aliases the canonical owner.
			"plugins/weft-local/internal/gates/acceptance",
		},
		ExtraGuidance: "decode SSE event:usage frames into plugins/weft-local/internal/review.Usage; do not introduce a third mirror",
	},

	// NeutralViolation — the canonical neutral violation shape
	// ({"type","description","severity"}) carried by every gate/precondition
	// surface of the daemon stdio protocol and persisted in gate checkpoints.
	//
	// Canonical type: core/result.Violation (core/gate.Violation is an alias
	// for it since R3 B1). Before B1, SIX hand-rolled mirrors existed:
	// violationResponse + retryWireViolation + violationWire (plugin side,
	// plugins/weft-local/pluginserver) and retryWireViolation + violationWire
	// x2 (host side, internal/cli + internal/pluginruntime), each with a
	// per-type conversion loop. B1 deleted all six; this contract prevents a
	// seventh from being introduced on either side of the bridge.
	//
	// Fingerprint tags are the full canonical key set. The 2+ overlap
	// threshold was audited against every json-tagged struct in the scan
	// dirs: reviewEnvelopeFinding (internal/cli) carries only "severity",
	// the prompt_extract structs carry only "description" — no false
	// positives remain after the mirror deletion.
	{
		Name:            "NeutralViolation",
		CanonicalImport: "wefthq.dev/weft/core/result (Violation)",
		FingerprintKeys: map[string]struct{}{
			"type":        {},
			"description": {},
			"severity":    {},
		},
		NameSuffixes: []string{
			"WireViolation",
			"ViolationWire",
			"ViolationResponse",
		},
		ScanDirs: []string{
			// Host-side daemon protocol drivers (the "internal bridge"
			// packages): retry/transition/precondition backends.
			"internal/cli",
			"internal/pluginruntime",
			// Plugin-side daemon protocol handlers.
			"plugins/weft-local/pluginserver",
		},
		ExemptDirs:    nil, // canonical owner core/result is outside every scan dir.
		ExtraGuidance: "use core/result.Violation (or its alias core/gate.Violation) directly in wire param/result structs; do not hand-roll a violation mirror",
	},

	// ProtocolError — the canonical wire error envelope
	// ({"code","message","details"}) returned by the neutral stdio bridge.
	//
	// Canonical type: core/plugin/transport.ProtocolError. R3 B1 aliased
	// plugins/weft-local + embeddedstorage + core/plugin to it. This
	// contract prevents a new parallel struct declaration of the wire error
	// envelope on either side of the bridge.
	//
	// The one live mirror (internal/cli/pluginproxy oodaErrorEnvelope) was
	// canonicalized in this same change (R3 B5).
	{
		Name:            "ProtocolError",
		CanonicalImport: "wefthq.dev/weft/core/plugin/transport (ProtocolError)",
		FingerprintKeys: map[string]struct{}{
			"code":    {},
			"message": {},
			"details": {},
		},
		NameSuffixes: []string{
			"ProtocolError",
		},
		ScanDirs: []string{
			"internal/cli",
			"internal/plugin",
			"internal/pluginruntime",
			"core/plugin",
			"plugins/weft-local",
		},
		ExemptDirs: []string{
			"core/plugin/transport",
		},
		ExtraGuidance: "use core/plugin/transport.ProtocolError (or its aliases core/plugin.ProtocolError / weftlocal.ProtocolError) for the {code,message,details} wire error envelope; do not hand-roll a mirror",
	},
}
