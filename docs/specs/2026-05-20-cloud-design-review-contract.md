# Cloud Design Review Pipeline Contract (v7.5 platform-fix)

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

**Status:** Active
**Owner:** Cloud Review Platform team
**Authoritative cloud implementation:** the installed cloud review plugin's review service
**Authoritative client implementation:** weft
`plugins/weft-local/tools/gate_runner.go`
+ `plugins/weft-local/tools/gate_runner_opacity_test.go`

## Why this contract exists

The v7.3 deploy ceremony surfaced a recurring opacity bug: the cloud
design-review pipeline returned `verdict=NEEDS_REVISION` with empty or
`null` findings on two separate sites within a single ceremony
(entity-contracts PR #244 and migration-design PR #248), and the
session was never persisted (`designs action=status session_id=...`
returned `unknown session`). Agents on the receiving side had no
actionable feedback and had to escalate to local Mode 1 — bypassing
the canonical sophisticated review and burning the v7.3 acceptance
budget. The recurrence pattern across two sites satisfies the
`feedback_architectural_over_bandaids` discipline: same bug class at
2+ sites means the fix is structural, not per-site.

This document is the cross-repo contract the v7.5 platform-fix
hardening pass installed. Both repos must change together
(`feedback_local_cloud_parity`).

## Outcome enum (cloud → client wire shape)

The cloud design-review handlers emit one of the following outcomes
via the SSE completion event payload (RSP/SSE stream path) and the
async-push `review-results` channel payload (async-push path):

| Outcome           | Cloud emits when                                                                                                                                      | Client routes to                                                                                                                                                                                                              |
| ----------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `APPROVED`        | Design satisfies Phase 1 criteria.                                                                                                                    | Agent proceeds to implementation.                                                                                                                                                                                             |
| `NEEDS_REVISION`  | Design fails Phase 2 with at least one structured finding (async-push path) or non-empty assessment text (SSE path).                                     | Agent reads findings/feedback, revises the design, resubmits.                                                                                                                                                                 |
| `ESCALATE`        | Pipeline emits a HUMAN_DECISION violation that requires an oracle answer.                                                                             | Agent surfaces the escalation question to the operator.                                                                                                                                                                       |
| `INTERNAL_ERROR`  | Pipeline malfunction. Specifically: async-push path emitted NEEDS_REVISION with `len(violations) == 0`, or SSE path emitted NEEDS_REVISION with empty assessment text. | Agent fails loudly. The accompanying `pipeline_error_code` field discriminates new-cloud INTERNAL_ERROR responses from legacy bugged responses (see "Rollout-window compatibility" below). |

`INTERNAL_ERROR` was added by this fix. Older outcomes are unchanged.

## The findings invariant

When the design-review handlers compute a verdict, they invoke a
finalizer (`enforceDesignReviewInvariants` for the async-push path,
`enforceDesignSSEInvariants` for the SSE path) that enforces:

> **Invariant: a `NEEDS_REVISION` verdict MUST carry actionable feedback
> (at least one structured finding, or non-empty assessment text).**

On invariant violation, the finalizer rewrites the outcome to
`INTERNAL_ERROR` and populates:

- `pipeline_error_code = "DESIGN_REVIEW_EMPTY_FINDINGS"` (the
  authoritative client discriminator)
- `feedback_text` / assessment text = a canonical malfunction message
  (`designInternalErrorFeedback` constant)
- A synthetic `PIPELINE_ERROR` meta-violation in the findings list so
  pre-v7.5 clients that only render findings still see something
  actionable

Why this rather than "downgrade to APPROVED" or "stay NEEDS_REVISION":
- Downgrading silently accepts a malformed review (the original v7.3
  bug class).
- Staying NEEDS_REVISION recreates the agent-stall pathology this fix
  exists to eliminate.
- `INTERNAL_ERROR` makes the malfunction visible to ops dashboards and
  lets clients route to local-Mode-1 fallback intentionally rather
  than as a silent escape hatch.

## Session persistence

Every completed design review writes one row into the shared cloud session
store (`review_sessions`) (provisioned cloud-side; the installed hosted provider plugin owns
the schema/partitioning/access-control rationale). The row carries:

| Column          | Source                                                                                |
| --------------- | ------------------------------------------------------------------------------------- |
| `session_id`    | UUID generated upstream of the verdict emission; surfaced to clients via the wire payload. |
| `kind`          | Literal `design`.                                                                     |
| `target_ref`    | Task ID (async-push path) or session_id (SSE agentic path; the agentic flow has no separate target). |
| `verdict`       | The finalized outcome (APPROVED / NEEDS_REVISION / ESCALATE / INTERNAL_ERROR).        |
| `findings_count` | `len(violations)` for async-push; 0 or 1 for SSE (the agentic flow returns text, not structured findings — the column carries "had actionable text" as a 0/1). |
| `created_at`    | Verdict-emission start time (async-push) or stream-start time (SSE).                     |
| `completed_at`  | Verdict-emission completion time.                                                     |
| `last_polled_at` | Always SQL NULL for design reviews; reserved for the code-review stale-snapshot sibling fix. |

The writer is fire-and-forget on a goroutine bounded by a 30s timeout:
a cloud-backend outage MUST NOT block the SSE/async-push completion emission.
Failures are logged at WARN via `slog` and never propagated to the
client.

`designs action=status session_id=<uuid>` now resolves the verdict
from the cloud session store instead of returning `unknown session`. This closes the
session-lookup half of the v7.3 opacity bug.

## Async-push wire payload (new fields)

The `DesignReviewResultMessage` published to the `review-results`
channel gains three v7.5 fields. All are `omitempty`-eligible so the
payload remains backwards-compatible with pre-v7.5 clients that
simply ignore unknown fields:

```jsonc
{
  // ... existing fields (review_id, status, task_id, tenant_id, outcome,
  // feedback_text, violations, timestamp, phase{1,2}_duration, ...) ...

  "session_id":          "<UUID>",                          // v7.5: cloud session store row key
  "findings_count":      0,                                 // v7.5: len(violations)
  "pipeline_error_code": "DESIGN_REVIEW_EMPTY_FINDINGS"     // v7.5: only on INTERNAL_ERROR
}
```

`pipeline_error_code` is also mirrored as a async-push message attribute
so subscriptions can filter (or alert on) INTERNAL_ERROR publishes
without parsing the body.

When `outcome == INTERNAL_ERROR`, the `status` field is also forced to
`"failed"` so the existing review-results channel alerting (which keys
on `status=failed`) fires on pipeline malfunctions without needing
new outcome-aware alert rules.

## SSE completion event (new fields)

The SSE completion event payload (RSP stream path,
`event: completed`) gains two v7.5 fields, conditionally added only
on INTERNAL_ERROR responses to keep the legacy `status` + `result`
shape byte-identical for healthy responses:

```jsonc
// Healthy SSE completion (unchanged):
{ "session_id": "<UUID>", "status": "APPROVED", "result": "..." }

// INTERNAL_ERROR SSE completion (v7.5):
{
  "session_id":          "<UUID>",
  "status":              "INTERNAL_ERROR",
  "result":              "...canonical malfunction message...",
  "pipeline_error_code": "DESIGN_REVIEW_EMPTY_FINDINGS",
  "disposition":         "INTERNAL_ERROR"
}
```

## Rollout-window compatibility (the client-side discriminator)

The cloud and the weft client deploy as a pair, but in practice there
is always a rollout window where one or the other is at an older
version. The new client must handle every combination cleanly:

| Cloud   | Client  | Client-observed response shape                                                                              | Client action                                                                                                          |
| ------- | ------- | ----------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------- |
| v7.5+   | v7.5+   | Outcome ∈ {APPROVED, NEEDS_REVISION + findings, ESCALATE, INTERNAL_ERROR + `pipeline_error_code` marker}.   | Normal processing for healthy outcomes; surface `ErrCloudReviewPipelineMalfunction` on INTERNAL_ERROR.                |
| Pre-v7.5 | v7.5+  | Outcome = NEEDS_REVISION + empty findings + NO `pipeline_error_code` marker — the v7.3 opacity bug shape.   | Surface `ErrCloudReviewPipelineBehindExpectedVersion` so the supervisor escalates to local Mode 1 immediately.        |
| v7.5+   | Pre-v7.5 | Wire payload carries unknown fields (`session_id`, `findings_count`, `pipeline_error_code`).               | Old client ignores unknown fields; outcome=INTERNAL_ERROR maps to NEEDS_REVISION via the old `parseOutcome` default arm (still surfaces, just less precisely). |

The discriminators are in `plugins/weft-local/tools/gate_runner.go`:

- `IsDesignReviewKind(gateName string) bool` — scopes the check to
  design-review aliases (code/plan-review have different empty-findings
  semantics and must not be intercepted).
- `IsCloudReviewPipelineMalfunctionResult(*ReviewResult) bool` —
  returns true when the new-cloud INTERNAL_ERROR marker is present.
  Surfaces `ErrCloudReviewPipelineMalfunction` (cloud has
  acknowledged its malfunction; retry once, then escalate).
- `IsLegacyEmptyNeedsRevisionResult(*ReviewResult) bool` — returns
  true when the response shape matches the pre-v7.5 pathology
  (NEEDS_REVISION + zero findings + EMPTY `EffectiveSummary()` + no
  marker). The `EffectiveSummary()` check is critical: the SSE-path
  agentic design flow returns NEEDS_REVISION with NO structured
  findings but ALWAYS carries actionable prose in `Summary` /
  `InScopeSummary`, and the discriminator must NOT mis-flag those
  healthy responses as legacy bugs. Surfaces
  `ErrCloudReviewPipelineBehindExpectedVersion` (cloud predates the
  fix; escalate immediately).

The two error sentinels are deliberately distinct so the supervisor's
routing table keys off sentinel identity — retry-then-escalate for
INTERNAL_ERROR vs escalate-immediately for legacy. The mutual-
exclusivity of the two discriminators is asserted by
`TestRunGate_MalfunctionMarkerReturnsDistinctSentinel`.

## Test surface

| Test                                                                  | What it pins                                                                       | File                                                                            |
| --------------------------------------------------------------------- | ---------------------------------------------------------------------------------- | ------------------------------------------------------------------------------- |
| `TestDesignReviewIntegration_KnownGoodApproved`                       | Healthy APPROVED + session persisted + invariant does NOT fire on empty findings.  | cloud review service (in the hosted provider plugin repo) |
| `TestDesignReviewIntegration_KnownFlawedNeedsRevision`                | Healthy NEEDS_REVISION with findings + session persisted + invariant does NOT fire. | same file                                                                       |
| `TestDesignReviewIntegration_EmptyFindingsBecomesInternalError`       | The opacity-bug regression: invariant rewrites NEEDS_REVISION → INTERNAL_ERROR.    | same file                                                                       |
| `TestExecuteDesignReview_NeedsRevisionWithoutFindingsBecomesInternalError` | Unit-level finalizer contract pin.                                                | same file                                                                       |
| `TestEnforceDesignReviewInvariants_HealthyResponsesUntouched`         | Finalizer is a no-op for APPROVED / ESCALATE / NEEDS_REVISION+findings.            | same file                                                                       |
| `TestEnforceDesignSSEInvariants`                                      | SSE-path finalizer contract (rewrites empty/whitespace, passes through otherwise). | same file                                                                       |
| `TestIsLegacyEmptyNeedsRevisionResult`                                | Client-side legacy-pathology discriminator covers every shape combination.         | `plugins/weft-local/tools/gate_runner_opacity_test.go`                     |
| `TestIsCloudReviewPipelineMalfunctionResult`                          | Client-side malfunction-marker discriminator.                                      | same file                                                                       |
| `TestIsDesignReviewKind`                                              | Gate-name scope for design-review aliases.                                         | same file                                                                       |
| `TestLegacyCloudHTTPFixture`                                          | AC-required httptest.Server fixture: discriminator fires on the raw wire shape.    | same file                                                                       |
| `TestRunGate_LegacyCloudReturnsSentinelError`                         | Routing contract: legacy shape → `ErrCloudReviewPipelineBehindExpectedVersion`.    | same file                                                                       |
| `TestRunGate_MalfunctionMarkerReturnsDistinctSentinel`                | Routing contract: marker-bearing shape → distinct sentinel.                        | same file                                                                       |
| Writer unit tests (NoopWriter, RecorderWriter, schema-parity, nil-safe, concurrent) | Cloud session-store writer contract.                                 | cloud review service (in the hosted provider plugin repo)     |

## Future evolution

When the outcome enum grows (e.g. a v7.6 `RATE_LIMITED` outcome for
back-pressure signaling), add the constant in `design_review.go`'s
`Design*` const block AND in the `result_handler.go` validator's
case-list. Both call sites are tagged with the v7.5 platform-fix
comment so a future maintainer sees the bidirectional dependency.

When the rollout-window compatibility window closes (every deployed
cloud is v7.5+), the client-side `IsLegacyEmptyNeedsRevisionResult`
path can be removed. The new-cloud INTERNAL_ERROR discriminator
(`IsCloudReviewPipelineMalfunctionResult`) is a steady-state contract
and stays.
