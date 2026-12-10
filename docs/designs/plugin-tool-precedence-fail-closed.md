# Refuse plugin tool precedence inversions

## Decision and argument

PR #1097's announce-and-continue is a **PARTIAL** satisfaction of human decision
fd12fc07-01ab-4d99-ac1b-13b3ec786009: “Inability to evaluate is not a PASS.”
It exposes a rejected authoritative declaration but still returns success from a
provider the host knows is subordinate. An internally valid answer from that
provider is not valid evidence that the requested authoritative evaluation ran.
An ERROR log cannot change the success envelope consumed by automation.
Full satisfaction for a detected inversion requires refusing the tool call before
provider dispatch, with an error identifying the unavailable authority and repair.
Other tools must continue to work; a valid project-local override must still win.

We withdraw the executable route and retain a discoverable refusal tombstone.
Outright catalog removal makes unavailability indistinguishable from a typo and
loses the repair path. The tombstone explicitly advertises unavailability and
returns CLI failure or MCP IsError=true with tool, rejected plugin and rank,
fallback plugin and rank, schema path, reason, and repair/reload instructions.
Keeping the name does not represent a successful evaluation.

## Corrections established by inspection and experiments

The rationale in #1097 for deferring enforcement overstated the missing machinery:
the same-rank branch in pluginproxy.go (then lines 184–194) already detached
dynamic commands, preserved static host commands, and cleared dispatch routes.
The implementation extracts and reuses that withdrawal rather than duplicating it.
Existing early startup registration also precedes Cobra resolution; wholesale
startup reordering was unnecessary.

Withdrawal alone does not refuse execution. Both command closures substitute
the captured provider when live lookup returns an empty entry. Characterization
tests execute an already-resolved pointer after unregistering and prove a second
transport invocation. The supervisor independently removed both fallbacks: the
mutant compiled and both variants failed with
`PROVIDER_UNAVAILABLE: plugin command "" unavailable: no transport`.
Even that natural failure mode is unactionable: no tool, plugin, rank, or repair.
The withdrawal is not partial either: `unregisterToolLocked` clears BOTH route
maps (`toolByName` and `toolByAction`), and `lookupActionTool` consults
`toolByAction` before falling back to `toolByName`, so both lookup paths
genuinely return empty. A COMPLETE registry withdrawal is still not a refusal.

That is why this work was separated rather than folded into #1097: **a fix built
on "just omit it from the selection" would have looked correct, passed review,
and shipped a still-serving route.**

Explicit blocked state must therefore be checked before argument collection and
before captured-provider fallback, in both closures. That PLACEMENT is
load-bearing: moving the check below either one silently restores the old
behaviour, and nothing in the type system prevents it. Permanent tests also prove
empty selection and omission from nonempty selection retain callable routes;
the latter executes an unrelated transport to establish loop reachability.

## Selection and lifecycle

Final selection filters disabled providers, merges core tools, deduplicates by
rank, and only then compares rejected declarations against the final winner.
Only a strictly higher-ranked rejected component owner's declaration establishes
this inversion. Core-ranked winners are unaffected. MCP startup/refresh and CLI
ActiveBundleTools share that pipeline. The original diagnostic and provenance
fields remain available; enforced refusals say “refusing”, not “is serving”.

CLI startup rebuilds the selection on each invocation. MCP keeps its published
catalog until explicit reload, ownership change, or another existing refresh
trigger; it is not permanently frozen at boot and does not watch schema files.
A previously healthy snapshot remains callable after an on-disk break until a
refresh detects the inversion. This change is not continuous file validation.
Healthy explicit registration clears a CLI tombstone; omission does not. Reset
clears blocked state. Static host actions retain their handlers.

## Residual scope and validation

This is not a general plugin-health policy. It does not cover rejected manifests,
failed handshakes, missing transports, non-owner rejections, rejected names with
no surviving provider, or same-rank catalog conflicts. Same-rank withdrawal retains
its prior behavior; this change does not claim to fix its diagnostic UX. Existing
in-flight MCP calls holding an older tool snapshot are not retroactively revoked.
Raw candidate selection remains a pre-finalization API, not a refusal boundary.
Project-local precedence, discovery, and default logging level are unchanged.

Validation requires transport-counted callable controls, stale-pointer refusal,
static host execution, strict/equal/lower/absent rank cases, real CLI subprocesses,
and a long-lived MCP session across repair and reload. Provider fixtures use equal
counts and distinct identifying key sets; blocked replies must be error envelopes
matching neither success shape. Each mutation must compile independently, fail
its targeted assertion, and pass again after restoration from a saved file.

## Recorded validation

The real CLI and long-lived MCP subprocess regression passes. It counts fresh
stdio provider boots across CLI invocations, confirms both equal-zero response
shapes, refuses malformed overrides without fallback dispatch, and exercises
MCP repair and subsequent breakage before and after explicit reload. Static host
execution and unrelated transport calls are asserted in the proxy regressions.
The formerly announce-and-success app test now requires refusal on both consumers.

Six independent final mutants compiled and were killed; each saved source file
was copied back and its targeted test passed before the next mutation. The initial
rank-removal draft left an unused variable; that compiler rejection was not counted.
The measured version retained `_ = winner` to compile.

| Mutation | Targeted case | Observed assertion |
| --- | --- | --- |
| Remove rank comparison | lower rejection | `blocked=true want false` |
| Reverse comparison to `>=` | higher rejection | `blocked=false want true` |
| Change `<=` to `<` | equal rejection | `blocked=true want false` |
| Remove missing-winner arm | absent name, nonempty selection | `absent rejected name must not fabricate an inversion` |
| Bypass both CLI closure checks | already-resolved bare and action pointers | `expected precedence inversion refusal` |
| Bypass MCP tombstone construction | higher rejection | `expected precedence inversion refusal without transport`, `calls=2` |

No final mutant survived. Focused race checks passed. The requested `make check`
passed with the pinned Go 1.24.4 PATH, including artifact guards, parity, root
and nested-module tests, and integration tests. Separate builds of root, core,
and sdlc-contract passed. Supplemental `make lint` reported 261 findings across
108 unchanged files and none in task-changed files; that broader lint debt was
not modified. The current `make check` recipe does not invoke that target.

A subsequent JSON audit of root, serialized subprocess, integration-tagged, core,
and sdlc-contract suites also exited zero. It observed 35 existing test/subtest
skips: five schema-dependent positional-ID cases, one child-only worker helper,
and 29 e2e cases (legacy auth/review/knowledge coverage, removed file-flag UX, and
the live credential skeleton). No new precedence test skipped. The live credential
case lacked its external-service environment, so this evidence does not establish
live service behavior. The parity filter also selected no tests in one integration
pass; the separate integration-tagged audit executed 41 passing test events.
