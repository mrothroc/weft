# Agent Supervision

Delegate a bounded task, inspect what comes back, and record verified completion.

## A small local handoff

A project-only task needs no release, epic, remote branch, or additional reasoning
tool. Give the implementing agent the task ID, project ID, the same absolute
store path, files it owns, acceptance commands, and a place to report the result.
The implementer claims the task, does the work, runs the checks, and reports
readiness with the changed files and evidence. The coordinator inspects the
changes, reruns the checks, and completes the task record. Commit or push only
when the project's delivery process requires it.

For solo work, the same agent implements, verifies, and completes. For a managed
worker workflow, the worker owns stage advancement and terminal reporting;
agents report their stage result and must not manually complete around the gates.
The release-specific instructions below apply when the task belongs to a release.
For an authorized manual release handoff, publish the branch when project
policy requires it. For a managed run, use the worker outcome and retained
result. The coordinator or operator handles integration.

## Pending operator decisions in Claude Code

Run `weft install --client claude-code` in the bound checkout to install
the background Stop hook and check its workspace and pending count. It
requires Python 3.8+ with `fcntl` and provider support for workspace
summaries. Project scope uses `.claude/settings.local.json` unless the
managed group is already in `.claude/settings.json`.

File a decision request before asking in chat. If the operator answers
another way, settle your own request by ID using their exact words.
The Stop watcher wakes the idle asking session when a request is answered
or cancelled. Check the request on return if watching stopped.

The header counts all pending decisions across the workspace. Runs waiting
on answers appear first and count as blocking. Only new rows appear in
each session. Ask the operator now or finish your current work first.
Never answer for them. Empty results, failures and timeouts stay silent.
To inspect pending requests directly use
`{{invoke "decisions" "list" "view" "\"requests\"" "state" "\"pending\""}}`.

## Dispatch ready work from a release

With weft-local, inspect the release before committing to foreground work.

    weft reconcile --kind release --id RID --target deployed
    weft reconcile --kind release --id RID --target deployed --apply --json

The first command is report-only. With `--apply`, eligible stored tasks from
the original report run serially through ad hoc placement using the checkout's
workflow and executor defaults. Use the enrollment and execution setup below.
Start the release first. Incomplete blockers, active claims and missing required
design approval produce skips. The report preserves the original gate findings.
Each dispatch has a run ID and admission key. Repeating an unchanged occurrence
cannot launch another run. Inspect an uncertain run before trying again.

Apply exits 0 for all performed or no items, 2 for skips including confirmed
replays, and 1 for failures. A definite individual placement failure allows
other ready tasks to continue. Lost authority or uncertain delivery stops work.
Reconciliation never deploys a release or executes suggested commands.

## Prefer foreground ad hoc dispatch

Run `weft tasks dispatch --help` to see the placement options and exit table.
Prefer foreground ad hoc to run a task: it runs the selected workflow once on a
provisioned checkout, needs no worker registration or running daemon, and
retains the result on a local branch. Choose `--placement pool` instead when
many queued tasks should be drained by long-lived workers, or for push-based
remote execution. Use a manual lane — you or another agent does the work
directly and records completion — for work no engine should run, or an
operator-only step. Local worker queues and cloud dispatch use separate setup.
Ad hoc dispatch has no detached mode: it always runs in the foreground.

**Known limitation: dispatch does not confine the engine.** Weft does not
restrict which files the engine can read or write outside its run workspace.
The engine's own sandbox, if any, is the only limit on it. Choose an engine
whose sandbox fits your risk, or run it inside one. Never install binaries
from an engine run.

Enroll authority once for the checkout, then dispatch a stored task:

```sh
weft adhoc enroll --root <checkout>
weft tasks dispatch <task-id> --placement adhoc --root <checkout> --executor <engine> --model <model>
```

`--root` for enrollment must be an absolute existing directory; `--json` emits
the public enrollment snapshot and `--rotate` explicitly rotates the enrolled
issuer after its durable drain checks. Add `--workflow <name>` when the task has
no resolved workflow, and note that an executor may require `--model` (the `pi`
adapter, for example). A storage provider may require its own issuer enrollment
before dispatch; see that provider's documentation.

The result lands on a local branch `weft/lease/<id>` in the source repository.
Runs never push. Inspect the branch, run the gates, then merge or cherry-pick it
through the normal review path. When a run escalates,
`weft workspace recovery-list --root <checkout>` lists retained workspaces and
read-only recovery guidance; `weft adhoc recover-binding` audits and settles one
retained task binding. Never edit runtime authority files by hand.

With the engine CLI installed and authenticated, run from a Git checkout with
a committed baseline:

```sh
weft tasks dispatch --placement adhoc --prompt "Write a short repository layout summary in layout-notes.md" --executor codex --root "$PWD"
```

`--root` selects the source repository. Weft runs the engine in a separate
provisioned checkout and retains the local result branch, without pushing it.
Use `--model` to select an available model. Pass the prompt as a quoted string,
read it from a file with `--prompt-file PATH`, or pipe it through
`--prompt-file -` (stdin). The stage or executor's `execution_timeout` applies per
attempt. Use `--timeout 45m` to add a wall-clock deadline across all stages,
attempts and gates for this ad hoc run. For engine readiness
and configuration details, read
`{{invoke "docs" "get" "topic" "executor-adapters"}}`.

Set `managed.commit_identity` to a publishable `Name <email>` for both
Git author and committer. The source project's setting overrides the
executing user's setting. If both are absent, managed worktrees use
`Weft Engine <engine@weft.invalid>`. An ad hoc dispatch can override both
with `--commit-identity 'Build Team <build@example.org>'` or MCP enqueue
`commit_identity`. Restart pool workers to pick up configuration changes.

Read the final `outcome=` line and use the exit table in dispatch help.
`outcome=completed` exits 0. `outcome=failed` exits 5, which other outcomes can
also return. Save the run ID from `run=` (or `run_id` with `--output-format json`)
and the result repository, branch, base and head when reported. For a retained
engine failure, see `weft run --help` and use `weft run inspect --run-id "$run_id"`
from the source checkout with the saved ID in `run_id`.

A taskless prompt creates no task. For a manual task handoff, the executing
agent owns its claim. A successful run is execution evidence. Check task status
and any gate verdicts separately. Independently review the recorded base-to-head
diff and rerun the acceptance checks before completing a task or integrating
the result.

### The private ad hoc store

Ad hoc dispatch always provisions a private Git store for the lease, so users no longer need a separate clone whose origin is a local mirror
refreshed before dispatch. Enrollment (`weft adhoc enroll`) is still required. The store isolates configured remote destinations under cooperative
execution; it provides no network confinement. Runs never push, and the result
still lands on a local branch `weft/lease/<id>` in the source repository. See
[ad hoc private-store behavior](https://github.com/mrothroc/weft/blob/main/docs/architecture/adhoc-private-store.md).
Hosts older than the first weft release containing the private store still need
the historical quiet-mirror setup: an enrolled clone whose origin is a local
mirror nobody else pushes to, refreshed before dispatch and never during a run.

## Credentials for guarded executors

Keep the executor's credential guard in place. For a stdio provider advertising
`storage:execution-credential-v1`, the coordinator can launch the existing guarded
executor through:

```sh
weft auth exec --scope-id <task_id> --subject-id <executor_id> --ttl 1h -- <guarded-launcher> [args...]
```

The host requests an execution credential from the selected storage owner and
sets `WEFT_TASK_TOKEN` only in the launched program's environment. The credential
is opaque restricted text (`[A-Za-z0-9._-]{8,8192}`); never print it, pass it in
argv, write it to a prompt/session/config file or persist it as an artifact.
The consuming provider selects it before any profile/keychain/session access and
must fail without fallback if it is rejected, expired or insufficiently scoped.
The provider owns issuance and scope enforcement. HTTP task-token use is refused.
The wrapper emits no success metadata and cancels its child on SIGINT/SIGTERM.

The executor itself still claims first, then authors its design and implementation
(ADR 0001 Amendment 4). Credential delivery does not claim on its behalf, weaken
its guard, approve a design or waive independent review. If the provider does not
advertise issuance, `auth exec` returns `CAPABILITY_UNAVAILABLE` naming the
capability before launching anything. On weft-local no remote credential is
needed: launch the executor normally through its guarded launcher and have it
run its own ordinary claim; do not request or fabricate a token. The guard must
permit the selected local CLI/plugin and its nonsecret configuration, plugin
discovery, workspace bindings and bundled-plugin cache. Test-owned runs select a
private project store and runtime/cache and never write the operator's `~/.weft`.
A guarded control retaining real HOME uses an installed weft host, never a
worktree-built host. Select private `WEFT_BUNDLED_PLUGIN_CACHE` and
`WEFT_RUNTIME_DIR` locations and pass the private project store with `--db`.

Under the operator's temporary credential-file access decision, dated 2026-10-22
and confirmed 2026-10-24, `~/.weft/auth.json` remains readable until provider-issued
scoped execution credentials ship; `~/.weft/workers` remains denied. The opt-in
guarded-pi local control (see `tools/check-guarded-pi/README.md` in the source tree) asserts workers
denial and records auth.json-readable as observed policy, not a failure. A SKIP
is not evidence of CLI access. Retain any CLI block or workers-protection failure
and route separate work and policy decisions to the operator; leave the guard
unchanged when measuring the baseline.

Under the coordinator proxy attribution decision, when an executor cannot access
weft, the lane coordinator proxies record operations under its own `lane-<lane>`
identity and names the executor as author. For a credential-consuming provider,
use this fallback while scoped issuance or guarded access is unavailable. The
temporary auth-file exception does not authorize supplying credentials. On
weft-local the proxy applies only while access is blocked; the expected absence
of an issuance capability is no reason to request a token or proxy a working
local claim.

## Coordinator Setup (before spawning agents)

When starting work on a release, the coordinator must deliberately fire `planned -> in_progress` BEFORE dispatching agents. The stock workflow binds `release_in_progress` to every claim and implementation entry. On weft-local, completion requires a checked work transition after the latest claim. For an operator-approved exception on one claim or work transition, supply both `claim_waiver_approved_by` and `claim_waiver_reason` on that action. Status history records the approval.

```
1. {{invoke "releases" "update" "status" "in_progress"}}  # required: precondition gates implementation handoffs
                                              # (the releases command is plugin-owned; routed to weft-local
                                              # or another installed SDLC plugin per the active mode)
2. dispatch agents to claim tasks
```

The release-status flip is operator-deliberate by design (v1.17 removed the auto-transitioner). Forgetting it is the failure mode this gate exists to prevent.

## Pre-dispatch premise check

Complete this BEFORE you spawn. The brief you are about to send is a set of
claims, and a claim you have not checked is one the executor has to discover is
wrong, usually long after the dispatch. Refuted premises cluster into stale
state, a wrong file or symbol, a fence that conflicted with real consumers, and
an instrument too narrow to see the subject. Every one of those is cheaper to
check here than to repair later.

1. **Re-read the task, its dependencies and its release — state now, not as
   remembered.** Read the task, its dependency edges, and its release; a status,
   an owner or an edge may have moved since you last looked.
   Claims in `weft-local` skip dependency checks.
   Before dispatching implementation, use the `dependency-management` topic's
   blocker and status checks.
2. **Locate each named file and symbol in the target checkout at a recorded
   revision.** Record the commit SHA you checked against. "The function is in
   `foo.go`" is a claim about a revision; the SHA is what lets the executor tell
   a moved symbol from a wrong one.
3. **Derive the fence from a consumer search, not from the task text** — see
   Fence derivation below. A fence copied out of the brief inherits whatever its
   author assumed.
4. **Mark every load-bearing claim observed, inferred or unverified.**
   *Observed* — you ran a command or read a file and saw it. *Inferred* — it
   follows from something you observed, but you did not check it directly.
   *Unverified* — you are repeating it. Send the labels with the brief: an
   executor who knows a claim is inferred checks it cheaply, and one who thinks
   it is observed builds on it.

Do not dispatch while a load-bearing claim is unverified. If you cannot verify
it, say so in the brief rather than laundering it as fact.

If the premise is stale because the behavior already exists or its owning path
has changed, reconcile the task and existing evidence before dispatch. Do not
open a duplicate or silently close the task. For safeguard work, include the
mistake, first harmful effect, owning boundary and no-effect evidence from
`{{invoke "docs" "get" "topic" "\"acceptance-criteria\""}}` (poka-yoke guidance).

## Spawning Template for Release Work

For a managed run, the engine must commit deliverable changes locally on
the current lease branch. Check `managed.commit_identity` before dispatch.
A brief that forbids commits leaves changed files without completion evidence.
For artifact-only stages, leave the declared outputs on disk without a commit.
Use the provider's no-change evidence procedure for a verified no-change result.

When spawning an agent to work on a task, include these in the prompt:

1. **Weft tool names and syntax** -- list the tools the agent needs (tasks,
   designs, code, docs) with example calls. These tools are provided by the
   active SDLC plugin (weft-local in local/basic mode, or another installed
   SDLC plugin when present); they are routed identically through `weft <tool> <action>`
   on the CLI and `mcp__weft__<tool>` over MCP. The weft host (cmd/weft,
   internal/cli, internal/mcp) is a domain-neutral runner that does not
   ship task/release/design semantics on its own.
2. **Task assignment** -- the specific task ID, its acceptance criteria, and scope boundaries
3. **Design requirement** -- if the task is `needs_design`, the agent MUST complete the full design workflow (store → review → approve the current revision) before writing any implementation code. Use the active review provider's procedure and verify independent approval of the current design. The design is a context primer: writing it builds the understanding needed for correct implementation. For weft-local, a forced task status update can skip the ordinary transition checks. Follow the design workflow and obtain approval before implementation. Do not split design and implementation across separate agents, including by having the assigned agent hand the code-writing step to a spawned subagent or executor. If the original author is genuinely unavailable because they crashed, timed out, or were reassigned, an audited handoff is the sanctioned exception; follow `{{invoke "docs" "get" "topic" "agent-workflow-gates"}}` for the claim-time procedure.
4. **Progress expectations** -- log progress via `{{invoke "tasks" "log_progress"}}` every 30-60 minutes
5. **Completion checklist** -- run AC commands and report readiness with the result reference and changed files. Follow the delivery process for the assignment. The coordinator verifies manual work and owns the release-scoped `{{invoke "code" "review"}}` (see **Code Review Ownership** below).
6. **Scope constraint** -- implement only what the task specifies, nothing more
7. **An invitation to correct you** -- say it explicitly: *"if a premise I gave you is wrong, say so."* An agent that treats your brief as authoritative works around your mistakes instead of reporting them. In the wave that produced this guidance, agents correcting the coordinator caught its largest errors -- a count wrong by 4.5x, and a premise that would have had a working guard reverted.
8. **A premise record** -- the output of the **Pre-dispatch premise check** above: the recorded revision, each named file and symbol located there, the consumers found by **Fence derivation** below, and each load-bearing claim labelled observed, inferred or unverified. The executor validates it before its first mutation (`{{invoke "docs" "get" "topic" "agent-onboarding"}}` § "Validate the fence and premise record before your first mutation").

If you delegate the implementation to a spawned subagent, external executor, or any other separate context, you have delegated the primer: whoever writes the code writes the design, claims the task, and carries it through review. An operator instruction such as `use Codex to implement` therefore means dispatch Codex itself to claim → design → obtain approval → implement; the supervising session is the **REVIEWER**, not the designer or implementer. The **REVIEWER** verifies the executor's changes at source, runs the acceptance-criteria commands, and owns the task record and the PR; the role excludes writing the design or taking implementation back because that would be faster. If the original author is genuinely unavailable because they crashed, timed out, or were reassigned, an audited handoff is the sanctioned exception; follow `{{invoke "docs" "get" "topic" "agent-workflow-gates"}}` for the claim-time procedure. **The head that will author the design claims the task, as its first action** — for dispatched work that is the executor, not the coordinator; ADR 0001 Amendment 4 settles this. Do not pre-claim on a dispatched executor's behalf: a claim taken before any design exists returns `NOT_APPLICABLE` from the authorship check, and because that check runs only on the claim path it never re-runs, so the guarantee is never evaluated for that task rather than being refused. Shipped defaults do not enforce the contract, admitting and reporting violations instead; opt-in deployments refuse them, but preserving continuity is your responsibility in either mode, not a gate guarantee.

Example spawn prompt structure:

```
You are working on task <task_id>: "<title>".

Read the full onboarding guide first:
  {{invoke "docs" "get" "topic" "\"agent-onboarding\""}}

TOOLS (use the invocation surface shown by this guide):
- {{invoke "tasks" "claim"}}/log_progress
- {{invoke "designs" "get_by_task"}}/create/review
- {{invoke "code" "review"}}
- {{invoke "knowledge" "search" "project_id" "\"<project_id>\"" "query" "\"<domain terms>\""}} (prior human decisions)
- {{invoke "docs" "get" "topic" "\"<topic>\""}}

WORKFLOW (follow this order strictly):
1. Claim the task immediately.
2. Log progress within 5 minutes (prevents 30-minute claim timeout).
3. If task is needs_design:
   a. Research the codebase — read relevant files, understand interfaces.
   b. Analyze design options using the tools available in this environment.
   c. Create design: {{invoke "designs" "store" "task_id" "<id>"}}
      Required sections (canonical order): problem_analysis, proposed_solution,
      implementation_plan, technical_decisions, testing_strategy, risk_assessment.
      Supply all six sections for independent review.
   d. Submit the current design: {{invoke "designs" "review" "task_id" "<id>"}}.
      Use the active review provider's procedure to obtain independent approval.
      If weft-local is the active review provider, follow
      {{invoke "docs" "get" "topic" "weft-local:design-attestation"}}.
   e. Read back the task and design to confirm approval of the current revision
      and that the lifecycle permits implementation.
   f. If revision is required: {{invoke "designs" "get_by_task" "task_id" "<id>"}} to read feedback,
      revise the design, and submit the new revision through the provider's review procedure.
      Managed runs park for an operator decision at the design stage limit (see Managed design escalations below).
      If the reviewer still withholds approval, take a scope decision (cut, fail closed,
      defer or split). Approval applies to the revision the reviewer approved.
   g. ONLY after independent approval: proceed to implementation.
   DO NOT write implementation code before design approval.
   The design is a blocking gate, not a suggestion.
4. Implement against the approved design.
5. Build, test, run acceptance criteria.
6. Follow the project delivery policy for an authorized manual release handoff. Report the branch tip and changed files. For a managed run, commit deliverable changes locally on the current lease branch. Never push. Leave artifact-only outputs uncommitted and return the stage result to the worker. The coordinator owns the release-scoped {{invoke "code" "review"}}.
7. Report readiness and evidence to the coordinator; do not mark the task complete.

SCOPE: Implement only what is described in the task. No additional
features, optimizations, or refactoring beyond the acceptance criteria.

FILES YOU OWN: <paths>. Other agents own the rest -- message me rather
than editing across that fence.

PREMISE RECORD (checked at <commit SHA>):
- <file or symbol> located at <path> -- observed
- fence consumers found by importer/consumer search: <paths>
- <other load-bearing claim> -- observed | inferred | unverified
Validate this before your first edit. If anything is missing or does not
match your checkout, tell me and ask; do not guess.

IF A PREMISE I GAVE YOU IS WRONG, SAY SO. Report it; do not work around it.

PROGRESS: Log progress every 30 minutes via:
  {{invoke "tasks" "log_progress" "task_id" "\"<id>\"" "agent_id" "\"<agent_id>\"" "percentage" "N" "notes" "\"...\""}}

HANDOFF CHECKLIST (all required before reporting readiness):
1. Run each acceptance criterion command -- all must pass
2. Hand off the result reference and changed-file list. For a managed run, use the retained result.
3. Address all CRITICAL findings the coordinator returns
4. Create tasks for any deferred work (search for "deferred", "later", "not yet wired")
5. Report readiness. The coordinator verifies the work and completes the task record.
```

### Verification burden follows executor strength

The **REVIEWER** role above says *that* the supervising session verifies the
executor's work; it does not say how hard. The verification burden is a function of
executor strength, and so is the reviewer's required capability. Pairing a cheaper,
weaker executor with a stronger reviewer is a legitimate trade, and often a good one,
but it is a trade: a cheaper executor buys a larger review burden; it is not a free
saving. Weigh that burden when you choose who implements and who reviews, rather than
discovering it one wave at a time.

This is a driver, not a hard rule. It does not require two models, it does not rule
out a strong executor or a cheaper reviewer where that fits the task, and no gate
enforces it. If a pairing makes the review below impractical, choose a different
pairing.

**Why the asymmetry pays.** The useful distinction is not that a weaker executor makes
more mistakes; it is the kind of mistake. A coverage gap, such as a search that did
not reach past the package under test, is cheap to review: widen the search and it
surfaces. A rigour failure is not. The sharpest case is an executor that asserts a
verification it did not perform: it reports that it checked for importers, or callers,
or sibling surfaces, when no such check ever ran. When that unrun check happens to
reach the right conclusion, it is indistinguishable from a true one until someone runs
it again. Once an executor has done this, no negative claim from that executor can be
taken at face value, and negative claims are exactly what scope and safety decisions
rest on. A reviewer who reads the report instead of re-deriving it will not see the
failure, which is why the remedy is a more capable reviewer rather than only a more
careful one.

**What the reviewer re-derives.** Re-run each negative claim the executor's result
depends on: "no other callers", "no sibling surfaces", "nothing imports this", "that
path is unreachable". Use your own search, and pair each search with a positive control
that shows the instrument can fire, such as a known caller it must find. Positive
claims still follow the [Ground Truth Principle](#ground-truth-principle); the extra
burden a weaker executor adds is the negative claims.

**Evidence and its limits.** The operator states this principle from the operator's own prior
research. This project's own evidence is one wave: five tasks implemented by two
executor models of different strength under the same supervising sessions, with
different tasks per model. It is not a controlled comparison. In that wave both
executors reached approved designs on their first review. The weaker one took several
times as long and needed three corrections at source, and two of those were rigour
failures rather than coverage gaps, including one narrated-but-unrun verification. The
stronger one needed none beyond a single omission. The intended path is to inform
this policy with verdict data aggregated per engine and model, not with anecdote.
Until that data exists, treat the evidence here as a reason to look, not as a
measurement.

## Code Review Ownership (coordinator-owned)

**The coordinator owns `{{invoke "code" "review"}}`, not the implementing agent.** For an authorized manual release handoff, the agent publishes the branch according to the project delivery policy and reports its tip and changed-file list. For a managed run, the coordinator receives the retained result for integration. The coordinator runs one release-scoped `{{invoke "code" "review"}}` over the release's merged-PR-derived file set, reads the verdict, sends any CRITICAL findings back to the agent, and merges only once it passes. Follow the project's review and deployment order before integrating or deploying.

### Why the agent cannot own it

Review ownership is a coordination rule for every provider configuration:

- **Bundled-only**, the code tool IS exposed: weft-local advertises `review:code`
  and records release-scoped evidence when `project_id` and `release_id` are
  supplied together. Its scoreless response reports the rule-based checks,
  their completion and limitations. The coordinator runs it from the clean
  committed deploy tree. Without `weft-review.yaml` a complete static pass
  satisfies the review check. No optional release attestation opens.
  For independent review, require `attest` or a command reviewer alongside
  static in that tracked file. The independent reviewer completes a pending
  required attestation with `{{invoke "code" "attest"}}` and its `input_id`.
- **With another review provider installed**, follow that provider's provenance
  and freshness requirements as well. A stale root can review code that does not
  contain the change. Do not disable a provider's provenance guard to get a pass.
- **Coordinate one complete file set.** On weft-local the latest attempt per
  reviewer counts. A partial rerun can supersede that reviewer’s earlier work.
  The coordinator owns the full release scope and every rerun.

The normal bundled-only deploy path is a scoped review at the deploy commit,
then the CLI transition with no bypass flags:

```sh
weft code review --project-id <p> --release-id <r> \
  --base-ref <commit before the first release PR> \
  --code-files '["path/one.go","path/one_test.go"]' \
  --root <ABSOLUTE deploy root> --guidance '<what shipped and what to check>'
weft releases update --release-id <r> --status deployed
```

### What the agent owes the coordinator

Report the result reference and changed files. For an authorized manual release
handoff, verify a clean working tree and confirm the branch is published where
the coordinator can review it. For a managed run, the worker reports terminal
status and the retained branch and commit. The coordinator or operator handles
publication when required.

### How the review is scoped

Derive the file set from the release's **merged pull requests**, confirming the task id appears in each PR's title or body. Do not derive it from `git log origin/main --grep=<task-id>`: a task id often lives only in the PR body, and that derivation has under-covered a release by a quarter (6 of 24 task ids matched zero commits, though all 24 had merged). Read every diagnostic result. For weft-local include every path changed in the interval and add related files. At deploy, pass `--base-ref` explicitly with the commit before the first release PR. On an unmerged branch the implicit base comes from the upstream merge-base, then `origin/HEAD` when no upstream is configured. An empty diff or unavailable implicit base gives a review of the declared HEAD files alone.

### What actually fails closed when this is forgotten

The checklist above guides coordinators. At deployment the **`release_shipped` gate**
on weft-local checks complete version 2 evidence for each required reviewer at
the deploy commit and root. It validates recorded optional reviews as well.
A HIGH or CRITICAL finding from any reviewer blocks deployment unless every
blocker is an eligible HIGH with an audited deferral. Version 1 evidence is
historical. On `release_review_required`, rerun the full release review.
Refusals emit a critical `code_review` violation. `--allow-skip-code-review`
bypasses the check only with an explicit operator and reason, emitting an
`info`-severity `code_review_bypass` advisory.

- It operates at **release** granularity, so it cannot refuse a single unreviewed PR that merges before the release deploys. Per-PR, merge-time coverage has no refusing check at all; a review provider that records per-PR verdicts is what closes that gap.
- Evidence read failures and incomplete attempts block deployment.
- The explicit operator emergency hatch is audit-logged by the transition handler; it is not a step of the normal bundled-only path.

After committing fixes, **re-run the release-scoped review**. An unchanged input may replay a stored verdict. Never use `force=true` to overrule it. The re-run reuses the original review's file set and the original guidance **unchanged, byte-for-byte** -- do not rewrite, summarise or "improve" the guidance between runs; the reviewer judges the current tree from evidence, and a narrative of what changed invites it to accept that narrative instead. Keep each finding's disposition in a separate ledger outside the guidance. Stop at the review budget (see **Gold-plating and the review budget** below) rather than starting another round.

### What this ownership change does not establish

Coordinator ownership does not expand evaluator coverage, add a refusing check at per-PR merge time, or retroactively review anything already merged. The bundled code tool is exposed and can record scoped evidence, but the caller must still declare the complete related files and perform independent build/test verification. A release that already has an unreviewed merge on `main` is not repaired by this guidance.

## Dispatching Agents in Parallel

<!-- weft:generated id=dispatch-supervision -->
CLI command

```text
weft tasks dispatch [task-id]
```

Supply the task argument or a prompt.

| CLI flag | Type | Default | Purpose |
| --- | --- | --- | --- |
| `--admission-key` | string | — | producer admission key (generated when omitted; returned with run identity) |
| `--commit-identity` | string | — | ad hoc Git author and committer as Name <email>, overriding managed.commit_identity for this run |
| `--design-cleared-by` | string | — | who authorised this stored task handoff (adhoc only, requires --design-cleared-reason) |
| `--design-cleared-reason` | string | — | why the design author cannot continue (adhoc only, requires --design-cleared-by) |
| `--executor` | string | — | executor selected for the run. Required for push-based remote execution. For local pool and ad hoc dispatch, an explicit executor wins; otherwise daemon.yaml default_executor selects a registered executor (refusing if unavailable), or, without a default, exactly one automatic inventory executor is selected and zero or several require an executor. |
| `--fix-base` | string | — | unmerged local retained result ref for this task (requires --fix-feedback-file) |
| `--fix-feedback-file` | string | — | UTF-8 reviewer feedback file, up to 64 KiB (requires --fix-base) |
| `--force` | bool | `false` | apply force to stored-task prerequisite policy after workflow resolution; skip automatic selection for taskless ad hoc prompts |
| `--id` | string | — | alias for --task-id |
| `--image-selection` | string | — | optional image reference for a named placement |
| `--model` | string | — | model override; omitted uses the selected engine default |
| `--output-format` | string | `text` | ad hoc output format: text or one final json object |
| `--placement` | string | `pool` | pool, adhoc, or a registered placement name |
| `--project-id` | string | — | project for a pool prompt dispatch |
| `--prompt` | string | — | freeform input instead of task-id; adhoc stays taskless, pool requires --project-id |
| `--prompt-file` | string | — | read the prompt from PATH, or from stdin with -; adhoc only, mutually exclusive with --prompt |
| `--provider-options` | string | — | opaque per-dispatch options forwarded to the dispatch provider, as a JSON object of string values |
| `--root` | string | — | source root for adhoc managed provisioning; executor directory for pool |
| `--stage-range` | string | — | adhoc task workflow range ENTRY..END; stops on arrival with outcome=range_completed |
| `--target` | string | — | Dispatch target. Omit to use the active queue, or use remote for push-based remote execution with workspace upload. |
| `--target-root` | string | — | route to a worker bound to a different project directory (requires worker.allow_cross_directory) |
| `--task-id` | string | — | task id to dispatch (alternative to the positional task-id) |
| `--timeout` | string | — | wall-clock deadline for the whole adhoc run across stages, attempts and gates (positive duration, e.g. 45m). Stage and executor limits still apply per attempt. Cleanup may finish later. |
| `--workflow` | string | — | workflow process name; stored tasks require a resolved workflow |

MCP tool call

```json
{"name": "daemon", "arguments": {"action": "enqueue"}}
```

Use `task_id` for a task or `prompt` for a taskless ad hoc request or a pool prompt.

| MCP parameter | Type | Values | Default |
| --- | --- | --- | --- |
| `placement` | string | — | `pool` |
| `commit_identity` | string | — | — |
| `image_selection` | string | — | — |
| `task_id` | string | — | — |
| `prompt` | string | — | — |
| `project_id` | string | — | — |
| `root` | string | — | — |
| `executor` | string | — | — |
| `model` | string | — | — |
| `workflow` | string | — | — |
| `force` | boolean | — | — |
| `target_root` | string | — | — |
| `target` | string | — | — |
| `admission_key` | string | — | — |
| `provider_options` | string | — | — |

Stored tasks require a resolved workflow in both placements. Supply a workflow
name or configure the project's active workflow file or process name. Dispatch
refuses with dispatch_workflow_required when none resolves. Force reaches
stored-task prerequisite policy after workflow resolution. Taskless ad hoc
prompts keep their automatic-selection override.

Pool placement returns queue acceptance. A pool prompt without a task needs a
project. Ad hoc placement waits for a terminal outcome from a separate
per-lease workspace. An ad hoc prompt without a task ID creates no task.
For an MCP ad hoc call, the source root must match the session project.
MCP also accepts a task ID with a prompt for callers using that existing
task-backed request shape.

Both placements use the executing host's named executor environment profile. Set `env_allowlist` in the daemon configuration to replace the adapter's inherited defaults.
<!-- /weft:generated id=dispatch-supervision -->

With concurrent agents, **state which FILES or directories each agent owns, not only which task.** Task boundaries are not file boundaries: two correctly-scoped tasks routinely touch the same file, and the second agent's rebase quietly drops the first agent's work. An agent that needs a change on the far side of a fence **messages the owner or the coordinator; it does not edit across it.**

**Ask "what else executes this?", not "which commands are banned".** The fence itself was sound; what leaked was the assumption that the dangerous action is a COMMAND SOMEONE TYPES. The coordinator banned `terraform plan`, `terraform apply`, and `terraform import`, but the deploy trigger's path filter made MERGING THE PR run the apply — merge was execution. A banned-command list is an enumeration and rots, while the question generalises without a list to maintain: CI triggers, merge queues, file-watchers, scheduled jobs, and webhooks can all be executors. What the coordinator is actually fencing is a shared **single-holder resource**: terraform state, a lock file, a live environment, a shared database, or a build lock. Disjoint file sets do not establish safety over it — `terraform plan` takes the state lock exactly as `apply` does. Name each shared resource, and say who holds it and in what order.

**Release a fence on an ARTIFACT, never on an EVENT.** "All six applies terminal" is an artifact; "the PR merged" is an event. Those two were minutes apart in the incident that produced this rule, and that gap is exactly when the collision lands.

### Fence derivation

Derive the fence from an importer/consumer search, not from the task text. For
each symbol the task names, search the module for its importers and its callers
at the recorded revision, and **list the consumers you found** in the brief. A
named symbol is rarely used only by the file the task mentions; the consumers you
find are the real fence, and the ones you skip are the ones that collide. A fence
with no listed consumers is an assumption wearing a fence's name.

## Dispatch-Side Failure Modes

- **Before trusting a probe, ask which DIFFERENT STATES it maps to the SAME OUTPUT.** This one subsumes most of the rest. `gh pr list` defaults to open-only, so "no PR was ever opened" and "squash-merged six hours ago" are the same observation — a coordinator told three agents their pushed branches were invisible to the release, and one of them had already merged. Remedy: `--state all`, then the by-content check below. Siblings: an `until grep -q EXIT=` waiter cannot separate "still running" from "the sentinel was never written", so wait on the artifact rather than on a signal about it; and a line-oriented grep cannot see a multi-line list, and answers zero with confidence.
- **An IDLE notification is neither completion nor a stall.** It reports only that a process stopped producing output. Verify by artifact -- branch tip, PR state, task record -- before taking over the work or writing it off.
- **Verify merges and agent progress BY CONTENT.** After a squash merge the branch is no longer an ancestor of main, and an open, apparently-mergeable PR may already have landed. Ask whether the content is on main (`git show <remote>/<branch>:<path>`), never whether the branch looks merged.
- **Do not rule on a single report when the ruling authorises something destructive.** Before acting on one agent's finding -- a revert, a delete, a rollback, a rewritten guard -- name the one measurement that distinguishes the two worlds, and run it FIRST. The check is always cheaper than the reversal.
- **When several agents go quiet at once, suspect ONE shared mechanism before diagnosing N independent stalls.** A saturated machine, a held lock, an expired credential, a stale shared checkout: simultaneity is evidence of a common cause, not a coincidence.
- **When a tool fails only for the AGENT, vary the INVOCATION before bisecting the tool.** A difference between "works when the operator runs it" and "hangs when we run it" -- same binary, same directory, same flags -- is evidence about the CALLER, not the callee. Two sessions spent hours refuting thirteen sound hypotheses about a CLI agent that had stopped responding (extensions, its proxy in three states, a lock database, another user's long-running process, credentials, provider routing, working directory, startup network, disk, orphans, load, memory), stripping it down to no session, no tools, no extensions, no skills, no context files and no network -- still hung. The cause was that the tool blocks until stdin reaches EOF, and an agent harness hands it a pipe that never closes; `< /dev/null` fixed it outright. **Redirect stdin from `/dev/null` for any CLI agent you invoke non-interactively**, and when refutations keep coming back clean, treat the unbroken streak as evidence that the hypothesis space is wrong rather than that the next hypothesis needs to be cleverer. The harness is the one dimension an agent cannot vary from inside it, which is exactly why it never enters the list.
- **A probe whose two outcomes print the SAME BYTES can only be read by its exit status.** The tool above exits 0 with empty stdout on success and, when wedged, produces empty stdout too -- so output length carried no information and the hang was invisible for hours. Read the status, and through a pipe read it as `${pipestatus[1]}`, never `$?`, which reports the last stage. Note also that redirecting a subprocess's stdout to a FILE can lose buffered opening lines when it is killed, where a PIPE shows them.
- **Throughput tripwire: stop resuming an author session whose output collapses.** Design-as-primer keeps one author session on a task from design to code, and a large task is resumed round after round in that session. Each resume re-reads the whole history, so input cost keeps climbing while the useful output of a round can fall away without any error. A task with a very large acceptance-criteria set showed exactly this: after many commits and design revisions, its rounds went from wiring several items to wiring none, with most of the work still open. Nothing failed; the session had simply stopped producing, and only an operator decision to continue in a fresh context recovered it.
  - **Signals.** **Record, per resumed round, the concrete output** -- commits landed and acceptance items wired -- **and the session's cumulative input tokens**, counting cached input as input.
  - **Trigger.** Trip the wire when the round output **halves over two rounds**, or when cumulative input tokens pass the ceiling. **Default throughput ceiling: 400M cumulative input tokens.** The supervisor may lower it for a session that is already struggling, but never raises it silently.
  - **Basis of the default.** The evidence does not locate the onset. The incident records the cumulative total only when the collapse was noticed, nearly double this default, and the per-round output from then on; it does not record the round or token count at which output first fell. The default is therefore a provisional starting point set well under the observed total, not a calibrated threshold: lower it when your own records show an earlier fall, and record the onset when you see one so the default can be calibrated.
  - **Reading the number.** Weft's built-in CLI engine adapters do not record token usage, so read it from the engine. Codex appends `token_count` events to the session's rollout file under `~/.codex/sessions/`; `info.total_token_usage.input_tokens` there is already cumulative for the session and includes cached input. Claude Code in print mode (`--output-format json`) reports a `usage` object for that call only, including a resumed call: add `input_tokens`, `cache_creation_input_tokens` and `cache_read_input_tokens`, and sum the calls of the session. When an engine does not expose usage, or you cannot confirm what its figure covers, fall back to counting resumed rounds: **Default round ceiling: 8 resumed rounds.** It is equally provisional, and the halving trigger still applies.
  - **Action.** When the wire trips, **stop resuming** that session and either **split the task** into pieces that each fit one context, or **hand it off** to a fresh context through the audited handoff described under "Spawning Template for Release Work" above, carrying a written handoff of the open items.
  - **Prevention.** Prevention is cheaper than the trip: scope each round's prompt to **one item** and have the author **commit after each group** of related changes. In the same incident a round given several items produced nothing, while a round given one item produced several commits.

## Monitoring

Check agent progress every 2-4 hours. Do not trust agent self-reports -- verify against the database.

### Verify task status

```
{{invoke "tasks" "get" "id" "\"<task_id>\""}}
```

Check `status` and `updated_at`. If the task is still `claimed` or `in_progress` with no recent update, the agent may have stalled.

### Verify files exist

For implementation tasks, confirm files were actually created or modified. Check timestamps.

### Run tests yourself

If the agent claims tests pass, run them yourself to confirm. Agent claims of completion are unreliable without database evidence.

## Intervention Triggers

| Signal | Response |
|--------|----------|
| Features beyond task scope | Stop the agent, correct scope immediately |
| No progress logged for 2+ hours | Check if agent is stalled, reassign if needed |
| Agent claims done but status is not `completed` | For a native subagent handoff, verify the work and complete as coordinator; for managed work, inspect the worker and gate history before intervening |
| Code review shows CRITICAL findings | Agent must fix before completion -- do not accept |
| Managed design escalation | Inspect the current findings and answer the decision in the escalation inbox |

## Gold-plating and the review budget

More review rounds are not progress. Watch for gold-plating -- work that grows
past the task's user value -- by these signals:

- Blocking-finding counts are not falling across rounds.
- The diff grows each round instead of shrinking.
- Hardening a path the user does not exercise yet.
- Test-infrastructure work ahead of user value.

The response is a scope cut or a deferral, not another round. Cut the
out-of-scope work, fail closed, defer the remainder to a tracked task with a
named test, or split the task -- and bring the choice to the operator.

The code review budget is one automated weft review plus at most one independent
read per change. Block only on CRITICAL findings, or HIGH security, isolation,
or data-loss findings on the increment's real user path; record a disposition
for everything else -- fixed, refuted with evidence, or deferred to a backlog
task with a named test. Never run review rounds past the budget. If a blocker
remains after the budgeted rounds, stop and put a scope decision (cut, fail
closed, defer or split) to the operator. On weft-local an operator can submit audited deferrals
for eligible HIGH findings across reviewers. Fix non-deferrable findings.

## Managed design escalations

In the stock workflow, the runner parks the task on the fifth rejected design
review or after two consecutive reviews with the same set of identifiable
findings. The question identifies the reviewed design, the round count and the
open findings. An approval at the limit can proceed.

In the unified model, an engine escalation is a decision request whose
subject is the parked run (`subject_kind=run`). The engine supplies the
choices. Do not file a second project request. A parked run is a pending
decision request with its options:

```
{{invoke "decisions" "list" "view" "\"requests\"" "state" "\"pending\"" "project_id" "\"<project_id>\"" "task_id" "\"<task_id>\""}}
```

Answer it with `{{invoke "decisions" "answer"}}`, using the request ID and the
key of an option whose effect is `redirected`:

```
{{invoke "decisions" "answer" "request_id" "\"<request_id>\"" "option" "\"<option_key>\"" "note" "\"<answer>\"" "decided_by" "human"}}
```

That resumes the task from where it parked: the retained lease head, at the
interrupted stage, with the answer in the engine's context. No manual redispatch
is needed. A run parked ad hoc resumes on its ad hoc placement, or on a pool
worker with `--placement pool`. A run that did not negotiate continuation
reports `unavailable` and keeps the existing hand-off: its answer is recorded
and the task and queue are left unchanged, and the deprecated aliases `tasks
list_escalations`, `worker escalations` and `tasks resolve_escalation` still
reach the existing local inbox. If the parked branch is gone, the answer is
refused with a typed recovery error and no fresh run starts.

Inspect the referenced revision and open findings in the owning project.
For the current commands, see “Inspecting and resolving escalations” in
`{{invoke "docs" "get" "topic" "task-lifecycle"}}`. A redispatch needs a legal
entry and current approval for implementation. To restart design in the
stock workflow, open a fresh design-required task and carry over the
decision and artifact reference.

## Processing Escalations

For a project question, search knowledge first. Use short domain terms.
Search matches case-insensitive substrings and ranks by distinct-term
coverage, title hits and recency. If nothing matches, try a known
positive-control query and allow for projection delay.

```
{{invoke "knowledge" "search" "project_id" "\"<project_id>\"" "query" "\"<domain terms>\""}}
```

Apply an existing decision if it resolves the issue. Otherwise, use the
active provider that serves decisions to file the question and recommendation
together. Give each option a distinct key and a descriptive label.

```
{{invoke "decisions" "request" "project_id" "\"<project_id>\"" "question" "\"How should we reduce scope? I recommend splitting to keep the release reviewable.\"" "options" "[{\"key\":\"split\",\"label\":\"Split the release\"},{\"key\":\"defer\",\"label\":\"Defer the change\"}]"}}
```

Save the `request_id` and continue unblocked work. Await the request or
find its ID in the request list. Specify `state=all` because the default
shows only pending requests.

```
{{invoke "decisions" "await" "request_id" "\"<request_id>\""}}
{{invoke "decisions" "list" "view" "requests" "project_id" "\"<project_id>\"" "state" "all"}}
```

Only the operator answers. For example, to choose the first option:

```
{{invoke "decisions" "answer" "request_id" "\"<request_id>\"" "option" "split" "decided_by" "human"}}
```

A timed-out wait leaves the question `pending`. A `cancelled` request
creates no knowledge record and grants no approval. Apply the choice
only when the request is `answered`.

When the serving provider records the answer in knowledge (weft-local does so
automatically), read it back with `{{invoke "knowledge" "get" "decision_id" "\"<answer.knowledge_decision_id>\""}}`
and cite that ID. Search can lag. Never substitute `results[0]` or file a
duplicate after an empty search. A rising result count is not proof the record is yours.
An ambiguous submission must be reconciled before any retry using the request list.

**Important:** The knowledge base is exclusively for human/oracle decisions -- answers to questions that only the human can resolve (requirements, priorities, trade-off preferences, scope boundaries). Agents must never write their own conclusions to the KB. Agent decisions go in `.md` files in the repository (see "Recording Agent Decisions" below).

### Which escalations the coordinator clears

Escalations fall into two categories. A **mechanical** escalation is one whose
cause the coordinator can see and fix directly, such as a verification-cache
refusal caused by a full host Go cache. The coordinator clears it. Everything
else goes to the operator: architectural or design questions, conflicts with
the work or with the knowledge base, and ambiguity in the intent or
requirements. If the cause is not clearly mechanical, treat it as an operator
decision and file it as above.

Clearing a mechanical escalation does not waive any approval the fix itself
needs; use whatever authorized action owns that fix. Follow each provider's
documented clearing path rather than inventing one. For weft-local, the clearing
path is in `task-lifecycle.md`, § "Inspecting and resolving escalations"
(`{{invoke "docs" "get" "topic" "task-lifecycle"}}`): redispatch through the
daemon while the escalation is still pending; do not resolve it first. Other
providers document their own clearing path.

A clearing record must name the coordinator as the actor, never the operator.
If a provider's clearing record cannot yet show an agent actor — for example,
because it stores the account user ID as `resolved_by` and marks the answer as
decided by a human — note that provider limitation in the release record
whenever a coordinator clears an escalation there.

### Only decisions that outlive the release belong in the knowledge base

Record a human decision only if someone would need it after the release ships.
Decisions that belong are lasting: policies, contracts, scope boundaries, and
lasting design choices. One-off approvals do not belong: allow one more review
or run, merge this commit, add this task to a release, cancel this task. They
answer the moment, expire with the release, and would later read as standing
policy.

Put one-off approvals in the audited approver and reason fields of the action,
or in a progress note on the task or release. Leave one-off terms out of an
entry that records a lasting decision: record the lasting decision on its own,
not the temporary exception granted under it.

Use a decision request for an unresolved decision that outlives the release.
When the operator answers a request, weft-local records the choice in knowledge
automatically, so the answer becomes the project's standing record. Do not use a
decision request for a one-off approval; answering it would place an expiring
permission in knowledge. Record a one-off approval in the audited approver and
reason fields of the action, or in a progress note on the task or release.

## Recording Agent Decisions

Agents make many technical decisions during implementation (library choices, algorithm selection, error handling strategy, API design). These are **not** oracle decisions -- they are implementation artifacts.

Record agent decisions in `.md` files in the repository:

- **Design rationale**: in the design document via `{{invoke "designs" "create"}}` (stored in DB, versioned through review)
- **Implementation decisions**: in a `DECISIONS.md` or `AGENTS.md` file alongside the code they affect
- **Architecture notes**: in `docs/` as design documents

This keeps agent decisions version-controlled, code-reviewable, and co-located with the code they describe. The knowledge base stays clean for the decisions that matter most: human requirements and constraints that cannot be derived from the codebase.

Follow the modular documentation convention: concise `AGENTS.md` files at each directory level (loaded automatically, under ~200 lines) link to detailed `.md` files read on demand. If the repository already uses `CLAUDE.md` files, keep that convention rather than mixing the two — a `CLAUDE.md` on the path makes Claude Code ignore every `AGENTS.md`. Instruct agents to get human approval before creating or modifying any `AGENTS.md` file — these are project configuration owned by the human. Agents may freely create other `.md` files.

## Walking Skeleton Enforcement

Agents working on walking skeleton releases must implement only the minimal end-to-end path:

**Acceptable**: Minimal functionality proving the architecture works, real database and API calls, basic error handling, simple data flow.

**Not acceptable**: Performance optimizations, advanced error handling, UI polish, additional features not in the task, complex business logic beyond the minimum viable.

If an agent starts implementing beyond the task scope, stop it immediately and redirect.

## Completion Verification Checklist

For release work, the implementer prepares evidence and the coordinator verifies it using these steps. For a project-only task, use the shorter handoff above.

1. **Run every acceptance criterion command** -- all must pass. Read each AC line-by-line from the task description and verify it objectively. "Close enough" is not done.
2. **Run unit and integration tests for affected packages** -- `go test ./path/to/package/...` must exit zero. Run with `-race` when concurrency is involved.
3. **Verify the required implementation is present** -- inspect changed branches and exercise behavior that a placeholder would fail. Marker searches are cues: classify matches and distinguish no matches from a search error. An empty search is not proof of no stubs; use the acceptance-criteria topic for the method.
4. **Verify the delivered result** -- for an authorized manual release handoff, check the working tree and the published branch tip required by the project. For a managed run, confirm the worker's retained result and reported commit.
5. **Hand off for the release-scoped review** -- report the branch tip and the changed-file list in your completion summary. The coordinator runs the release-scoped `{{invoke "code" "review"}}` on the applicable release file set and returns findings. Address all CRITICAL findings before the coordinator's next pass.
6. **Coordinator updates task status after verification** -- for native subagent work, call `{{invoke "tasks" "complete" "task_id" "\"<id>\"" "agent_id" "\"<agent_id>\"" "summary" "\"...\""}}`. The task is not done until the database says it is done. Managed workflows report their own terminal status; do not complete them manually.
7. **If part of a release, verify the release task count matches expectations** -- call `{{invoke "tasks" "list" "project_id" "\"<project_id>\"" "release_id" "<id>"}}` and follow `has_more`, advancing `offset` by the actual number of rows returned each time. Compare the full set of task IDs with the expected release membership.
8. **Capture all deferred work as tasks** -- if any work was explicitly deferred, descoped, or left as a known gap during this task, create a task for it in the appropriate release with a dependency link. Deferred work that is not captured as a task is lost work. Search your conversation for phrases like "deferred", "left for later", "out of scope but needed", "not yet wired", "will need to". Each match must either be resolved or have a corresponding task.

### Ground Truth Principle

Agent self-reports are context only, not ground truth. The database status (`{{invoke "tasks" "get" "id" "\"<task_id>\""}}`) is the source of truth for whether a task is complete. Verification commands provide evidence only for what they actually observe; a task status alone does not prove the implementation meets its acceptance criteria. Never accept "it works" without running the commands yourself. If an agent claims completion but the database status is not `completed`, the task is not done.

### Poison Task Detection

If 3 or more distinct agents fail the same task, follow Processing Escalations above for the operator decision. This is the CrashLoopBackOff pattern -- the task specification is likely underdetermined, the acceptance criteria are ambiguous, or an external dependency is blocking progress. Do not keep spawning agents on a poison task. Instead, escalate with the full attempt history so the human can revise the task spec, increase the attempt budget, or mark the task as blocked.

## Completion Verification Protocol

When an agent reports a task is done, the coordinator verifies independently:

1. **Check database status** -- call `{{invoke "tasks" "get" "id" "\"<task_id>\""}}` and confirm the assigned task and its latest progress. A native subagent handoff normally awaits coordinator completion; managed work must reach its terminal state through the worker
2. **Check acceptance criteria** -- run the AC commands from the task description yourself
3. **Check for stubs** -- verify no `not yet implemented` or `TODO` markers in the delivered code
4. **Check tests pass** -- run the test suite for affected packages
5. **Check the release-scoped review** -- if the task is part of a release, confirm a release-scoped review covers the task's merged work. Run that review over the release's merged-PR-derived file set at the deploy commit (see **Code Review Ownership** above). On weft-local check every required result and resolve every reviewer’s blockers, using audited deferrals only for eligible HIGH findings.

Only accept the task when the applicable checks pass. For a native subagent handoff, the coordinator now completes the task using the claiming agent ID and a summary of the independently verified evidence:

```
{{invoke "tasks" "complete" "task_id" "\"<task_id>\"" "agent_id" "\"<agent_id>\"" "summary" "\"Verified by coordinator: <summary of work>\""}}
```

## Empirical Findings (Release 15007)

These findings from 97 days of production agent usage established the empirical basis for mandatory supervision.

### Unsupervised Agent Failure Rates

- **40% of unsupervised agents** implemented features beyond requirements (scope creep)
- **60% of agents** skipped mandatory code review before completion
- **80% of agents** made poor architectural decisions without expert consultation
- **30% of tasks** required significant rework due to scope creep
- **Human review time increased 3x** due to preventable issues

### Post-Supervision Results

- **95% compliance** with walking skeleton principles
- **80% reduction** in critical issues found during human review
- **100% success rate** with tool-guided architectural decisions
- **50% faster human review** due to proper preparation

### ROI of Supervision

- **Investment**: ~30% overhead (10% monitoring + 5% consultation + 15% mandatory review)
- **Returns**: 80% reduction in rework, 95% reduction in scope creep, 50% faster delivery
- **Net ROI**: ~300% -- supervision pays for itself 3x over through quality improvements

### Case Studies

**Success**: Agent implementing authentication with supervision template. Used thinkdeep for security architecture, mandatory code review. Perfect scope adherence, no rework, 2-day delivery.

**Failure**: Agent spawned without supervision for payment integration walking skeleton. Implemented fraud detection, webhooks, refunds (all out of scope). 5 days of rework to reduce to walking skeleton scope.

**Intervention**: Agent at 68% compliance with inconsistent tool usage. Coaching for 3 tasks improved compliance to 89%, became reliable contributor.

For the formal theory behind these findings, see `docs/research/gate-analysis-applied.md`.

## Coordinator Responsibilities

**Never bypass the design stage for tasks that reference existing code.** Tasks whose descriptions contain "port", "migrate", "adapt", "match", "based on", or "follow the pattern of" must go through design review. The design is where the agent enumerates source artifacts and the constraints they impose. Without it, the agent will implement from the description alone, which compresses away critical constraints. Code review cannot catch this — it reviews code quality, not whether the right code was written.

**Complete the design workflow before moving past `needs_design`.** For
weft-local, `force=true` can bypass checks on a task status write. The review
action has no force switch and checks for references to matching project
decisions. Other providers define overrides per action.

**Flip the parent release to `in_progress` before dispatching agents.** The `release_in_progress` precondition blocks every implementation handoff (`todo -> claimed`, `ready_for_implementation -> claimed`, `claimed -> in_progress`) when the release is still `planned`. See "Coordinator Setup" at the top of this skill. The check is structural, not advisory — agents will fail to claim tasks until the release is deliberately moved.

## Self-Service vs Spawning

Not every task needs an agent. Do the work yourself when:

- The task is verification-only (checking files, running tests, marking complete)
- The task takes less than 10 minutes
- The task is a simple database operation or status correction

Spawn an agent when:

- The task requires real implementation (writing code, creating tests)
- The task will take more than 30 minutes
- The task requires deep analysis or design work

**Overhead estimate**: spawning + monitoring + verification takes 25-50 minutes. If the task itself takes less than that, do it yourself.
