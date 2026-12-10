package main

// This file holds the forbidden-vocabulary tables consulted by the core-purity
// walker in main.go. They are SDLC/cloud/LLM-shaped concepts that earlier
// refactors removed from generic host packages; reintroducing them without an
// allowlist marker reverses that work. Split out of main.go to keep each file a
// focused module under the file-length cap.

// forbiddenFieldNames are SDLC-shaped struct field names that an earlier
// refactoring sequence removed from core. They must never reappear in a core
// struct without an explicit allowlist marker.
//
// Notes on what's NOT in this list and why:
//   - TaskID, Severity, Findings, Disposition, Score appear in core today as
//     legitimate generic primitives (gate analysis paper terminology, runtime
//     escalation events, generic task identifiers). Forbidding them would
//     produce false positives on clean main.
//   - Question, Options exist on core/executor.EscalationEvent because every
//     runtime escalation needs a human-facing prompt and option set; not
//     SDLC-specific.
var forbiddenFieldNames = map[string]string{
	"OutOfScopeConcerns": "SDLC review jargon; belongs in the SDLC plugin, not core",
	"InScopeSummary":     "SDLC review jargon; belongs in the SDLC plugin, not core",
	"ActionClass":        "HITL action class moved to plugin annotations",
	"RequestEscalation":  "HITL request flag moved to plugin annotations",
	"PromptTokens":       "LLM-cost shape extracted from core (Usage struct re-introduction)",
	"CompletionTokens":   "LLM-cost shape extracted from core (Usage struct re-introduction)",
	"CostUSD":            "LLM-cost shape extracted from core (Usage struct re-introduction)",
	// cloud BFF wire shape — cloud plugin owns it; must not be in core.
	"ProjectData":    "cloud BFF wire shape; cloud plugin owns its own request payload",
	"SubmittedFiles": "cloud code-review payload; cloud plugin owns its own request payload",
	"FileContent":    "cloud code-review payload; cloud plugin owns its own request payload",
	// cloud/tenant-specific fields removed from core in v10 config/auth cleanup.
	"TenantID":                 "cloud tenant identifier; removed from core auth.Session in v10; use JWT claims",
	"TenantMemberships":        "cloud tenant membership map; removed from core auth.Session in v10",
	"TenantResolver":           "cloud tenant-resolver interface; removed from core auth.Client in v10",
	"CloudBlockedModels":       "cloud-specific config removed from internal/config in v10; cloud plugin owns model-block policy",
	"DesignEnforcementEnabled": "cloud-specific config removed from internal/config in v10; cloud plugin owns enforcement policy",
}

// forbiddenTopLevelLiterals are HITL action-class label strings whose typed
// constant form was removed in an earlier refactor. They may still appear
// inside function bodies (the plugin emits these labels and core compares
// against them at switch sites), but they must not be redeclared as top-level
// constants.
var forbiddenTopLevelLiterals = map[string]string{
	"AUTO_FIX":       "HITL action-class typed constant removed from core; belongs to plugins",
	"HUMAN_DECISION": "HITL action-class typed constant removed from core; belongs to plugins",
	// cloud BFF wire JSON tag literals must not be redeclared as
	// top-level constants in core. They belong to the cloud plugin's own
	// request marshalling, not the core plugin protocol.
	"project_data":        "cloud BFF wire JSON tag literal; cloud plugin owns its own payload shape",
	"submitted_files":     "cloud BFF wire JSON tag literal; cloud plugin owns its own payload shape",
	"gate_hydration_mode": "cloud hydration-mode literal; deleted from core",
	// review-service/BFF SSE event-name literals belong to the
	// provider plugin. Core may route opaque events, but must not own the
	// provider's typed progress vocabulary.
	"review_progress":   "cloud review-service SSE event literal; provider plugin owns its progress vocabulary",
	"review_started":    "cloud review-service SSE event literal; provider plugin owns its progress vocabulary",
	"review_completed":  "cloud review-service SSE event literal; provider plugin owns its progress vocabulary",
	"stage_progress":    "cloud review-stage SSE event literal; provider plugin owns its progress vocabulary",
	"provider_progress": "cloud provider-streaming event literal; provider plugin owns its progress vocabulary",
}

var forbiddenJSONTags = map[string]string{
	"project_data":               "cloud BFF wire JSON tag; plugin-owned payloads must define it outside core",
	"submitted_files":            "cloud code-review payload tag; plugin-owned payloads must define it outside core",
	"file_content":               "cloud code-review payload tag; plugin-owned payloads must define it outside core",
	"gate_hydration_mode":        "cloud hydration-mode tag; deleted from core",
	"design.enforcement_enabled": "cloud design-enforcement config tag removed from core in v10",
	"cloud.blocked_models":       "cloud model-block config tag removed from core in v10",
	// SDLC task-field JSON tags. These keys name SDLC domain fields and
	// must not appear in core struct definitions. Wire protocol structs
	// that carry these keys for backward-compat (e.g. WorkflowGateInput)
	// must use purity-allow:sdlc-task-field-wire markers.
	"task_title":          "SDLC task-field JSON tag; belongs in the SDLC plugin or a purity-allow:sdlc-task-field-wire marker",
	"task_description":    "SDLC task-field JSON tag; belongs in the SDLC plugin or a purity-allow:sdlc-task-field-wire marker",
	"acceptance_criteria": "SDLC task-field JSON tag; belongs in the SDLC plugin or a purity-allow:sdlc-task-field-wire marker",
	// review-service/BFF progress, usage, and review-result projection
	// payloads are plugin-owned wire vocabulary. The bare primitives
	// (stage, finding, provider, review, output, summary, assessment,
	// checklist) remain neutral; only these compound tokens are forbidden
	// in core-scanned production files.
	"review_progress":         "cloud review-service progress tag; provider plugin owns its payload shape",
	"review_started":          "cloud review-service progress tag; provider plugin owns its payload shape",
	"review_completed":        "cloud review-service progress tag; provider plugin owns its payload shape",
	"stage_progress":          "cloud review-stage progress tag; provider plugin owns its payload shape",
	"stage_output":            "cloud review-stage output tag; provider plugin owns its payload shape",
	"provider_progress":       "cloud provider-streaming progress tag; provider plugin owns its payload shape",
	"provider_metrics":        "cloud provider-streaming metrics tag; provider plugin owns its payload shape",
	"corrected_finding":       "cloud collaboration-finding tag; provider plugin owns its payload shape",
	"original_finding":        "cloud collaboration-finding tag; provider plugin owns its payload shape",
	"finding_hash":            "cloud collaboration-finding tag; provider plugin owns its payload shape",
	"finding_category":        "cloud collaboration-finding tag; provider plugin owns its payload shape",
	"finding_severity":        "cloud collaboration-finding tag; provider plugin owns its payload shape",
	"finding_summary":         "cloud collaboration-finding tag; provider plugin owns its payload shape",
	"finding_type":            "cloud collaboration-finding tag; provider plugin owns its payload shape",
	"review_output":           "cloud review-result projection tag; provider plugin owns its payload shape",
	"review_summary":          "cloud review-result projection tag; provider plugin owns its payload shape",
	"review_checklist":        "cloud review-result projection tag; provider plugin owns its payload shape",
	"overall_assessment":      "cloud review-result assessment tag; provider plugin owns its payload shape",
	"plan_quality_assessment": "cloud review-result assessment tag; provider plugin owns its payload shape",
	"manual_review_required":  "cloud review-result decision flag; provider plugin owns its payload shape",
	"bypassed_tools":          "cloud review-result decision flag; provider plugin owns its payload shape",
	"why_not_a_finding":       "cloud collaboration-finding contradiction-check tag; provider plugin owns its payload shape",
}

var forbiddenSemanticTerms = map[string]string{
	"project_data":           "cloud BFF payload vocabulary belongs to the plugin that owns the wire contract",
	"submitted_files":        "cloud code-review payload vocabulary belongs to the plugin that owns the wire contract",
	"file_content":           "cloud code-review payload vocabulary belongs to the plugin that owns the wire contract",
	"gate_hydration_mode":    "cloud hydration-mode vocabulary was deleted from core",
	"cloudgateresponse":      "cloud response adapter vocabulary belongs to the cloud plugin",
	"firebase":               "identity-provider-specific auth vocabulary belongs to the auth plugin",
	"review-service":         "provider-specific review-service vocabulary belongs to the plugin implementation",
	"collaboration findings": "cloud collaboration-finding projection belongs to the cloud plugin storage adapter",
	"collaboration finding":  "cloud collaboration-finding projection belongs to the cloud plugin storage adapter",
	"collaboration-finding":  "cloud collaboration-finding projection belongs to the cloud plugin storage adapter",
	"collaboration_findings": "cloud collaboration-finding projection belongs to the cloud plugin storage adapter",
	"collaboration_finding":  "cloud collaboration-finding projection belongs to the cloud plugin storage adapter",
	// compound review-service/BFF progress, usage, and review-result
	// projection vocabulary. Do not add the neutral bare terms "stage",
	// "finding", "findings", "provider", "review", "summary",
	// "assessment", "output", or "checklist".
	"review_progress":         "cloud review-service progress vocabulary belongs to the provider plugin",
	"review_started":          "cloud review-service progress vocabulary belongs to the provider plugin",
	"review_completed":        "cloud review-service progress vocabulary belongs to the provider plugin",
	"stage_progress":          "cloud review-stage progress vocabulary belongs to the provider plugin",
	"stage_output":            "cloud review-stage output vocabulary belongs to the provider plugin",
	"provider_progress":       "cloud provider-streaming progress vocabulary belongs to the provider plugin",
	"provider_metrics":        "cloud provider-streaming metrics vocabulary belongs to the provider plugin",
	"corrected_finding":       "cloud collaboration-finding wire vocabulary belongs to the provider plugin",
	"original_finding":        "cloud collaboration-finding wire vocabulary belongs to the provider plugin",
	"finding_hash":            "cloud collaboration-finding wire vocabulary belongs to the provider plugin",
	"finding_category":        "cloud collaboration-finding wire vocabulary belongs to the provider plugin",
	"finding_severity":        "cloud collaboration-finding wire vocabulary belongs to the provider plugin",
	"finding_summary":         "cloud collaboration-finding wire vocabulary belongs to the provider plugin",
	"finding_type":            "cloud collaboration-finding wire vocabulary belongs to the provider plugin",
	"review_output":           "cloud review-result projection vocabulary belongs to the provider plugin",
	"review_summary":          "cloud review-result projection vocabulary belongs to the provider plugin",
	"review_checklist":        "cloud review-result projection vocabulary belongs to the provider plugin",
	"overall_assessment":      "cloud review-result assessment vocabulary belongs to the provider plugin",
	"plan_quality_assessment": "cloud review-result assessment vocabulary belongs to the provider plugin",
	"manual_review_required":  "cloud review-result decision vocabulary belongs to the provider plugin",
	"bypassed_tools":          "cloud review-result decision vocabulary belongs to the provider plugin",
	"why_not_a_finding":       "cloud collaboration-finding contradiction-check vocabulary belongs to the provider plugin",

	// Cloud provider infrastructure vocabulary must not appear in generic host
	// packages as semantic terms. Provider-specific resumption mechanisms
	// (message queues, document stores, job launchers) are owned by cloud
	// plugin implementations, not the host daemon protocol.
	"pub/sub":      "cloud provider vocabulary belongs to the cloud plugin; use neutral event/sink terminology in host packages",
	"firestore":    "cloud provider vocabulary belongs to the cloud plugin; use neutral storage terminology in host packages",
	"job launcher": "cloud provider vocabulary belongs to the cloud plugin; use neutral resumption terminology in host packages",
	"joblauncher":  "cloud provider vocabulary belongs to the cloud plugin; use neutral resumption terminology in host packages",
	// Cloud Run-specific environment variable. Core packages must not
	// reference provider-specific env vars; use IMAGE_DIGEST (neutral)
	// and let the cloud adapter supply the K_REVISION fallback.
	"K_REVISION": "GCP Cloud Run-specific env var; belongs in the cloud-worker adapter (internal/cli), not in core/internal packages",
}

// forbiddenDomainTopLevelLiterals are process- or SDLC-specific labels that
// must not become production symbols in generic host packages. Unlike
// forbiddenTopLevelLiterals, these are only checked in non-test files because
// tests use real workflow names in fixtures and parity assertions.
var forbiddenDomainTopLevelLiterals = map[string]string{
	"software-engineering":        "SDLC process name belongs to the SDLC plugin/contract, not generic host code",
	"approved_design_if_required": "SDLC design precondition belongs to the SDLC plugin",
	"release_in_progress":         "SDLC release precondition belongs to the SDLC plugin",
	"acceptance_check":            "SDLC gate name belongs to the SDLC plugin",
	"code_review":                 "SDLC gate name belongs to the SDLC plugin",
	"design_review":               "SDLC gate name belongs to the SDLC plugin",
	"verification":                "SDLC gate name belongs to the SDLC plugin",
	// SDLC task lifecycle status strings removed from generic scheduler/process
	// packages in R2.5. They belong exclusively in the weft-local plugin's
	// WorkStates/ClaimableStates mappings. A top-level constant of these values
	// in core would re-introduce the vocabulary coupling.
	"in_progress":              "SDLC lifecycle status; belongs to the SDLC plugin's state machine, not generic host code",
	"needs_design":             "SDLC lifecycle status; belongs to the SDLC plugin's state machine, not generic host code",
	"ready_for_implementation": "SDLC lifecycle status; belongs to the SDLC plugin's state machine, not generic host code",
}

// usageShapeFields is the set of fields whose presence on a struct named
// "Usage" indicates the LLM-cost shape that was extracted from core. A field
// of type *Usage in any other struct triggers a violation when its target
// has any of these fields.
var usageShapeFields = map[string]bool{
	"PromptTokens":     true,
	"CompletionTokens": true,
	"CostUSD":          true,
}

// forbiddenIdentifiers are top-level type, var, const, and func declaration
// names that must never appear in core/, internal/plugin/, or internal/process/.
// These names encode cloud-bridge or SDLC-domain symbols whose home is in the
// cloud plugin (or has been deleted entirely). New code that needs equivalent
// functionality belongs in plugin code, not core.
var forbiddenIdentifiers = map[string]string{
	// SDLC process ownership must live in plugins.
	"DefaultProcessName":             "generic process resolver must not default to the SDLC process",
	"RegisterSDLCPreconditions":      "SDLC preconditions belong to the SDLC plugin",
	"SoftwareEngineeringProcessYAML": "SDLC workflow bytes belong to the SDLC plugin/contract",
	"AcceptanceCheckGateRunner":      "SDLC acceptance gate runner belongs to the SDLC plugin",
	"NewAcceptanceCheckGateRunner":   "SDLC acceptance gate runner belongs to the SDLC plugin",
	"StochasticACVerifier":           "SDLC acceptance verifier belongs to the SDLC plugin",
	"NewStochasticACVerifier":        "SDLC acceptance verifier belongs to the SDLC plugin",
	"VerificationGateRunner":         "SDLC verification gate runner belongs to the SDLC plugin",
	"NewVerificationGateRunner":      "SDLC verification gate runner belongs to the SDLC plugin",
	"approvedDesignIfRequired":       "SDLC design precondition belongs to the SDLC plugin",
	"releaseInProgress":              "SDLC release precondition belongs to the SDLC plugin",
	// PreconditionStores held typed slots (StatusLogStore,
	// ReviewResultStore, ReleaseStore) for SDLC stores. The pluginruntime
	// now hands plugins an opaque `Provider any`; plugins construct their
	// own internal store bundles. Reintroducing this name resurrects the
	// SDLC vocabulary leak inside core/internal-process.
	"PreconditionStores": "PreconditionStores was removed from internal/process; plugins close over their own stores at registration time via pluginruntime.PreconditionConfig.Provider",

	// review-context helpers: canonical definitions live in internal/plugin/review_context.go
	// (guarded by purity-allow:canonical-definition markers). Re-declaring these
	// names anywhere else in core/internal/process is forbidden — the backcompat
	// shims in core/plugin/transport.go were deleted in R2 Phase 2.
	"WithReviewFocus":        "review-focus helper belongs to internal/plugin; do not re-declare in core (backcompat shim deleted in R2 P2)",
	"ReviewFocusFromContext": "review-focus helper belongs to internal/plugin; do not re-declare in core (backcompat shim deleted in R2 P2)",
	"ReviewRoute":            "review-route type belongs to internal/plugin; do not re-declare in core (backcompat shim deleted in R2 P2)",
	"WithReviewRoute":        "review-route helper belongs to internal/plugin; do not re-declare in core (backcompat shim deleted in R2 P2)",
	"ReviewRouteFromContext": "review-route helper belongs to internal/plugin; do not re-declare in core (backcompat shim deleted in R2 P2)",

	// SDLC scheduler identifiers removed in R2.5 (scheduler neutralization).
	// The generic scheduler now speaks neutral WorkCandidate/ScopeInfo/FrontierTracker
	// vocabulary. Re-adding these names drags SDLC coupling back into internal/daemon/scheduler.
	"ReleaseChecker":       "SDLC scheduler type removed in R2.5; use ScopeChecker for neutral scope eligibility",
	"NewReleaseChecker":    "SDLC scheduler type removed in R2.5; use ScopeChecker for neutral scope eligibility",
	"MarkReleaseDeployed":  "SDLC scheduler method removed in R2.5; release lifecycle belongs to the SDLC plugin",
	"IsReleaseComplete":    "SDLC scheduler method removed in R2.5; scope completeness belongs to the SDLC plugin",
	"ReleaseInfo":          "SDLC scheduler type removed in R2.5; use ScopeInfo for neutral scope metadata",
	"ReleaseDep":           "SDLC scheduler type removed in R2.5; use ScopeDep for neutral scope dependencies",
	"ListTasksForReleases": "SDLC scheduler method removed in R2.5; use ListWorkForScopes in the SDLC plugin",
	"SelectTasks":          "SDLC scheduler func removed in R2.5; renamed to SelectWork (neutral, scope-based)",
	"Reevaluator":          "SDLC scheduler type removed in R2.5; use FrontierTracker for neutral frontier management",
	"NewReevaluator":       "SDLC scheduler type removed in R2.5; use NewFrontierTracker for neutral frontier management",

	// SDLC cost types removed in R2.5 (daemon coupling extraction). The host
	// daemon now emits neutral CostGroupSummary envelopes. Re-adding these names
	// drags SDLC vocabulary back into internal/daemon/cost.
	"ReleaseCostSummary": "SDLC cost type removed in R2.5; use CostGroupSummary with group_kind='release'",
	"ProjectCostSummary": "SDLC cost type removed in R2.5; use CostGroupSummary with group_kind='project'",

	// Escalation type removed in R2.5 (daemon coupling extraction). The neutral
	// ResolutionEvent replaces it; the comment vocabulary no longer names provider
	// infrastructure (Pub/Sub, Job Launcher, Firestore).
	"ResolutionMessage": "SDLC/cloud provider coupling removed in R2.5; use ResolutionEvent (neutral)",

	// cloud BFF gate router internals (deleted or slated for cloud plugin)
	"HydrationMode":              "cloud hydration mode deleted; cloud plugin owns its own payload mode",
	"HydrationGateConfig":        "cloud hydration mode deleted; cloud plugin owns its own payload mode",
	"ServerHydration":            "cloud hydration mode deleted from core",
	"ClientHydration":            "cloud hydration mode deleted from core",
	"SelectHydrationMode":        "cloud hydration mode deleted from core",
	"DefaultHydrationGateConfig": "cloud hydration mode deleted from core",
	"codeReviewProjectData":      "cloud BFF code-review payload shape; cloud plugin owns its own request payload",
	"CodeReviewProjectData":      "cloud BFF code-review payload shape; cloud plugin owns its own request payload",
	"marshalArtifactForCloud":    "cloud BFF artifact translator; cloud plugin owns its own marshalling",
	"codeInputToCloudPayload":    "cloud BFF code input translator; cloud plugin owns its own marshalling",
}

type forbiddenImportRule struct {
	prefix        string
	kind          string
	allowCategory string
	message       string
}

// forbiddenImportRules catch dependency-direction leaks that field-name checks
// cannot see. They intentionally apply to production files only; tests often
// import plugin packages to assert parity fixtures.
var forbiddenImportRules = []forbiddenImportRule{
	{
		prefix:        "wefthq.dev/weft/internal/" + "gate",
		kind:          "forbidden-import",
		allowCategory: "deleted-internal-gate-import",
		message:       "deleted internal/gate package must not be resurrected; use core/gate",
	},
	{
		prefix:        "wefthq.dev/weft/plugins/",
		kind:          "forbidden-plugin-import",
		allowCategory: "plugin-import",
		message:       "generic host packages route through plugin ownership; they must not import plugin implementation packages",
	},
	{
		prefix:        "wefthq.dev/weft/sdlc-contract",
		kind:          "forbidden-sdlc-contract-import",
		allowCategory: "sdlc-contract-import",
		message:       "SDLC workflow contract belongs to SDLC plugins, not generic host packages",
	},
	{
		prefix:        "wefthq.dev/weft/internal/model",
		kind:          "forbidden-domain-import",
		allowCategory: "domain-import",
		message:       "SDLC/domain entity packages belong behind plugin-owned services or adapters",
	},
	{
		prefix:        "wefthq.dev/weft/plugins/weft-local/storage",
		kind:          "forbidden-domain-import",
		allowCategory: "domain-import",
		message:       "SDLC/domain storage packages belong behind plugin-owned storage adapters",
	},
	{
		prefix:        "wefthq.dev/weft/internal/service",
		kind:          "forbidden-domain-import",
		allowCategory: "domain-import",
		message:       "SDLC/domain services belong to plugins, not generic host packages",
	},
	{
		prefix:        "wefthq.dev/weft/internal/review",
		kind:          "forbidden-domain-import",
		allowCategory: "domain-import",
		message:       "SDLC review DTOs belong to SDLC plugins",
	},
}
