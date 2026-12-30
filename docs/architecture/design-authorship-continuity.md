# Design authorship continuity — where the guarantee actually lives

Companion to [ADR 0001](../adr/0001-design-primer-authorship-continuity.md).
The ADR records the DECISION; this document records the resulting TOPOLOGY —
which component holds which half, what ships enabled, and what does not.

It exists because the two are easy to confuse, and the confusion is expensive:
the ADR's own decision 2 named an invocation point that turned out not to be on
the production claim path, and Amendment 1 Correction A had to withdraw it after
the binding was measured rather than reasoned about.

## The property

The agent that implements a design is the agent that authored it and carried it
through review. The failure prevented is an orchestrator writing the design
itself, getting it approved, then spawning a different implementation agent that
ignores it.

## Failed ad hoc drafts

The shared replacement rule for SDLC providers is to start a
new design under a fresh executing author. A provider may do this only
when it can tie the exact current draft to a confirmed failed and released
acquisition, establish that the design has never been approved, and prove
a fresh claim from `needs_design` under a different run. The new actor must
hold the current claim and lock. Neither elapsed time nor a missing guard
proves retirement.

Prepare must reserve the exact revision for one acquisition before launch.
Publish must check that reservation, authority and revision again, preserve
the old design and reviews by ID, and submit the new design to fresh review.
A release without publication relinquishes the reservation. An implementation
handoff waiver confers no permission to replace a design. A run stopped by an
executor timeout qualifies only when its completion was recorded as a failure
and the acquisition was then released; a timeout alone, or a failed run that
was never released, leaves the draft protected at prepare.

This is a provider requirement. Until the provider supports that transaction,
it must refuse a foreign draft at prepare. See the [local storage owner's
current behavior](stage-artifact-hooks.md#local-storage-owner).

## Where each half lives

| Half | Component | Ships |
|---|---|---|
| The DECISION (pure, over gathered evidence) | `sdlc-contract/authorship` — `Evaluate` + a case table with stable IDs | enabled; weft-local pins it by iterating `Cases`, and another SDLC plugin can do the same |
| weft-local's EVIDENCE | `plugins/weft-local/internal/taskpolicy/design_authorship.go` | enabled |
| the INVOCATION seam | `plugins/weft-local/sharedhandlers/tasks.ClaimAuthorshipPolicy`, invoked in `Handler.Claim` | enabled |
| the REFUSAL (enforcement) | `WithClaimAuthorshipEnforcement()` | wired, **default OFF**; turned on with `weft config set authorship.claim_enforcement true` — see below |
| the audited WAIVER | `authorship.Evidence.WaiverActor` / `WaiverReason` | weft-local writes the claim-time handoff to the status audit row |

## It is NOT a process-definition precondition — do not add one

`design_author_is_claimant` appears nowhere in `workflows/software-engineering.yaml`,
and its absence is deliberate. **The claim lane evaluates no process-definition
`preconditions:` bindings.** `TaskService.Claim` runs the shared claim handler,
whose transition check consults the state machine but never the definition's
`preconditions:`. Other lanes do run bindings: the status-update and ad hoc
state-edge evaluators in `plugins/weft-local/internal/runtimeinit/preconditions.go`
and the scheduler's `scheduler_evaluate_transition` in
`plugins/weft-local/pluginserver/bridge_daemon_dispatch.go`.

The discriminator that settles it is a test that cannot agree by accident:
`TestADR0001ClaimLaneDiscriminator`
(`plugins/weft-local/internal/runtimeinit/release_ordering_test.go`) binds the
real check `release_in_progress` on a claim edge for a task whose release is
still planned. The precondition registry refuses with that check's reason;
`SDLCPrerequisitePolicy` constructed without a release store — the shape that
does not implement `release_in_progress` — admits. (It used `train_phase_order`
until that check stopped ordering anything; see ADR 0001 Amendment 6.)

A YAML binding alone would therefore install the guarantee in a lane the spawned
implementation agent never traverses. The check is a hook on the SHARED task
handler instead, and weft-local's `TaskService.Claim` delegates to that handler
so every claim surface runs one claim pipeline.

## Enforcement DEFAULTS to observe, and is turned on per config tier

Enforcement defaults to observe mode: a claim-time mismatch is evaluated,
classified, reported in the claim response, and **admitted**.

The cutover is a **plugin-contributed config key**, `authorship.claim_enforcement`
(bool), declared in weft-local's manifest under `config_keys` and read by the plugin
from the `WEFT_PLUGIN_CONFIG` snapshot the host forwards:

```
weft config set authorship.claim_enforcement true    # then restart the daemon/CLI
```

It is deliberately **not a host config key** — `config.Keys()` is a fixed set
and rejects any other key at both `set` and `get`, which is what killed
`design.enforcement_enabled`. It is deliberately **not `design.*`** either: that
namespace carries a standing reservation keeping design enforcement under process
definitions, an unrelated decision this cutover must not disturb. And it is
deliberately **not a dedicated env var**: weft-local already reads
`WEFT_PLUGIN_CONFIG` for `review_roots` and `export.enabled`, so a second
mechanism for the same job is the option the operator explicitly rejected
(KB `009c7bba-412f-4ec1-bee7-ff5603b714c8`).

Any other SDLC plugin that adopts the shared decision must declare and read the
SAME key name. Two names would let an operator enable it in one plugin and believe
it enabled in both — the cross-plugin divergence ADR 0001 calls worthless,
reintroduced through configuration rather than code. weft-local carries a test
asserting its manifest and its reader agree.

The host attaches ONE marshalled `ConfigSnapshot` to EVERY discovered plugin
(`AttachPluginEnvironment`), so one key name means one resolved value reaching
every plugin: enforcement cannot be half-on. Each plugin declares the key in its
own manifest rather than relying on another's declaration, so none depends on
another being installed.

**The default lives in the plugin, not the host.** The host forwards a plugin key
only when an operator set it in some tier and omits it otherwise, so a
host-fabricated default can never be mistaken for an operator's choice.

### Observe mode is observable in the RESPONSE, not only in a log

An admitted-but-noteworthy outcome is returned on the claim itself:

```json
"authorship": {"outcome": "MISMATCH", "reason": "task ...: the approved design was
  authored by agent-A but agent-B is claiming the implementation work. ..."}
```

`MATCH` and `NOT_APPLICABLE` are also returned in `authorship.outcome`, with the
evaluator's reason. Their common-path INFO logs remain silent.

This matters because the log line alone was not usable. The plugin emits it at
INFO on its own stderr and the host re-emits captured plugin stderr at DEBUG, so
it required `WEFT_LOG_LEVEL=debug`; `-v` was not enough. **An operator who did not
know to raise the level saw nothing at all** and would reasonably conclude the
check was not wired. Observe mode that nobody can observe cannot inform the
cutover it exists to de-risk.

Observe mode relaxes only a successfully-evaluated VERDICT. It never relaxes the
evidence-availability guarantee: a nil or erroring design store still refuses, in
both modes.

## The three outcomes that ALLOW, and why that is not a hole

`NOT_APPLICABLE`, `MATCH`, `WAIVED` and `UNDETERMINED` all permit; only
`MISMATCH` refuses. `UNDETERMINED` — an approved design that records no author —
is the one that looks like a hole, and it is defensible only because that
population is **closed and shrinking**:

- the design create/store boundary REFUSES when no author can be resolved, so no
  new author-less design can be minted;
- export/import preserves the author, a round-trip that previously destroyed it.

**Those two guards are the argument, not supporting detail.** If either breaks,
the fail-open stops being a bounded migration amnesty and becomes a standing
bypass reachable by simply not claiming the task first. They are pinned end to
end by `test/e2e/runtime/design_authorship_continuity_e2e_test.go`.

## What is live today, and what is not

Live, and guarded through the real stdio surface:

- **Authorship is recorded.** `Design.Author` is populated from explicit
  `agent_id`, else the task's claimant read BEFORE the store triggers the
  transition that clears it. It is immutable: `UpdateDesign` omits the column.
- **Claim continuity.** The author's claim survives `needs_design ->
  design_ready -> ready_for_implementation`; the system no longer drops it
  partway through `designs store`.
- **The closure guards** above.
- **The audited waiver.** weft-local's `tasks claim` surface
  accepts `design_cleared_by` and `design_cleared_reason` together, carries
  them with the one claim action, and records a WAIVED handoff in the status
  audit row. Another SDLC plugin that adopts the shared decision accepts the same
  two argument names and passes them as `WaiverActor` / `WaiverReason`.

Wired, but OFF unless an operator opts in:

- **The refusal.** `WithClaimAuthorshipEnforcement()` is reached
  behind `authorship.claim_enforcement`, so turning it on is an operator action
  rather than a source edit and a rebuild. It is **off by default**, and the
  default is the common case: a deployment that has not set the key evaluates
  the mismatch, reports `authorship.outcome=MISMATCH` on the claim response, and
  **ADMITS** the claim. Only a deployment that has set the key true **REFUSES**
  it. See "Enforcement DEFAULTS to observe, and is turned on per config tier"
  above for the mechanism, and ADR 0001 Amendment 3 for the history — including
  the period when there was genuinely no switch, which this bullet used to
  describe and no longer does.

## Verifying a change to any of this

The staged tree on disk is **not** what the host loads. `weft` embeds the
bundled plugin and materializes it to `~/.weft/cache/bundled-plugins-v2/...` at
boot, so rebuilding only `internal/plugin/bundled/staged/.../weft-local`
changes nothing the host will run. Rebuild the HOST too (`make build`), then
confirm the materialized cache hash matches the staged binary before trusting
any end-to-end result — hashing the staged tree alone will silently verify the
previous build.
