# ADR 0001 — The design primer is enforced by authorship continuity, not by timestamp ordering

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

- **Status:** Accepted
- **Date:** 2026-08-14
- **Deciders:** operator (michael), with analysis by the coordinating agent
- **Supersedes:** the "v9.1 enforcement / retroactive primers are rejected" claims removed in weft `6bdbc555`
- **Builds on:** `8783c3de` (#1063), which moved design enforcement to the implementation edge and introduced process-definition lookup
- **Related:** internal hosted provider tasks; KB `fd12fc07-01ab-4d99-ac1b-13b3ec786009`

## Context

### The failure this exists to prevent

The design document is a **context primer**. Its value is not the artifact; it
is the understanding the authoring agent builds while writing it and defending
it through review. That understanding is what makes the implementation correct.

The observed failure, stated by the operator:

> The orchestrator would just do the design itself, get it approved, then spawn
> an implementation agent who would ignore it and just implement however it
> decided.

The property that must hold is **authorship continuity**: the agent that
implements is the agent that authored the design and carried it through review.

### The documented invariant checked the wrong property

The shared docs described a *timestamp* invariant — a primer must be attached
BEFORE the work session started; gates reject any primer attached after. That is
orthogonal to the failure above. An orchestrator that writes a design at 10:00,
approves it at 10:05, and spawns a different implementer at 10:10 satisfies
"primer before session start" perfectly and still produces exactly the defect.

Implementing the documented invariant faithfully would not have helped. This is
the deciding fact of this ADR.

### What already exists — the pattern is sound and is NOT being replaced

weft-local already has the right architecture, established by #1063:

- The process definition declares preconditions **declaratively**:
  ```yaml
  preconditions:
    - transition: {from: ready_for_implementation, to: claimed}
      check: release_in_progress
    - transition: {from: claimed, to: in_progress}
      check: approved_design_if_required
  ```
- Named checks are registered against a registry
  (`plugins/weft-local/internal/runtimeinit/preconditions.go`), so policy lives
  in data and mechanism lives in code.
- `approvedDesignIfRequired` **fails closed** when its status-log store is
  unavailable — a deliberate fix for a prior security-adjacent fail-open.
- #1063 also stopped hardcoding status checks and made the policy consult the
  process definition, which is why `needs_design` is claimable with
  `executor_action: design`.

**Nothing here needs redesigning.** The gap is narrower than it first appears.

### The precise gap

1. `approved_design_if_required` verifies an approved design **EXISTS**. It does
   not verify **WHO WROTE IT**. It is an existence check standing in for an
   authorship check.
2. The `{from: ready_for_implementation, to: claimed}` transition is guarded by
   `release_in_progress` and `train_phase_order` — and by **no design check at
   all**. That is the exact seam a fresh agent walks through to claim
   implementation work for a design it never wrote.
3. `Design.Metadata.Author` exists in the domain model and is persisted, but is
   only ever **read** (list projections). No write path populates it and the
   designs store action accepts no author parameter. It is a hollow field, so
   the authorship half of the join does not exist yet.
4. The dormant machinery (`CompletionBypass`, `AllowRetroactivePrimer`,
   `primer_ordering`, the session-provenance timestamp policy) was built for the
   timestamp invariant and is inert: `weft tasks begin-work --primer` does not
   exist, required primer kinds derive from the task's *current* status so the
   retroactive branch is unreachable, and the policy is not wired into the live
   `tasks complete` path.

## Decision

**1. Prefer claim continuity — the subtractive fix.**
Design and implementation are ONE work session. Where the lifecycle releases the
claim between them, the author's claim should persist across the transition
instead. With no handoff there is nothing to police, and no new check runs on
the common path.

**2. Add `design_author_is_claimant` as a named precondition, using the existing
registry.** Bind it to `{from: ready_for_implementation, to: claimed}` — the
unguarded seam. This is a YAML binding plus one registered predicate in the
established pattern; it introduces no new mechanism. It is the fallback for the
legitimate case where the original agent is gone (crashed, timed out,
reassigned).

**3. Populate `Design.Metadata.Author` from the storing agent's identity.**
Without this the predicate in (2) cannot be written. The field must stop being a
stub.

**4. A real handoff is an AUDITED WAIVER, never a silent re-claim.**
When a different agent must take over, it is an explicit recorded transition
carrying actor and reason, reusing the shape already established by
`design_cleared_by` / `design_cleared_reason` rather than inventing a second
waiver vocabulary.

**5. REPLACE the dormant timestamp machinery — do not keep it, do not merely
delete it.** Retire `AllowRetroactivePrimer` / `primer_ordering` / the
session-provenance timestamp policy and put the authorship predicate in their
place. Keeping them preserves a contract for a property we do not want; deleting
without replacement drops the assurance entirely.

## Separation of concerns

| Context | Owns | Must not own |
|---|---|---|
| **designs** | authorship and approval (`Author`, `ApprovalStatus`) | anything about claims |
| **tasks** | claim/assignment (`AssignedTo`) | anything about design content |
| **process definition** | the POLICY — which transitions carry which named check | enforcement code |
| **precondition registry** | the MECHANISM joining the two facts at a transition | either fact itself |

The predicate reads each context through its existing public surface, introduces
no new cross-context coupling, and stores nothing of its own.

## This policy is CROSS-PLUGIN and non-negotiable

**The process belongs to both the local and the cloud SDLC plugin.** Authorship
continuity is the entire point of the design stage, so it is not a
weft-local feature that cloud may or may not adopt. A release burned down under
the hosted provider plugin must get the same guarantee as one burned down locally, or the
guarantee is worthless — an orchestrator would simply do the delegation under
whichever plugin does not enforce it.

**The differing review mechanisms are NOT a reason for differing enforcement.**
weft-local has a mechanistic/deterministic design review; the hosted provider plugin adds
an agentic one. That difference is real and is irrelevant here: the authorship
predicate asks *who wrote the approved design*, not *how it was reviewed*. Both
mechanisms produce the same two facts the predicate consumes — an approved
design, and an author. Any implementation that lets the review mechanism leak
into the authorship check has coupled the wrong things.

So the policy is declared once in the process definition, implemented once as a
named check per plugin, and pinned by a **conformance suite in `sdlc-contract`
that BOTH plugins must pass**. That suite is what forces agreement; without it
the two implementations drift, which is exactly what happened already —
weft-local gates admission from process state via the precondition registry
while the hosted provider enforces a needs-design origin in durable status history
(`sharedtasks_design_gate.go`), and nothing made them agree.

### Cloud has a prerequisite, and it is a prerequisite — not an exemption

`approvedDesignIfRequired` reads status-log transitions, and the hosted provider has no
read surface for task status history (an internal task). Cloud
therefore cannot implement the predicate *yet*.

That is sequencing, **not** a licence to ship local-only enforcement and call
the work done. An internal task is a hard prerequisite of this ADR's
completion. Until both plugins pass the conformance suite, the authorship
guarantee does not exist in any deployment an operator might actually be using,
and the documentation must not claim it does — that is the precise failure mode
weft `6bdbc555` had to correct.

## Consequences

**Enabled.** The primer discipline becomes structurally true rather than
documented-and-hoped-for. An orchestrator cannot design-then-delegate without
producing an audited waiver.

**Cost.** Populating `Author` is a schema-touching change across storage
backends. Claim continuity changes lifecycle shape and will surface any workflow
that silently relied on re-claiming.

**Hard prerequisite.** An internal task (no read surface for task status
history) gates cloud implementation and gates auditability everywhere: without a
per-transition actor the predicate is *enforceable but not auditable* — you can
refuse a mismatched claim but cannot reconstruct who claimed what, when. This
ADR is not complete while either plugin lacks the guarantee.

**Migration.** Measured: all 8 completed tasks in the reference project carry
zero session primer attachments. Enforcement applies from a cutover point
forward and must not retroactively invalidate completed work — a literal
retroactive implementation flags 100% of history and would block an
already-deployed release.

## Alternatives rejected

- **Implement the documented timestamp invariant.** It does not prevent the
  failure. This is the point of the ADR.
- **Keep the machinery dormant as a capability contract.** A contract for the
  wrong property; dormant code rots untested while implying an assurance nobody
  provides.
- **Delete outright.** Discards the assurance instead of correcting it.
- **A bespoke gate outside the precondition registry.** Rejected on DRY and on
  precedent: #1063 exists precisely because a hardcoded status check that did
  not consult the process definition broke the executor path. Do not reintroduce
  that shape.

---

# Amendment 1 — the cutover, the three states, and three corrections

- **Status:** Accepted
- **Date:** 2026-08-17
- **Amends:** the "Migration" consequence above, and decisions 2, 3 and 5.
- **Ruling:** operator decision, KB 63277cd9-8cfa-47f9-827e-1f437792a7a9.

This amendment records a decision the original ADR left open — how the
authorship predicate must treat a design for which no author was ever recorded —
and corrects THREE premises of the original text that turned out not to hold
when they were measured rather than reasoned about.

## The cutover is not a timestamp

The original framing assumed the boundary would be a moment in time — the deploy
instant after which claim transitions were recorded. That instant turns out to be
both unnecessary and unknowable:

- **Unknowable.** The change that began recording cloud claim transitions has no
  build of its own; it reached production folded into a later one. The
  conservative boundary is the finish of the last successful build carrying it,
  and even that is soft because two of that build's four triggers failed.
- **Unnecessary.** The predicate never reads a claim row. The claimant comes from
  the live request; the author comes from the design. So the boundary is a
  property of the row itself: **does this design record an author?**

That is a durable, readable boundary rather than a number pasted into code, it
needs no backfill, and it is uniform across both plugins — cloud's author field
was equally unpopulated.

## Three states, and why UNDETERMINED is ALLOWED

The predicate distinguishes MATCH, MISMATCH and **UNDETERMINED** (an approved
design exists but records no author). An absent author is *not* evidence of a
violation, and treating it as one is the trap this amendment exists to close.

UNDETERMINED is **allowed**, with a distinct operator-facing message. The
governing principle — *inability to evaluate is not a PASS* — pushes the other
way, and it does not settle this case:

- That principle governs evidence that **should exist and could not be read**: a
  store that is down, a query that failed. Retrying can succeed, so refusing is
  right. **This remains fail-closed**, enforced at the caller: a nil or erroring
  design store refuses, and is never folded into UNDETERMINED.
- An unrecorded author is evidence that was **never capturable**. No source
  exists to reconstruct it from. Refusing protects nothing; it permanently blocks
  work that can never produce the evidence, and it would have blocked
  already-deployed releases.

The decision rests on a property that had to be *made* true, not assumed: the
UNDETERMINED population is **closed and shrinking**. The design-store boundary
now refuses to create a design whose author cannot be resolved, and every
author-carrying path preserves the author across export/import — a round-trip
previously destroyed it silently.

**The guard IS the argument, not a supporting detail.** Without a check that the
population stays closed, fail-open is a bypass with a nice explanation; with one,
it is a bounded amnesty. So a static guard enumerates every production design
creation site and fails on a new one, or on one that drops the author.

**This follows existing precedent rather than deciding fresh.** The hosted provider
plugin's design gate already chose documented fail-open for exactly this
population — see the `!hasOrigin` branch in `sharedtasks_design_gate.go`,
whose comment records it as a "documented fail-open for pre-existing in-flight
work" covering "legacy tasks claimed before this gate started writing the origin
marker". Departing from it would have made the two gates disagree about the same
question; matching it keeps them one policy.

**No backfill, deliberately.** No synthetic claim row, no author inferred from an
unpersisted field, no date-stamped fabricated transition. A fabricated audit row
is worse than an absent one.

**weft-local is not affected the same way** and the difference is not papered
over: local has recorded these transitions all along. Its UNDETERMINED population
is limited to designs created before authorship capture shipped, and the
behaviour is identical in both plugins because the decision lives in one shared
contract both must pass.

## Corrections to the original ADR

Each correction states WHAT THE ADR SAID, that it was refuted, and by what
evidence. The wrong text is preserved rather than deleted: a reader who meets
the old reasoning quoted elsewhere needs to be able to recognise it as
withdrawn. Ruling recorded as KB 63277cd9-8cfa-47f9-827e-1f437792a7a9.

### Correction A — decision 2's invocation point, and its cost estimate

**The ADR said:** bind `design_author_is_claimant` at
`{from: ready_for_implementation, to: claimed}` in the process definition, and
that this "is a YAML binding plus one registered predicate in the established
pattern; it introduces no new mechanism."

**Both halves are withdrawn as measured-false.** The precondition registry is
not on the production claim path. `buildServices` wires only
`WithPrerequisitePolicy` — no orchestrator, no process resolver — so
`TaskService.checkTransition` never reaches `Orchestrator.RequestTransition`,
the only caller of `PreconditionRegistry.Lookup`. A YAML binding alone would
therefore install the guarantee in a lane that `weft tasks claim` — the command
a spawned implementation agent actually runs — never traverses.

**Evidence.** One fixture, two lanes, opposite answers. `train_phase_order` is
bound in the YAML at that exact transition and is NOT implemented by
`SDLCPrerequisitePolicy`, so the two lanes cannot agree by accident:

```
LANE B (precondition registry) train_phase_order -> release ... cannot proceed:
    prior phase release ... is not yet deployed: invalid
LANE A (tasks action=claim)    -> err=<nil>
task after claim: status=claimed claimed_by="agent-B-never-designed-this"
```

**The corrected decision:** the authorship check is a hook on the SHARED task
handler (`sharedhandlers/tasks.ClaimAuthorshipPolicy`), mirroring the existing
completion-provenance seam, with weft-local's claim routed through that handler
so both plugins run one pipeline. The real cost was the collapse of
`TaskService.Claim` onto it — authorised deliberately, and measured at zero test
changes because the adapter seam already existed and the signature is preserved.

### Correction B — decision 5's "dormant" characterisation

**The ADR said** the machinery was "dormant" and "inert", and listed
`CompletionBypass`, `AllowRetroactivePrimer`, `primer_ordering` and the
session-provenance timestamp policy together as such.

**Half of that is wrong.** The task-completion half is genuinely dormant. The
RELEASE-DEPLOY half is LIVE: `AllowRetroactivePrimer` runs end to end from an
operator CLI flag (`--allow-retroactive-primer`) through to a CRITICAL
`primer_provenance` violation in the deploy gate. The checker is installed on
every plugin boot, so its `Required` flag is always true in production, and any
release holding a `needs_design` task trips the violation today.

Worse, that violation's text instructs the operator to "attach a
`primer_ordering` waiver to the session" — AN OPERATION WITH NO REACHABLE API.
There is no production writer for `AttachWorkSessionPrimerRef` or
`AttachWorkSessionWaiver` at all. The gate tells operators to do something
impossible; that it is currently masked by a different critical check firing
first is luck, not design.

**The disposition is unchanged** — decision 5 was wrong about the facts, not
about what should happen. The flag and the deploy-gate subcheck are retired
TOGETHER, because the flag is the only way past the impossible violation and
removing either alone leaves operators strictly worse off. `CompletionProvenancePolicy`
is RESHAPED rather than deleted: it sits at a public path, the hosted provider vendors it,
and its design gate implements it — deleting the interface would delete the seam
that gate plugs into.

### Correction C — claim B's stated mechanism

**The ADR said** the retroactive branch is unreachable because "required primer
kinds derive from the task's *current* status".

**The conclusion is right and the reason is wrong.** `deriveRequiredPrimerKinds`
is explicitly DUAL-source — current status UNION already-attached primer kinds —
and deliberately so. The branch is unreachable for a different reason: nothing
in production ever attaches a `PrimerRef`, so `earliestPrimerOfKind` always
reports not-found and the timestamp comparison is never evaluated.

This matters beyond pedantry. The ADR's stated reason would make the branch
reachable again the moment somebody added an attach path, while the real reason
tells you exactly which change would revive it. A latent trap in the ADR's own
reasoning is worth naming.

---

# Amendment 2 — what shipped is INERT: the predicate is correct and unreachable

- **Status:** Superseded by Amendment 3 for production reachability; decisions and reasoning retained.
- **Date:** 2026-08-18
- **Amends:** the ADR's status as a description of production reality. It changes
  no decision and reverses no reasoning.
- **Source:** measured during the deploy ceremony of an internal hosted provider release, by driving a real `weft tasks claim` through the shipped
  CLI rather than by reading the code.

## The measurement

On the **shipped default binary of either plugin**, the failure this ADR exists
to prevent still succeeds. Agent A authors a design and has it approved; agent B
claims the implementation; **B is admitted, exit 0.**

`WithClaimAuthorshipEnforcement()` has **zero non-test callers** in either
plugin. `cmd/weft-local/main.go` passes only `WithProjectRoot`,
`WithReviewRoots`, `WithExportEnabled`, and reads only `WEFT_DB`,
`WEFT_PROJECT_ROOT` and `WEFT_PLUGIN_CONFIG(export.enabled, review_roots)`; the
hosted provider plugin's `tools.WithClaimAuthorshipEnforcement()` is symmetric. So the
refusal is not "off by default" — **there is no switch.** Turning it on is a
source edit and a rebuild, not an operator action.

Everything else this ADR specifies is real and verified: the predicate is
implemented in both plugins, all 12 `sdlc-contract/authorship` conformance cases
execute and pass in each, and per-ID verdicts dumped from both plugins over
different substrates were diffed **identical, 12/12**. The guarantee is
*correct*. It is simply not *reachable*.

## Why this belongs in the ADR rather than only in a backlog task

Because **this ADR already rejected exactly this outcome**, in its own
Alternatives-rejected section:

> **Keep the machinery dormant as a capability contract.** A contract for the
> wrong property; dormant code rots untested while implying an assurance nobody
> provides.

That is a precise description of the shipped state. An ADR marked `Status:
Accepted`, asserting that the guarantee is cross-plugin and non-negotiable, read
by someone who does not know it is inert, is itself *an assurance nobody
provides* — the same defect class the release that produced this amendment spent
itself removing. Recording the gap only in a task would leave the durable
specification overstating reality while the correction lived in a backlog.

## What is NOT being decided here

This amendment does **not** choose the cutover mechanism, and does not weaken
anything. Two questions stay open and are tracked, both HIGH, both in an internal hosted provider
release:

- **An internal task** — build the cutover surface in BOTH plugins as one
  ship-together change. It cannot be a config key (`config.Keys()` is a
  hard-coded six and rejects a seventh at both `set` and `get`), so the live
  candidates are a plugin-config value forwarded through `WEFT_PLUGIN_CONFIG` —
  the road `review_roots` and `export.enabled` already take — or an
  unconditional cutover with no toggle at all.
- **An internal task** — the audited waiver is specified here in decision 4,
  implemented in the contract, and passes four conformance cases, but **has no
  production caller in either plugin**: weft-local hard-codes an empty
  `AuthorshipWaiver{}` and cloud's is never set on the live claim path. **This
  task gates the one above.** Enabling enforcement before it closes would make
  the legitimate handoff this ADR explicitly anticipates — "the original agent is
  gone (crashed, timed out, reassigned)" — *unrecoverable*, with the refusal
  message naming a remedy that has no invocable surface. That is the same shape
  as the retroactive-primer defect `6bdbc555` removed from this very ADR: a
  critical violation citing an API that does not exist.

## Consequence

Until an internal task lands, **authorship continuity is a specification and
a passing conformance suite, not an enforced property of any running system.**
Anyone reasoning about orchestration safety should treat the design-then-delegate
failure as *currently possible*. Anyone tempted to enable enforcement with a
one-line wiring change should read an internal task first.

The ADR's own words apply to its own implementation, and are left standing rather
than softened: dormant code rots untested while implying an assurance nobody
provides.

---

# Amendment 3 — the operator switch exists; the default remains observe

- **Status:** Accepted
- **Date:** 2026-09-25
- **Amends:** Amendment 2's present-tense reachability assertions; its historical
  text is preserved under Amendment 1's correction convention.
- **Basis:** cutover commit `490e4718` (weft OSS #1073, an internal task); operator decision KB
  `009c7bba-412f-4ec1-bee7-ff5603b714c8` selected plugin configuration forwarded
  through `WEFT_PLUGIN_CONFIG` in BOTH plugins as one ship-together change.

## The correction and its limit

Amendment 2's assertions that `WithClaimAuthorshipEnforcement()` had "zero
non-test callers" and that "there is no switch" described the state measured
on 2026-08-18. **They are withdrawn as descriptions of current production
wiring**, along with their implication that enabling refusal requires a source
edit and rebuild. Commit `490e4718` supplied an operator-reachable cutover:

```sh
weft config set authorship.claim_enforcement true
```

The plugin reads the resolved setting at startup; restart an already-running
daemon to pick it up. This is a plugin-contributed key, not a new host-owned
configuration key or a dedicated environment variable.

**Both plugins still default to observe.** An otherwise admissible claim with
an evaluated, unwaived authorship mismatch is **ADMITTED**, and its response
reports `authorship.outcome=MISMATCH` with the reason. Only an operator who sets
`authorship.claim_enforcement` to true gets **REFUSAL of that mismatch**.
The existence of the switch is not evidence that a deployment has enabled it.
Observe mode relaxes the evaluated verdict only: a missing or erroring design
reader still fails closed in either mode.

## Measured local/cloud parity

Source measured on 2026-09-25 at weft OSS `046c78b0` and the read-only
the hosted provider checkout `c93a4bd6`; coordinates below identify the symbols at those
revisions, not an assertion about which binaries an operator has deployed:

- **Local entry point:** `cmd/weft-local/main.go:236`, `pluginOptions`, takes
  `enforceClaimAuthorship`; lines 247–248 conditionally append
  `weftlocal.WithClaimAuthorshipEnforcement()`. `ClaimAuthorshipEnforcementKey`
  at line 266 is `"authorship.claim_enforcement"`. The
  `resolveClaimAuthorshipEnforcement` / `resolveClaimAuthorshipEnforcementFrom`
  path at lines 275–287 reads `WEFT_PLUGIN_CONFIG` and returns false when the
  snapshot is absent or unparseable, or the key is unset. The manifest declares
  the same key at `plugins/weft-local/plugin.yaml:26`.
- **Local service wiring:** `plugins/weft-local/bootstrap.go:39`,
  `buildServices`, accepts that boolean; lines 50–51 conditionally append
  `service.WithClaimAuthorshipEnforcement()`.
- **Cloud entry point:** the hosted provider plugin's task tool gates
  `WithClaimAuthorshipEnforcement()` on `authorshipconfig.Enabled()` and passes
  the resulting options to `buildCloudSharedTasksHandler`.
  `internal/authorshipconfig/authorshipconfig.go:61`, `ConfigKey`, names the
  same `"authorship.claim_enforcement"`; `Enabled` / `EnabledFrom` read
  `WEFT_PLUGIN_CONFIG` and likewise default to false when absent, unparseable,
  or unset. The hosted provider plugin's manifest declares that key.

**Switch parity holds:** both plugins expose the same operator setting and
default to observe. There is no local-only switch gap to file as a defect.
The current topology belongs in
[design-authorship-continuity.md](../architecture/design-authorship-continuity.md),
rather than another copy here; the waiver qualification below corrects one
remaining stale statement in that companion.

## Why the stale ADR changed agent behaviour

During an internal task, a coordinating agent relied on Amendment 2
and wrote "Shipped defaults do not enforce the contract, so no refusal will
catch a violation" into `sdlc-contract/docs/agent-supervision.md`. Codex refuted
the premise, the wiring was re-measured at source, and the sentence was corrected
before merge — but only because someone checked. The default-mode observation
does not justify a promise that no configured deployment will refuse.

Amendment 1's correction convention addresses the same failure class: wrong
text must remain recognisable as withdrawn because operators relied on it.
Agent-onboarding Step 3 tells every agent that a decision record covering their
question ANSWERS it. A stale present-tense assertion in an `Accepted` ADR is
therefore load-bearing on agent behaviour, not a cosmetic documentation defect.

The direction of drift was inverted. The shipped skill
`plugins/weft-sdlc/skills/agent-dispatch-burndown.md:148–149` already says:
"Where `authorship.claim_enforcement` is set true, the same claim is REFUSED".
In the investigation that raised this correction, the ADR was the last artifact
still asserting the retired reachability fact IN THOSE WORDS — the opposite of
this release's usual case where the skill is stale and the document is right.
The skill's opt-in wording was rechecked at the OSS revision above.

## The sweep that found this finds COPIES, not PARAPHRASES

The sweep backing this correction grepped each retired assertion BY NAME —
`zero non-test callers` and `there is no switch` — separately, rather than
measuring one and generalising to the other. That is the right method and it is
the one the task demanded. **It is also narrower than it sounds, and the gap is
not hypothetical: it missed a live instance of the very claim it was sweeping
for.**

`docs/architecture/design-authorship-continuity.md` listed **"The refusal"**
under a heading reading **"Not live:"**. That is this amendment's retired fact,
restated — and it contains neither phrase that was grepped for, so a by-name
sweep could not see it. It was found by reading the companion document, not by
searching it. Worse, the same file already carried the CORRECT statement twenty
lines earlier ("wired, **default OFF**; turned on with `weft config set
authorship.claim_enforcement true`"), so the document contradicted itself and
the sweep reported clean across both halves.

The general shape, which the next agent correcting a stale record should expect:
**a by-name sweep finds verbatim copies, and a paraphrase is precisely what
survives a retraction** — because the copy gets updated by search-and-replace
while the restatement, written in someone else's words, does not. A sweep
reported as complete on that instrument is a check whose scope is narrower than
its name, which is the defect class this release exists to remove. The sentence
above had to be weakened to "in those words" for exactly this reason: as
originally written it generalised a by-name result into a claim about all
artifacts, and was false when measured.

## What remains standing, and the two tasks' current disposition

This correction withdraws the obsolete reachability assertions, not Amendment
2's policy or reasoning. Its default-admission observation, historical 12/12
conformance measurement, cross-plugin requirement, insistence on an invocable
audited handoff, and warning against assurances nobody provides remain standing.
The design-then-delegate failure remains possible in default observe mode.
The two tasks named there remain the historical references, with updated state:

- **An internal task — cutover: LANDED**, including OSS `490e4718` and the
  paired cloud switch measured above. The task is recorded as completed.
- **An internal task — audited waiver: recorded as completed**, with OSS
  `a9aa9f20` (#1072) and paired cloud `06f91cf` (#1365) named in its resolution.
  In OSS, `handlers_core.go:508–509` under `plugins/weft-local/` passes
  `design_cleared_by` / `design_cleared_reason` with the claim;
  `internal/service/task_claim_shared.go:70` constructs a populated
  `taskpolicy.AuthorshipWaiver`. The shared handler records a consumed WAIVED
  handoff's actor and reason in the status audit row.
  The companion's "What is live today" section correctly described that local
  path, but ALSO said the cloud half was not live. That was stale against the
  measured cloud source and has been corrected in the same change as this
  amendment: the hosted provider plugin's shared-task dispatch,
  `dispatchSharedClaim`, reads both fields at lines 118–120 and passes
  `shared.WithClaimWaiver(waiver)` at line 123;
  `sharedtasks_claim_authorship.go`, `cloudClaimAuthorshipPolicy.evaluate`,
  consumes them as `WaiverActor` / `WaiverReason` at lines 87–88. This records
  production source wiring and task disposition, not a fresh deployed-cloud
  execution or audit read-back. It does not withdraw the requirement that a
  legitimate handoff be invocable and audited wherever enforcement is enabled.

# Amendment 4 — the executor claims: a coordinator pre-claim does not fail the check, it removes its subject

- **Status:** Accepted
- **Date:** 2026-09-25
- **Resolves:** the invocation question Amendments 1–2 left open — *who* runs the
  pre-dispatch claim. Decision 1 and Decision 2 say what must be true of the
  claimant; neither said who invokes the claim, and two shipped skills answered
  it the opposite way from `agent-supervision.md`.
- **Basis:** an internal task. Measured on weft OSS `88f8bdc2`.
- **Amends:** nothing in Decisions 1–5 is withdrawn. This amendment withdraws a
  *rationale* that circulated outside the ADR (see "The rationale that was
  wrong"), and narrows `agent-dispatch-burndown.md`'s unconditional claim-first
  instruction for the dispatch case only.

## The decision

**The head that will author the design claims the task, as its first action.**
For work a coordinator dispatches to a subagent or external executor, that head
is the executor — not the coordinator. The claim is invoked at whichever
transition enters `claimed` for that task (`todo`, `needs_design` or
`ready_for_implementation` → `claimed`); the transition is not what matters here,
the *identity of the invoker* is.

A coordinator that implements a task itself claims it itself. The rule is not
"coordinators never claim"; it is "**the claimant is the head that does the
work**", which is Decision 1's claim continuity stated from the dispatch side.

## Why: the failure mode is SILENT ABSENCE, not refusal

This is the substance of the amendment, and it is the opposite of what the
prevailing rationale assumed.

`authorship.Evaluate` short-circuits on its first branch
(`sdlc-contract/authorship/authorship.go:180-186`):

```go
if !ev.ApprovedDesignExists {
    return Result{Outcome: OutcomeNotApplicable, Allow: true,
        Reason: "no approved design governs task " + ev.TaskID + "; design authorship does not apply to this claim"}
}
```

A coordinator pre-claim happens **before any design exists**, so
`ApprovedDesignExists` is false and the claim is admitted on `NOT_APPLICABLE`.
Nothing is compared, and nothing is reported as wrong.

`EvaluateDesignAuthorship` has **exactly one production caller** —
`plugins/weft-local/internal/service/task_claim_shared.go:65`, the claim path.
Task completion runs a *different* hook (`CompletionProvenancePolicy`,
`plugins/weft-local/sharedhandlers/tasks/provenance.go:41`), which is not an
authorship check.

⇒ If the coordinator pre-claims, the executor designs, and no one re-claims, the
authorship check **never runs again for that task**. The guarantee is not
violated and not waived — it is never evaluated. Claim-first does not trip the
guard; it removes the guard's subject.

**This is a guard whose scope is narrower than its name.** The predicate is
called `design_author_is_claimant`, and it cannot see the case where the claim
*preceded* the design. Naming it after the property it checks invited the
assumption that it checks that property in all orderings. It checks it at one
transition, against evidence that must already exist.

It also explains an absence that looked like discipline: across a fourteen-task
release dispatched under this policy, `OutcomeWaived` was never once produced.
Not because no handoff occurred — two executors became unavailable mid-task —
but because **nobody re-claimed, so no claim-time check ever demanded a waiver.**
An unused audited-waiver path is evidence about claim invocation, not about
handoff honesty.

## The rationale that was wrong, preserved so it can be recognised

**What circulated** (in dispatch briefs for the release that produced this
amendment, and in an internal task's own description): that the
executor must claim *because a coordinator pre-claim would make claimant ≠
design author and the predicate would report `MISMATCH`.*

**Withdrawn as measured-false.** A pre-claim returns `NOT_APPLICABLE`, not
`MISMATCH`, for the reason above. The conclusion survives; the reason does not.
The distinction matters because a reader who checks the withdrawn reason finds it
false and may discard the decision with it — and because "the guard will catch
it" and "the guard will not run" call for opposite remedies.

## What this does NOT establish

⛔ **This amendment does not make authorship continuity enforced.** Claim-time
authorship enforcement remains **opt-in, default observe**:
`authorship.claim_enforcement` (`plugins/weft-local/plugin.yaml:25-28`) defaults
false, and `task_claim_shared.go:76-78` forces `allow = true` when it is off, so
a `MISMATCH` is classified and reported in the claim response and **admitted**.
Amendment 3's limit stands: there is a switch, and the default is observe.

The classification has **five** outcomes, not two — `NOT_APPLICABLE`, `MATCH`,
`WAIVED`, `UNDETERMINED`, `MISMATCH` (`sdlc-contract/authorship/authorship.go:56-81`)
— and `WAIVED` and `UNDETERMINED` both allow, for different reasons. Reducing
the result to a boolean loses the distinction the record depends on.

Having the executor claim gives the predicate a subject. It does not make the
predicate refuse, and it does not add a check at completion.

⛔ The two-transition reconciliation — a coordinator tracking claim at
`todo → claimed` plus an authorship-guarded claim at
`ready_for_implementation → claimed` — remains refuted by Correction A and must
not be re-proposed: the precondition registry is not on the production claim
path, so a YAML binding installs the guarantee in a lane `weft tasks claim` never
traverses. Correction A **relocated** the check to the shared task handler; it
did not withdraw the principle, and Decision 1 remains the governing one with
Decision 2 as the fallback for a legitimately absent author.

## For a coordinator that has already pre-claimed

`agent-dispatch-burndown.md` instructed unconditional claim-first, so standing
pre-claims exist and coordinators will have followed that instruction in good
faith. The remedy is not to strip the claim:

- If **no approved design exists yet**, hand the task to the executor and have it
  claim; the standing claim is replaced by the executor's own and the design that
  follows is authored by the claimant of record.
- If **an approved design already exists** under another author, the handoff is
  Decision 4's **audited waiver** — `design_cleared_by` / `design_cleared_reason`
  carried with the claim, producing `OutcomeWaived` — never a silent re-claim.


# Amendment 5 — audited handoff and design approval remain separate gates

**Status:** Accepted — operator-ratified clarification of Decision 4.

An audited `design_cleared_by` / `design_cleared_reason` pair authorises a
handoff, not a missing design. Keep both the lifecycle clear guard and the
independent `approved_design_if_required` precondition. The legacy audited
`needs_design -> todo` clear remains a valid transition; it does not make a
later approval check pass. A consumed claim-time authorship waiver likewise
does not constitute design approval.

When a required approved design review is absent, the precondition refuses.
If history records an audited clear or consumed handoff, the refusal names
that action and explains its limited scope. The ordinary remedy is design
review. If review is unavailable, the sanctioned exceptional remedy is an
**audited operator override approval**, with explicit approver and provenance
recorded separately from a review. A clear cannot grant that approval. This
clarification does not implement the separate override mechanism or make an
unaudited manual design-status update equivalent to a review result.

An approved design review still satisfies the approval precondition. Legacy
unrecorded authorship remains `UNDETERMINED` and admitted by the authorship
check; it is neither a handoff waiver nor an exemption from required approval.
Evidence-read failures remain refusals.

The stock workflow binds this precondition at `claimed -> in_progress`.
The production task update service and the plugin's explicit workflow-state
entry service both use the guarded Transition for that edge. `LogProgress` is
status-neutral: the design stage can retain its author claim and report progress
before approval exists. The worker synchronously reports the state it enters;
the plugin owns its lifecycle mapping and enforces approval before implementation
execution. Claim retains its separate authorship check, and an audited clear
remains a handoff rather than approval. Repeated state observations do not
re-evaluate a completed transition. The scheduler transition endpoint remains
check-only; its registration alone does not prove ordinary dispatch invokes it.
No new precondition binding or override approval is introduced.

# Amendment 6 — the claim-lane discriminator survives as a test

**Status:** Factual update (2026-12-07). The decisions above are unchanged.

Correction A's evidence used `train_phase_order` as its discriminator: a check
bound on a claim edge that the claim lane does not evaluate. That check no
longer orders anything and its evaluation logic is deleted. Release ordering
comes only from explicit release dependencies, which order deploys; `train:` and
`phase:` labels group and number releases and block nothing. The name is removed
outright: no deprecated shim is registered (operator rule KB 4681499c), so a
workflow that still binds it is refused with `precondition "train_phase_order"
is not registered` on every path that evaluates definition bindings.

Because the claim lane now also enforces `release_in_progress` through its
store-backed `SDLCPrerequisitePolicy`, the discriminator is a test that compares
the two real lanes directly: `TestADR0001ClaimLaneDiscriminator`
(`plugins/weft-local/internal/runtimeinit/release_ordering_test.go`). A project
workflow binds the production check `release_in_progress` on `{todo -> claimed}`
for a task whose release is still planned. The precondition registry refuses
with that check's reason; `SDLCPrerequisitePolicy` constructed without a release
store — the policy shape that does not implement `release_in_progress` — admits.
It was watched failing when `releaseInProgress` was mutated to always admit,
which makes the registry lane agree and the test red.

One statement in Correction A was too broad. `Orchestrator.RequestTransition`
is not the only caller of `PreconditionRegistry.Lookup`: the status-update and ad
hoc state-edge evaluators (`plugins/weft-local/internal/runtimeinit/preconditions.go`)
and the scheduler's `scheduler_evaluate_transition`
(`plugins/weft-local/pluginserver/bridge_daemon_dispatch.go`) also look up and
run bindings. What holds, and what the test pins, is narrower: the CLAIM lane
evaluates no definition `preconditions:` bindings, and a `release_in_progress`
binding alone does not add a claim-time guarantee the policy does not already
provide.