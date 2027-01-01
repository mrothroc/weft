---
name: deploy-ceremony
description: >-
  Use when deploying, shipping, or promoting a weft release to
  deployed. Triggers on phrases like "deploy the release", "ship
  this", "promote to deployed", "release is ready to deploy", or any
  phase-7 request to run the release deploy ceremony and gate. Also
  use when responding to any affirmation or directive that initiates
  a new deploy cycle — short replies like "go", "go for it", "do it",
  "ship it", "proceed", "yes please", "deploy it" mid-conversation
  are still fresh deploy ceremonies and must trigger this skill, and
  must re-create the tracked checklist items for the new release.
---

# Deploy Ceremony

Use this skill when a release appears ready to move from completed
implementation to deployed status.

## In-flight deploy flows

If you've just deployed a previous release in this session and the
user asks to deploy the next one, that is STILL a fresh deploy
ceremony. Re-invoke this skill via the Skill tool AND re-create the
tracked checklist entries for the new release. Keep those
entries in whatever task or todo tool the current harness provides
(such as TodoWrite, or TaskCreate/TaskUpdate), or as a written
checklist in the conversation when the harness has none. Each entry
must record the release id and the deploy commit it covers, so no
entry is ever reused for another release or for a commit that has
moved. Do not trust prior context to substitute for the formal
invocation or for the per-check entries. The discipline lives in the
invocation and the checklist, not in remembered intent.

Long-running release trains make every deploy feel like "continuing
prior work" rather than "starting a new ceremony." That's the trap.
**Skipping the code review on release artifacts is the most
common failure mode of this skill.** The check is easy to handwave (`"the prior
review covered it"`, `"the artifacts are small"`, `"I'll review them
mentally"`). The user will catch you post-deploy. Run the check —
every release, every time.

The `release_shipped` gate enforces the scoped review during the deploy
transition. On weft-local the committed reviewer policy determines which
checks must pass at the deploy commit. Without `weft-review.yaml` a complete
static pass satisfies the code-review check. The operator
emergency hatch below is reserved for emergencies.

## Trigger Phrases

Invoke this skill for:

- "deploy the release"
- "ship this"
- "promote to deployed"
- "release is ready to deploy"
- "mark the release deployed"
- "phase 7 deploy"

## Read The Deploy Contract

Read the deploy contract first: run `weft docs get --topic release-deploy-ceremony`.
It covers the release lifecycle and the structural deploy gate.

The deploy gate is structural. If the doc conflicts with a shortcut,
the doc wins.

## Measure The Release Diff Before The First Review Call

When the active provider offers its own release review, run it and act on its
answer. Total diff size alone is never a reason to skip that review or to
request the audited bypass. Size goes to the operator only after the provider
itself refuses or returns INCOMPLETE.

Before the first release-scoped review call, measure the release diff (the
release's base ref to the deploy commit) with `git diff <base> HEAD | wc -c`
and the changed file count, and compare both with the limits named in your
review provider's most recent size report or refusal. Take that capacity from
the provider itself, for example from an INCOMPLETE result, which names the
files it covered and the ones it did not; never from a number copied into a
doc. One complete release review must cover the release.

**Size by the subset the provider actually reviews.** When the review
provider's release review selects and reports a subset of the release diff,
size the release by that reported subset and the provider's limits for it. The
whole-diff comparison remains for providers that review every file, including
weft-local's default static pass. Subset sizing helps only the release review:
each task's change review still covers its whole change, so a large task still
needs splitting. At planning time the subset is an estimate of the files
several tasks will touch, so related tasks are still grouped and a release of
unrelated tasks risks a full read.

If the cumulative diff exceeds the provider's limits, move unstarted tasks to a
follow-up release before crossing them, and bring the scope decision to the
operator up front, before spending any review calls. Follow Operator decisions
below. The operator can split the release or accept
the cost knowingly. Discovering it after a run of INCOMPLETE reviews
spends the cost without the decision (`weft docs get --topic release-planning`
§ "Release Size and Deploy-Review Cost").

## Pre-Deploy Checklist

**Create one tracked checklist entry per check below before running
ANY of them.** Keep the entries in whatever task or todo tool the
current harness provides (such as TodoWrite, or TaskCreate/TaskUpdate),
or as a written checklist in the conversation when the harness has
none. Mark each entry done only after running the listed command and
confirming the stated condition, and record in the entry:

- **the release id** — the release this check was run for;
- **the deploy commit** — the full SHA of the tree being deployed;
- **the command run** — the command itself and a reference to its
  result (a captured-output pointer, never "it passed");
- **the verdict** — the completed outcome, e.g. PASS, FAIL, or the
  named gap for a check that cannot be evaluated.

Mental scans of these checks are forbidden — every item is a tracked
entry with a tool call.

**Evidence recorded against an earlier commit is invalid.** If the
deploy commit changes — a new commit, a rebase, an amend, a re-merge —
every entry recorded against the old commit is invalid and must be
re-run against the new one before deploying. Re-point every entry at
the new commit and re-run every check; do not carry an old verdict
forward.

The checks:

1. **Choose the deploy commit and freeze merges.** Record the full SHA
   from the target checkout with `git rev-parse --verify HEAD` and freeze
   merges into the default branch until the deploy transition finishes.
   A review provider may refuse a root that is behind or diverged from the
   live default branch, or has a detached HEAD. A merge during the
   ceremony can leave the root behind and require a new review at the
   updated tip.

2. **Confirm release tasks are all completed.** Run:
   ```text
   tasks list project_id="<project_id>" filter.release_id="<release_id>"
   ```
   Read every page. While `has_more=true`, repeat the same query with
   `offset` advanced by the actual number of rows returned. A short page
   can still have more rows. Confirm every task has `status=completed`.

3. **Confirm worktree is clean.** Run in the repo root:
   ```text
   git status
   git worktree list
   ```
   Confirm: no modified, untracked, or staged files in the main
   worktree or any sibling worktree referenced by the release. If any
   `.claude/worktrees/agent-*` exist, run `git status` inside each.

4. **Confirm intended commits are pushed.** Run:
   ```text
   git status
   ```
   in each worktree. Confirm: branch reports "up to date with
   origin/...". No `ahead by N commits` lines.

5. **Run code review on the release artifacts.**

   Review the tree you intend to deploy. Run the review with `cwd` and
   `root` equal to that checkout, after making it current with its
   upstream: a review against a stale tree grades code that does not
   contain the change, finds nothing wrong, and returns a clean result.
   `root` must be absolute and within the project root or a configured
   `review_roots` entry.
   A freshness refusal identifies the ref the checkout must contain. If the
   review provider reports divergence, inspect the local-only commits before
   reconciling the checkout. Keep the provider's freshness checks enabled
   when collecting release evidence. If you disabled them to diagnose a
   refusal, re-enable them and obtain a fresh verdict before deploying.

   `code_files` and `guidance` are BOTH REQUIRED. Release-range semantics,
   commit attribution, and the deploy evidence the review provider requires
   belong to the active review and storage provider, not this generic skill.
   Follow the active provider's shipped ceremony skill when it provides one;
   that provider skill supersedes this procedure wherever they differ.

   First determine whether the active review provider supports a release
   review kind: run `weft code review --help` and check whether it lists
   `--review-kind` with a description that accepts `release`. When it does,
   use the release-kind command:
   ```text
   weft code review --review-kind release --release-id <id> \
     --root <absolute-deploy-root> \
     --code-files '["path/one.go","path/two.go"]' \
     --guidance "<what shipped + what the reviewer should scrutinize>"
   ```
   Do not pass `--base-ref` with the release kind. Follow the provider's
   ceremony skill for any window argument and for which paths to list.
   Otherwise, use the existing release-scoped command without
   `--review-kind`, shown below for weft-local.

   For weft-local, derive the file set from the release's merged pull
   requests, confirming the task appears in each PR's title or body, then diff
   those merged commits for changed paths. Include every changed path in the
   interval, including deletions, tests and staged copies. Add related
   callers. Do not rely only on commit-message task-id searches: squash
   subjects often omit an id recorded in the PR body.
   Review the change's related files together in one call. Run:
   ```text
   weft code review --project-id <p> --release-id <r> \
     --base-ref <commit before the release’s first PR> \
     --root <ABSOLUTE deploy root> \
     --code-files '["path/one.go","path/two.go","path/one_test.go"]' \
     --guidance "<what shipped + what the reviewer should scrutinize>"
   ```
   Over MCP the same review call is `code action=review project_id="<p>"
   release_id="<r>" base_ref="<pre-release commit>" root="<ABSOLUTE deploy root>" code_files=[...] guidance="..."`.
   Deploy through the CLI, as described below.

   At deploy, pass `--base-ref` even on a synchronized branch. On an
   unmerged branch weft-local derives the merge-base with the upstream,
   falling back to `origin/HEAD` when no upstream is configured. With no
   derivable base or an empty diff, it reviews the declared HEAD files.
   A reviewer that needs a diff should receive the explicit base.

   On weft-local the deterministic static check runs first. Read its checks,
   completion and limitations. Run the build and tests separately.
   Without `weft-review.yaml` a complete static pass suffices and no optional
   release attestation opens. To require independent review, commit the file
   with static first and require static plus `attest` or a command reviewer.
   The independent reviewer uses `weft code attest` with the pending input ID
   to complete a required attestation.

   The gate checks the latest attempt per reviewer, including optional reviewers
   with recorded attempts. HIGH/CRITICAL findings veto deployment even on an
   approval. Only eligible HIGH findings allow audited deferral. Missing required
   evidence, an incomplete attempt or a commit mismatch refuses deployment.
   Version 1 evidence is historical. On `release_review_required`, rerun the
   complete review at the deploy commit. Use the transition below with no bypass flags.

   Measure first: `git diff <base> <deploy HEAD> | wc -c`. A release review
   is one request unless the provider documents server-side splitting; a diff
   beyond the provider's limit comes back INCOMPLETE or refused as too large,
   and no re-run fixes that.

   For an installed agentic review provider, batching preserves cross-file
   findings. Split into themed groups only after a real timeout, iteration
   cap or request-size refusal; keep interacting changed files together and
   read every verdict. A timeout without a verdict is incomplete, not a pass.
   Group approvals alone do not certify the complete release: obtain one
   complete set of required release results, or escalate instead of deploying.
   When even the full, correctly formed review cannot cover the release in
   one call, that is a release-size problem. Follow Operator decisions
   with the INCOMPLETE result and its covered and uncovered files. The
   audited bypass below is the operator's decision, not yours. Size the
   next releases smaller (`plan-breakdown` § "Size Each Release For One
   Review").

   **Keep `--guidance` short:** say what shipped and what the reviewer
   should scrutinize. Put release history, prior review IDs and narrative
   in the release or design record and cite it. Every byte of guidance is
   context the reviewer spends before it reads a file.
   Use `code-review-burndown` within its review budget. Record a
   disposition for each finding, and have the operator submit eligible
   blocking deferrals with the deploy transition.

   **Read both verdicts.** Top-level `outcome` and the embedded
   `review.overall_assessment` can disagree; treat the stricter as
   authoritative. **And verify findings before acting** — line numbers
   are frequently wrong. Check the substance at the named symbol rather
   than the named line: a review in this repo cited three findings whose
   line numbers were all wrong, two of which were refuted outright while
   the third was real at a different location. Stopping at "the lines
   don't match" would have shipped a genuine silent-data-loss bug.

6. **Run test verification on the affected suites.** First find the test
   command this repository declares. Read the repository's contributing or
   agent docs, or its build file, and use the command they name. Do not
   assume a command; a tool this repository does not configure is not a
   verdict. For a make-based repository, `make test` is one example:
   inspect the target before running it:
   ```text
   grep -nE '^test:' Makefile
   ```
   An absent target is the defect; it is not permission to improvise a
   different command and call the check complete.

   This contrast was measured in a real repository:
   ```text
   $ grep -nE '^test:' Makefile
   (no output, rc=1)
   $ make test
   make: Nothing to be done for `test'.                      EXIT 0
   $ make nosuchtarget
   make: *** No rule to make target `nosuchtarget'.  Stop.   EXIT 2
   ```
   When a `test:` target existed but was not declared `.PHONY`, the
   measured result was another silent green:
   ```text
   make: `test' is up to date.                               EXIT 0
   ```
   A make target whose name matches a file or directory in the repo
   root and is not declared `.PHONY` is considered up to date. Its
   recipe is skipped and make exits 0.

   Capture the complete run directly to a log file, and put the exit
   status somewhere a later pipeline cannot overwrite, using the command
   you found:
   ```text
   <test command> > /tmp/test.log 2>&1; echo $? > /tmp/test.rc
   ```
   Read the verdict from those two files. Do not pipe the run through a
   tail (for example, `make test | tail` reports tail's exit code, not the
   test command's). From the log, record packages run,
   tests executed, failures, and skips. An exit code cannot distinguish
   "the suite passed" from "the suite did not run"; that is the defect.
   A two-line log for a repo with thousands of source files is the tell,
   and it was visible only because someone characterised the green
   instead of accepting it.

   If the command executed nothing, this check fails. Inability to
   evaluate the result is not a pass. If anything fails, run
   `test-verification-burndown` until green.

7. **Locate the deployment notes, tag, or changelog entry.** Either
   confirm an existing release note in the release record or write a
   minimal one now. The note must name the deployed commit.

8. **Is the project's build/CI green on the exact deployed commit?**
   Create a separate tracked checklist entry for this question and
   answer it with commands and captured output, using the commit named
   in the deploy note. A completed CI verdict on the deployed commit is
   required before the release is marked deployed, and "not failing"
   never substitutes for a completed verdict. The rules live in one
   place: run
   `weft docs get --topic release-deploy-ceremony` and follow
   § Build/CI verdict on the deployed commit. It covers discovering the
   project's CI without assuming a system, binding the query to the full
   SHA rather than a branch, the four outcomes and which of them refuse,
   and what to record when no CI is configured. Do not mark the release
   deployed while that section says to refuse.

   **Limits:** this skill is guidance, not runtime enforcement;
   `release_shipped` does not read this checklist. Use the separate
   `deploy-verification` skill for evidence from the deployed
   environment.

9. Before deploying, check for pending decisions about this release with `weft decisions list --view requests --state pending --project-id <pid> --summary`. Review relevance with the operator and defer blocked work.

Do not skip any item. Do not deploy before all tracked checklist
entries are checked off with their command output captured.

## Trigger The Transition

Run:

```text
cd <target-repo checkout>
weft releases update --release-id <release_id> --status deployed
```

### Audited deferrals

Across all reviewers at the deploy commit, copy the
finding reference from the deploy refusal for each eligible HIGH. Link
an open backlog task in the same project and outside the deploy release.
Name the regression test in the task's acceptance criteria. The task can
own writing the test. Record a reason for each deferral.

The authorizing operator submits all eligible blockers together from the
target checkout.

```sh
weft releases update --release-id '<release-id>' --status deployed \
  --operator '<identity>' \
  --code-review-deferrals '[{"finding":"<finding-ref>","task_id":"<backlog-task-id>","named_test":"TestDeferredBehavior","reason":"<why this can ship before the follow-up>"}]'
```

CRITICAL and HIGH security, isolation, or data-loss findings always block
this path. An unfamiliar HIGH category also requires resolution. After
a new review, use the current references from its gate refusal. The gate
checks the linked task and test name and records each accepted deferral
in the same transaction as the release status change. If the audit cannot
be saved, resolve the storage error and retry from the target checkout.

### Operator emergency hatch

This is separate from the normal path above. When an operator explicitly
authorizes the audited code-review bypass,
run the complete typed CLI command from that same target checkout:

```text
weft releases update --release-id <id> --status deployed --allow-skip-code-review --operator <identity> --bypass-reason '<reason>'
```

Do not replace it with bare `force=true`; the gate rejects bare force.

The `release_shipped` gate runs during this transition. Treat gate
output as authoritative. This is the one ceremony step that must NOT
go through the MCP daemon because the gate reads the calling process's
cwd and fails closed when it does not match the release's `repo:`
label. After a `make install`, a `daemon_stale` error means use the
CLI for this transition, not reconnect and retry over MCP.

## Gate Burndown

If the deploy gate blocks, use the reported remedy before retrying
the transition.

- **Dirty worktree** → run `git status`, commit or discard each
  change, then retry.
- **Unpushed commits** → run `git push` on the named branch, then
  retry.
- **Unresolved target repo / wrong cwd** → re-run the CLI from a
  checkout whose directory name matches the release's `repo:` label,
  or add the missing `repo:<name>` label. Do not use `force=true`.
- **Tasks not completed** → run `tasks complete` for each, with
  evidence summary, then retry.
- **Stale claimed tasks** → run `tasks release` or `tasks complete`
  with rationale, then retry.
- **Missing, incomplete or stale review evidence** → run
  the scoped review again at the deploy commit with `--project-id`,
  `--release-id`, `--base-ref`, `--root`, `--code-files` and `--guidance`.
  Fix findings and re-run the complete roster before retrying deployment.
- **Invalid deferral** → use the current finding reference, link an open
  backlog task, or add the exact test name to the task criteria as directed.
  Fix findings that cannot be deferred and obtain a fresh scoped review.
- **Missing test evidence** → run the repo's confirmed test command and
  record packages run, tests executed, failures, and skips; fix failures,
  then retry.

Repeat until the transition succeeds or a blocker requires human
input.

Do not run `force=true` to bypass the deploy gate. As of v7.6 the
gate refuses bare `force=true` with `GATE_BLOCKED`; the operator
must pass `allow_skip_code_review=true` together with `operator`
and `bypass_reason` so the bypass is intentional and audit-logged.
Reserve the explicit skip flag for emergencies — file a follow-up
task to backfill the review.

## Operator decisions

If a deploy blocker requires a human decision, run:

```text
knowledge action=search project_id="<project_id>" query="<deploy ambiguity>"
```

In Claude Code, prefix each command with `python3 -I "${CLAUDE_SKILL_DIR}/../../hooks/weft-ask.py"`.

If knowledge leaves the question open, run `ask <pid> "<question and recommendation>" "<option>" "<option>"` before asking in chat. Continue unblocked work. Run `check <pid>` when you resume work on that question.

Never answer a reminder yourself. If the operator answers another way, settle your own request by ID. Run `record <pid>`, then repeat with `--settle <id> "<operator’s exact words>"` or `--keep <id>` for each pending request. Never record that answer twice.

If the helper is unavailable before filing, use
`weft decisions request --project-id <pid> --question "<question and recommendation>" --options '<JSON array>'`.
Supply the options in order as `{"key":"…","label":"…"}` objects with
distinct keys and descriptive labels, including
`{"key":"record","label":"Other — supply a note"}` for a free-text reply.

For manual checks, keep the `request_id` and use
`weft decisions await --request-id <id> --timeout-seconds 0` or find that ID with
`weft decisions list --view requests --project-id <pid> --state all`.
A timeout leaves the request `pending`. A `cancelled` request grants no approval.
The operator answers with `weft decisions answer --request-id <id> --option <key> --decided-by human`.
Never write agent conclusions to the KB. See `weft docs get --topic agent-supervision` § "Only decisions that outlive the release belong in the knowledge base" for the record test, when to use a request, and where one-off approvals go instead.

When `answered`, weft-local automatically records the human decision in knowledge.
Read it back with `knowledge action=get decision_id="<answer.knowledge_decision_id>"`
and cite that ID, never `results[0]`. Search can lag. Never repeat a request
because a later search came back empty. An ambiguous submission must be reconciled
before any retry using the request list. A rising search count is
not proof the record is yours.

Then apply the decision and retry or defer the deploy.

## Document The Deploy

Write or update the deploy record per project convention:

- tag or release version,
- changelog entry or release notes,
- deployed commit,
- relevant gate evidence,
- known follow-up items.

If the project has no convention, write a minimal release note
directly in the release record via `releases action=update
description="..."`.

## Completion Rule

This phase is complete only when:

1. `releases action=get id="<release_id>"` reports `status=deployed`.
2. The deploy gate passed without `force=true`.
3. The deploy is documented per the section above.

Run `releases action=get` to confirm before declaring done.
