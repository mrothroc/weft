# ADR 0030 — Authorize unattended reconciliation with a revocable grant

Status: Proposed

This proposal amends the explicit opt-in rule of accepted
[ADR 0029](0029-owner-declared-reconciliation-actions.md).
[ADR 0028](0028-report-only-reconciliation.md) still governs ordinary inquiries.

## Why a watch needs two kinds of evidence

On 2026-12-31 storage recorded the dependency-refusal fix as complete about
an hour before PR #286 merged into the default branch. A status trigger
could have dispatched its dependent without the fix. Even after the merge,
the dispatch clone could still have been one commit behind.

Today a coordinator has to notice the merge, refresh the source and invoke
`--apply` again. Delegate that repeated decision for a bounded interval.
Require proof both that the operator still authorizes submission and that
the exact base the engine will use contains the prerequisite.

## 1. Delegate one operation on one release

Add an interactive `weft reconcile grant issue` command at the enrolled
source. Require the local project and store owner, authenticated through
weft-local's effective UID rule, with current workspace, read and dispatch
access. Refuse worker and task credentials and managed lease worktrees.
Keep issuance outside runner and MCP tools. Require a reason and positive
confirmation of the resolved scope and maximum cost on the operator's
terminal. The account is the local trust boundary.

weft-local records an opaque ID, generation, issuer, issue time, absolute
UTC expiry and explicit limits in its own store. Bind the grant to the
installation, store, workspace, project, enrolled source, Git common
directory, private mirror, authoritative upstream and full default ref.
Allow only an in-progress release targeting `deployed` and only agent
dispatch of its stored members through `adhoc`. Freeze membership, work
instructions, dependency edges, workflow and executor and plugin policy.
Claims, status and completion evidence remain live. Scope changes require
new consent. Allow one active or paused grant per project and store.

Only a dedicated watch running as the issuer can use that record. The ID
locates it. The owner must authorize each use against its current generation.
Starting a daemon, configuring a provider, possessing credentials, saving a
report or having used `--apply` never creates or renews a grant. Even while
watching, plain `weft reconcile` and a zero action request remain read-only.
One-shot `--apply` keeps its existing authority and behavior.

Start at generation one. Expire at the earlier of the requested deadline
and 24 hours from issue. Reject a requested duration outside that range.
Stop on unavailable or regressing owner time. Expiry, revocation or leaving
the authorized release state permanently ends delegation. Never renew on
restart, import a grant with project data or replace one over unresolved work.

## 2. Poll and pin the dispatch base

Run `weft reconcile watch --grant G` in the foreground under supervision.
Check immediately and 60 seconds after each completed pass. Coalesce ticks.
Record one open pass per grant under the owner writer. Allow 60 seconds for
preparation. Recover an abandoned pass before starting another. A merge
with no further storage event is sufficient to cause progress on the next
poll. A delay alone proves nothing about integration.

Keep `weft scheduler start` independent. Its `daemon:scheduler-frontier`
capability enables a producer with its own selection, acquisition and
transfer authority. Starting it would allow submissions outside this
grant and its report. Its completion callback also misses later Git-only
changes. Reuse daemon binding, shutdown and dispatch infrastructure.
Neither a frontier lease nor scheduler support authorizes a watch.

Follow the [quiet-mirror rule](../../internal/mcp/docs/executor-adapters.md).

1. Require one clean, dedicated enrolled clone whose only remote is
   `origin` at a private local mirror. Bind that mirror to one source.
   Nobody else pushes to it. Validate effective destinations and source
   identity before refresh. Refuse dirty or diverged trees, alternate
   remotes, substituted or shallow history and uncertain ownership.
2. Take exclusive use keyed by physical mirror identity from refresh
   through settlement and proven drain. All ad hoc paths using this
   source, including manual and taskless submissions, take shared use
   through drain. Carry the watch's exclusive lock through its own call.
   Persist occupied state across crashes. Check outstanding admissions,
   leases and holds under the lock. Losing a process lock does not prove
   drain. Never refresh during a run.
3. Check live authority before updating the source. Fetch the authoritative
   default ref into the mirror using read-only upstream access. Fetch from
   it and fast-forward the clone. Require the advertised default tip,
   mirror, tracking ref and clean source HEAD to agree on commit B. Require
   the release's single resolved root to be that source. Revalidate frozen
   policy before using refreshed inputs. Observe there. Check the upstream
   tip again before authorizing submission and discard a moving snapshot.
4. For each candidate, weft-local walks the dependency closure. Check
   current completed transitions against signed completion receipts and
   matching host terminal deliveries, binding task, project, repository,
   run, attempt, base and head H. Reuse the evidence join in
   `taskReviewRun`. Reject cycles, foreign scope and ambiguous history.
   Require a nonempty delivery and prove H is an ancestor of B with Git
   replacement objects disabled. Report `waiting_for_merge` for negative
   ancestry and `integration_unproven` for missing proof. A Git error
   stops admission. Never substitute an older completion.
5. Freeze B and the proof digest in dispatch inputs, admission evidence
   and the signed reserve condition. Set `ManagedWorktreeConfig.StartCommit`
   to B. Refuse an unchecked provisioner. Verify the actual worktree base
   and initial HEAD before engine launch. Preserve B in the result.

The first increment supports full local ad hoc deliveries with preserved
ancestry. For rewritten history, require an authenticated mapping from the
exact delivery to integration commit M on the bound target and prove M
is an ancestor of B. A subsequent increment can consume a settled
[landing journal](../architecture/result-landing.md) with matching
providers, run, attempt, source, verified tree, write receipt and confirmed
readback, no mismatch or hold and successful cleanup. External squashes
remain blocked until a read-only provider proves the same source, target
and resulting tree and commit. A PR number or similar patch proves none of
this. Ancestry establishes inclusion in history. Normal gates still need to
catch regressions and subsequent reverts.

## 3. Keep action policy with the active owner

Require the pinned daemon and independently resolved storage owner to
match. Require local lifecycle authority, observation, runtime evidence,
`daemon:reconcile-actions-v1` and a separately negotiated
`daemon:reconcile-standing-v1`. Use strict daemon protocol codecs for
control, proof, permit, signed reserve and settlement. Never drop conditions
for older peers. Missing action or standing support refuses the watch with
`actions_unsupported`. Preserve read-only observation where supported.
An owner returning no declarations yields an idle pass. Never fall back to
another store, parse advice or derive work from a status or gate name.

In weft-local only `ReleaseActions` declares eligible subjects for the
exact `release_shipped` completeness finding. The host routes the neutral
dispatch operation through the existing
[dispatch service](0020-run-identity-and-dispatch-placement.md).
No force, gate approval, automatic resume, lifecycle advance, integration,
push or deployment is delegated. Other producers retain separate authority.

## 4. Fence both admission and claim

Preserve ADR 0029's **Prevent stale work** rules across the host journal
and the owner's separate transaction.

1. Finish the inquiry including runtime findings. Preserve the full ordered
   action plan. Select at most the first eligible member in owner order and
   defer the rest. Before any admission, preflight the entire plan,
   including unselected siblings, finding occurrence, edge, permissions,
   owner bindings, original workflow bytes, readiness and integration
   evidence. Recheck even an empty plan. Any mismatch refuses the pass.
   Never splice newly ready work into it.
2. After `CheckReconcile` and before host store creation or journal
   resolution, obtain a single-use owner permit. In one writer transaction
   revalidate the frozen plan, proof against locked B, live generation,
   expiry, capacity and budget. Reserve the subject and slot, debit the
   allowance and append intent atomically. A rejected condition creates
   no dispatch record. An uncertain commit requires inspection.
3. Keep the original `reconcile:v1:` key over the unfiltered effective
   revision and ADR 0029 tuple. Grant, pass and retry time never change it.
   Check existing permits before charging. Refuse conflicting input reuse.
   Preserve the subject reservation across roster changes until disposition.
   Bind the journal run to the permit through signed task coordination.
4. Inside the signed reserve writer, check the permit, run, key, authority,
   generation, expiry, reserved debit, competing work, repository proof
   and outstanding evidence again. Consume the permit atomically with
   claim and lock. If withdrawal wins, refuse claim and launch even if
   a journal entry or lease already exists. Preserve it for settlement.
   If claim wins, the normal lease, runner and finalizer drain visibly.
5. Settle once against matching admission and provider-confirmed terminal
   evidence. A verified prior success is a linked skip. A run ID or replay
   error alone cannot establish success. Unknown delivery, cleanup, audit
   or drain holds capacity and stops work. Recover by original key and run.
   Never mint a new key to escape uncertainty.

### Limits and repeated failure

Require explicit positive limits within these ceilings.

| Limit | Enforcement |
| --- | --- |
| Concurrency | One standing submission per pass and one in flight per project and mirror. Honor tighter executor limits. |
| Release WIP | At most three distinct subjects including pending permits, queue reservations, claims, locks, parked or uncertain work and deliveries awaiting integration. Count other producers too. Wait at the limit. |
| Run cost | At most eight permits, 120 minutes per run and 480 reserved executor minutes per grant. Precharge the full run allowance once without refund. Require room for the next full debit. Exhaustion closes further admission. |

Set the whole-run timeout across stages and retries. Preserve gate timeout
floors and the existing revision budget. Time cannot bound an invoice.
Require an operator-confirmed fixed-price or capped execution profile.

Persist failure state by owner, store, project, release and subject across
restarts and replacement grants. Count each definite preparation refusal or
confirmed failure once. Back off one minute after the first and five after
the second. Quarantine on the third until an audited operator clear. Skip
that member so siblings can proceed. Automatically retry only a proven
pre-admission refusal after a fresh inquiry. A settled failure needs
explicit disposition. Fresh success resets the subject streak.

Pause after four consecutive definite failures across subjects or three
consecutive failed observation or refresh passes. Reset those streaks on
fresh success and healthy observation respectively. Idle waits and replays
are no execution verdict. Stop immediately on lost authority, binding
changes, external-effect alarms or unresolved evidence. Preserve restart
errors and recovery holds. If pause cannot be recorded, exit and require
inspection of the open pass.

## 5. Inspect and withdraw

Expose `weft reconcile grant status G` in text and JSON. Show issuer,
scope, generation, expiry, watcher heartbeat, last and next pass, observed
base, blocker proof, waits, counters, retry deadlines, quarantines, WIP,
remaining budget, permits, runs and recovery steps. Distinguish an absent
watcher from a paused grant. Emit stops to the supervisor. Provide ordered
history of control changes and decisions with actor, reason, time, scope,
generation, revision, workflow digest, finding, subject, key, proof,
debit, outcome and receipt. Reauthorize reads and exclude credentials,
command text and raw diagnostics.

Use `weft reconcile grant pause G --generation N --reason TEXT`.
Pause, resume and revoke compare the issuer and expected generation and
increment it with the audit entry in the owner writer. Withdrawal never
waits for the mirror lock or a healthy watcher. Report acknowledgment
and already claimed runs. An unconfirmed withdrawal requires stopping
the supervisor and recovering the original owner. Resume requires a live
paused grant and acknowledged resolution. Preserve spent budget, subject
history and holds. Clearing quarantine requires the subject's expected
failure revision and reason and cannot reopen work. Revocation is final.

## Walking skeleton

In Unattended reconciliation II, exercise a real local release with A
blocking B and B blocking C. Complete A in storage while its result is
absent from the default branch. Observe two passes with zero B admissions
or charges. Merge A without a storage event and leave the clone behind.
Verify exactly one B claim, debit and launch at the refreshed merge commit
across duplicate ticks and restart. Revoke before integrating B. Require
zero C admissions after that merge and one in a live-grant control.
Race withdrawal between journal resolution and signed reserve and verify
no claim or engine launch when withdrawal wins.
