# Release Deploy Ceremony

The contract for promoting a release from completed implementation to
`deployed`: the release lifecycle, the structural `release_shipped` gate, and
where the gate runs. Read this before running a deploy ceremony.

## First step: choose the deploy commit and freeze merges

Choose and record the deploy commit, then freeze merges into the default branch
until the deploy transition finishes. A review provider may refuse a root that
is behind or diverged from the live default branch, or has a detached HEAD.
A merge during the ceremony can leave the review root behind and require a new
review at the updated tip.

## Release lifecycle model

Release status is deliberate workflow state. It is advanced by an operator, or
by an agent-driven runner where the active workflow binding allows that
execution path. Task activity does not derive and store a new release status —
"release activity" is a read-only query over related tasks, status logs, and
work evidence, not a separate stored state, and it never auto-advances the
release.

The lifecycle is:

1. `planned`
2. Operator triggers `planned -> in_progress`; the plan-review gate runs.
3. `in_progress`
4. Operator triggers `in_progress -> deployed`; the `release_shipped` gate runs.
5. `deployed`

The only intentional cross-entity coupling is read-only: a task's
implementation-handoff precondition may ask whether its release is
`in_progress` before allowing the task to be claimed for implementation.

## The `release_shipped` gate

Flipping a release from `in_progress` to `deployed` runs the `release_shipped`
gate. The gate refuses the flip until worktree evidence matches the promise,
verifying three properties against the release's resolved target worktree:

1. **All tasks completed — except `cancelled`, which is EXCLUDED.** Any task
   still `todo`, `in_progress`, `claimed`, `blocked`, or `needs_design` is a
   critical violation. A `cancelled` task is terminal-but-not-completed and is
   removed from the completeness basis entirely, so it neither blocks the
   deploy nor counts against it. This is deliberate: counting a cancelled task
   as incomplete would false-positive the gate, and its disposition evidence
   belongs in the cancellation record rather than a completion summary. The
   rule is enforced in `buildReleaseDeployEvidence` (weft-local
   `embeddedstorage/storage_handler_release_transitions.go`). **Do not delete or relocate a
   cancelled task to "clear" the gate** — it was never blocking. If the gate
   does refuse, read the violation: it names the offending tasks.
2. **Every referenced worktree is clean.** Uncommitted files are a critical
   violation. Cleanliness is `git status --porcelain` with no flags, counted as
   non-empty lines (`gitstate.IsClean` is `UncommittedFiles == 0`), so
   **untracked files count as dirty** and a stray build artifact blocks the
   deploy. **Gitignored files do NOT count** — porcelain omits them — which
   cuts both ways: ignored scratch output will not block a deploy, but it is
   also invisible to this check even when it breaks other tooling.
3. **Every referenced worktree is pushed.** `gitstate.IsPushed` requires all
   three of: an upstream configured, `Ahead == 0`, and `Behind == 0`. So a
   branch that is merely **behind** its upstream fails too, not just one with
   unpushed commits — pull before deploying. A branch with no upstream at all
   fails regardless of its contents.

The gate resolves the release's target repository from its labels and requires
exactly one matching worktree. An unresolvable target repository — no `repo:`
label, an unavailable cwd, a cwd outside any git worktree, or a cwd whose
directory name does not match the label — is a critical `operability`
violation. A release with no `repo:` label cannot be deployed until one is
added. The gate never evaluates `git_state` against an unrelated tree.

On weft-local the gate requires release evidence bound to this commit and root.
Without `weft-review.yaml` a complete static pass satisfies the code-review
check. No optional release attestation opens. To opt into independent review,
commit `weft-review.yaml` at the repository root. Put static first and require
static plus at least one independent reviewer. A file requiring only static
is invalid. For example, to require an attestation, use

```yaml
version: 1
reviewers:
  - {id: static, kind: static}
  - {id: attest, kind: attest}
required: [static, attest]
```

For an external command, declare a reviewer of kind `command` and include its
ID in `required`. Put commands before any attestation. Install and configure
the command provider on the review machine before starting.
The operator emergency hatch has a separate command. Bare `force=true` is rejected.

### Normal weft-local path: scoped review, then deploy

The bundled plugin advertises `review:code`; no additional plugin is required.
From a clean committed tree in the target checkout, run one release-scoped
review of the complete related file set at the commit being deployed:

```sh
weft code review --project-id <p> --release-id <r> \
  --base-ref <commit just before the release's first PR> \
  --code-files '["path/one.go","path/two.go","path/one_test.go"]' \
  --root <ABSOLUTE deploy root> --guidance '<what shipped and what to check>'
```

At deploy, pass `--base-ref` explicitly. Use the commit before the release’s
first PR. The base must be an ancestor of `HEAD`. Include every changed path,
including deletions, and name any overlapping release in `--guidance`.
On an unmerged branch weft-local derives the merge-base with the upstream
when the base is omitted. Without an upstream it tries `origin/HEAD`.
If no base can be derived or the diff is empty, it reviews the declared files
at HEAD. This can supply file evidence without giving a reviewer a change diff.

If the result is `pending_attestation`, give the independent reviewer the
returned `input_id` and the full scope. After reviewing it, an approving human
completes the required slot with `{{invoke "code" "attest"}}` from the same checkout.

```sh
weft code attest --project-id "$project" --release-id "$release" \
  --input-id "$input_id" --reviewer-id "$reviewer" --reviewer-kind human \
  --disposition approved --summary "$judgment"
```

Check the reviewer results with `{{invoke "releases" "get"}}`. Once all required
checks pass, deploy from the checkout.

```sh
weft releases update --release-id <r> --status deployed
```

The normal path has no bypass flags. Supply an in-progress release belonging
to the project and the absolute root of its resolved target repository. The
coordinator owns this single review and declares the complete related files.

The first step on weft-local is a deterministic static check of those declared files,
including file integrity, selected secret/pattern heuristics, Go syntax,
companion-test presence and function length. It does not run compilation or
tests, perform an LLM review, or establish semantic correctness or coverage of
omitted files. Use your project's full gate on the exact deploy commit for the build verdict.

The static check reports `review_scope: structural` and
`content_evaluated: false`. Read its completion and limitations. The scoreless public result
summarizes the review. The gate checks stored version 2 evidence for the latest
attempt per reviewer. A new attempt supersedes that reviewer’s previous result
even if it is unfinished. Missing required evidence, invalid or unfinished
attempts and mismatched scopes block deployment. Version 1 evidence is
historical. On `release_review_required`, rerun the complete release review
at the deploy commit.

The gate validates recorded optional reviews too. A HIGH or CRITICAL finding
from any reviewer vetoes deployment even if that reviewer approved. Only
eligible HIGH findings allow audited deferral. Fix all other blockers, commit
the fixes and rerun the full review. A rejection or missing verdict cannot be
deferred.

### Audited deferrals

Across all complete reviewer results, copy each eligible HIGH's finding
reference from the deploy refusal. Link an open task in the same project's
backlog outside the deploying release. The task's acceptance criteria must
name the exact regression test, which may be part of the follow-up work.

```sh
weft releases update --release-id '<release-id>' --status deployed \
  --operator '<identity>' \
  --code-review-deferrals '[{"finding":"<finding-ref>","task_id":"<backlog-task-id>","named_test":"TestDeferredBehavior","reason":"<why this can ship before the follow-up>"}]'
```

Supply one disposition for every blocker. CRITICAL findings and HIGH findings
categorized as security, isolation, or data loss always block this path.
An unknown reference or unfamiliar HIGH category refuses. A newer attempt
invalidates that reviewer’s old references, even at the same commit. The local store
records the finding, task, test, operator, reason, review, commit, and time
in the transaction that changes the release status. A task lookup, criteria
read, or audit write error blocks deployment.

### Operator emergency hatch

The hatch is separate from the normal weft-local path above.

**Invoke the hatch from the CLI, in the same checkout that satisfies the cwd
rule above:**

```sh
weft releases update --release-id <id> --status deployed \
  --allow-skip-code-review \
  --operator "<who authorised it>" \
  --bypass-reason "<why, in enough detail to audit later>"
```

The gate then reports the bypass as an `info/code_review_bypass` violation
naming the operator and reason, and permits the transition, rather than
refusing.

⛔ **`--operator` and `--bypass-reason` are not optional decoration.** The point
of the hatch is that a deliberate bypass is attributable and auditable. A
bypass with no name and no reason is indistinguishable from the untracked
alternatives it exists to replace.

⚠️ **On an older host, `--help` is not evidence that a flag is missing.** Until
2026-09-24 `weft <tool> <action> --help` rendered a command tree built from the
*bundled* plugin's schemas alone. `Execute()` pre-registers that tree before
Cobra resolves the command path, and the live re-registration from the active
plugin's catalog was skipped whenever help was requested — so every flag the
higher-precedence installed plugin contributed was registered and callable but
invisible in help, and, in the other direction, help advertised bundled-only
flags the live command refuses. Measured across the shipped catalog on
2026-09-24, **32 tool/action pairs disagreed with their own help**.

That is what made the audited bypass look unreachable: `weft releases update
--help` did not list `--allow-skip-code-review`, while the cwd rule above means
only the CLI can satisfy the gate.

To ask an older host what a command really accepts, use
`weft __complete <tool> <action> --`, which resolves the live tree. If it lists
a flag that `--help` omits, the flag works — upgrade the host rather than
reaching for an untracked workaround.

Never edit release rows or reorder partial reviews to clear a blocker. The
latest attempt replaces only its own reviewer’s evidence. No ordering of
partial results establishes complete coverage.

## target-repo / cwd-aware convention

In weft OSS, the bundled `weft-local` storage plugin resolves the target using
`plugins/weft-local/internal/gates/targetrepo.go`. Set `repo:<name>` on the
release to the basename of the checkout you will deploy from. Only a nonblank
`repo:` label names the target. A `scope:` label is a work area, such as
`scope:runtime`, and is never read as a repository. A release without a usable
`repo:` label is refused, and the refusal tells you to add `repo:<name>`.
Release code review applies the same rule to its `--root`.

The `weft-local` gate requires exactly one resolved target worktree, including
for documentation-only releases. Missing or mismatched worktree evidence
blocks the transition. If the gate cannot find a usable target label, add
`repo:<name>` and retry from the matching checkout.

A separate storage plugin applies historical aliases when matching the selected
target to a checkout basename. Its resolver is `internal/releasegate/targetrepo.go`
in that plugin's own repository.

## Where the gate runs, and how to trigger it

**The CLI, run from inside the target repository's checkout, is the canonical
and only supported surface for the `in_progress -> deployed` transition.** The
gate executes inside the storage plugin process and reads that process's cwd as
its worktree evidence. A daemon-hosted MCP tool call carries the daemon's cwd,
not the operator's, so it presents evidence about the wrong tree; the gate
refuses instead of evaluating that tree. This is the one weft operation where
the CLI beats the daemon. MCP remains the normal surface for every other weft
operation. That deliberate asymmetry makes this deploy trap easy to miss.

After a host `make install`, a running MCP daemon is older than the binary on
disk. It hard-fails tool calls with the structured error code `daemon_stale`
and the recovery action "fully exit and relaunch your MCP client." A `/mcp`
reconnect is not enough: the daemon process must die and respawn. In practice,
that failure can silently push operators to the CLI for deploy anyway. Do not
rely on that accident; use the CLI deliberately.

One additional consequence:

- **A change to the gate's own logic requires reinstalling the plugin** to take
  effect locally — the running gate is the installed plugin binary. Merging the
  source change alone does not update the local gate until the plugin is
  reinstalled.

**Operator workflow:**

1. **Verify completion.** Confirm all release tasks are completed
   (`weft releases get --release-id <id>`).
2. **Confirm worktree state** in the target-repo checkout: `git status` reports
   nothing uncommitted and `git rev-list @{u}..HEAD` is empty (branch pushed).
3. **Run the complete scoped review at the deploy commit.** Use the normal
   weft-local command above. Complete every required step and resolve blockers across all reviewers.
4. **Trigger the transition with the CLI from the target-repo root.** Run `cd
   <target-repo checkout>`, then `weft releases update --release-id <id>
   --status deployed`. The handler routes through the transition runner, which
   calls `release_shipped`.
5. **If the gate rejects,** the violation names the unmet condition (incomplete
   tasks, dirty worktree, unpushed branch, detached HEAD, or unresolved target
   repo, or missing/incomplete/stale code-review evidence). Fix the underlying state and retry — the gate is the single
   chokepoint, so retrying after a fix is cheap. Never `force=true` to bypass a
   true positive.

## The code review, in practice

Two things about this check surprise people, and both cost hours the first time.

### Deriving the file set: `--grep` on the task id UNDER-COVERS

`{{invoke "code" "review"}}` requires `code_files` and `guidance`; run it from
inside the target repo's checkout:

```bash
weft code review --project-id <p> --release-id <r> --base-ref <pre-release commit> \
  --root <ABSOLUTE deploy root> --code-files '[...]' --guidance "what was implemented"
```

Nothing selects the files for you. The obvious derivation of the file set is `git log origin/main --grep=<task-id>`, and it
silently misses work:

> Measured on a 24-task release: **6 of 24 task ids returned ZERO commits**,
> yet all 24 had merged. Squash-merge subjects carry the PR title, and the task
> id often lives only in the **PR body**.

Deriving the review set that way would have under-covered the release by a
quarter with no zero to notice — a well-formed, non-empty answer about the wrong
population. Derive from merged PRs instead
(`gh pr list --search "<task-id>" --state merged`), and **confirm the id
actually appears** in the PR title or body rather than trusting search ranking.

When work lands as direct commits with no PR, and commit messages carry no task
ids, neither search finds anything. Attribute by exclusion instead: collect the
commits each task record cites, drop the commits cited **only** by other
releases' tasks, and keep every commit no task cites. That errs toward reviewing
too much, never too little. Measured on one release with three releases
interleaved on the same branch, most commits were cited by no task at all, so the
scope came out close to the whole range. That can exceed what one review call
reads. Use groups for diagnosis. When the active provider offers its own
release review, run it and act on its answer. Total diff size alone is never a
reason to skip that review or to request the audited bypass. Size goes to the
operator only after the provider itself refuses or returns INCOMPLETE.
Otherwise, if the full interval exceeds the review budget, ask the operator to
split the release before deploying.

Search `{{invoke "knowledge" "search"}}` first. If no human decision applies,
use weft-local’s `{{invoke "decisions" "request"}}` with the project ID, options
and a recommendation in the question. Continue unblocked work. Use
`{{invoke "decisions" "await"}}` or `{{invoke "decisions" "list" "view" "requests" "state" "all" "project_id" "\"<project_id>\""}}`
to check the request. When the operator uses `{{invoke "decisions" "answer"}}`,
weft-local records the choice in knowledge automatically. Never write agent conclusions to
the KB. See `{{invoke "docs" "get" "topic" "agent-supervision"}}` § "Only decisions
that outlive the release belong in the knowledge base" for the record test, when
to use a request, and where one-off approvals go instead.
A project answer does not waive deploy gates or submit an audited deferral.

### With an agentic provider, a review draw may not converge

The local static evaluator is deterministic; the draw/non-convergence observations
below concern an installed agentic provider. They do not change the requirement
for complete release evidence across required reviewers at the deploy commit.

Batch first: review a change's related files (including changed callers
and tests) together in one call. Split into themed groups only after a real
timeout, iteration cap or request-size refusal, keeping interacting files
together — and do not split by summed bytes: the reviewer is agentic and reads
the files it is *named* with its own tools, so summing file bytes is the wrong
instrument for the split decision. Two measurements are the right ones: whether a
diff was sent at all (an iteration cap on a merged tree without `--base-ref` is an
empty diff, and splitting will not fix it), and the size of the release **diff**
(`git diff <base> HEAD -- <files> | wc -c`), because a provider may bound the diff
it puts in the prompt and truncate beyond it. Two consequences follow from splitting:

- **Read every verdict.** On weft-local a later attempt for the same reviewer
  supersedes the previous attempt. The gate does not combine themed calls into
  a complete review. Run the entire release scope before deployment.
- **Re-running after each fix does not guarantee convergence.** Measured across
  three rounds on one release:

  | round | verdicts |
  |---|---|
  | 1 | 2 APPROVED · 5 NEEDS_REVISION · 1 CRITICAL_ISSUES |
  | 2 | 3 APPROVED · 5 NEEDS_REVISION (after fixing round 1) |
  | 3 | **CRITICAL_ISSUES on the slice round 2 had just fixed** |

  Round 3's critical existed *because* round 2's fixes let the reviewer look a
  layer deeper. And one slice flipped APPROVED → NEEDS_REVISION on
  **byte-identical content**. Fixing the last slice re-rolls it; it does not
  converge it.

**So "iterate until APPROVED" is not a stopping rule.** Use this instead:

1. **Fix what THIS release introduced.** Check `git blame` — on the release
   above, *zero* of ~20 findings were regressions from the release under review.
2. **Refute what is refutable, with measurement** — and record the refutation so
   it is not re-raised.
3. **File the pre-existing remainder** as tracked tasks with acceptance
   criteria.
4. **Stop the review loop.** Follow the decision procedure above and include
   the evidence of non-convergence in the question.

⚠️ Supplying the next round a **disposition record** (what was fixed, what was
refuted and with what evidence, what was filed) is legitimate and works —
slices do flip to APPROVED once the reviewer can see an ADR that was excluded
from the file set. What it does not do is stop the reviewer finding the next
layer.

## Test verification: an exit code cannot tell you the suite ran

⛔ **Read the status from a file the pipeline cannot overwrite.**

```bash
make check > /tmp/check.log 2>&1; echo $? > /tmp/check.rc
```

Two ways the status lies if you take it from anywhere else:

- **A pipe reports the last stage.** `make check | tail` gives you `tail`'s status,
  never `make`'s.
- ⚠️ **A background-task notification reports the WRAPPER's exit code, not the
  command's.** Measured 2026-09-23 during a real ceremony: the notification said
  *"completed (exit code 0)"* while `/tmp/check.rc` held **2** and the run had failed.
  A ceremony that trusts the notification records a passing check on a failed run.

### Characterise the green; do not accept it

An exit code cannot distinguish *"the suite passed"* from *"the suite did not run."*
Before marking the check done, state — from the log, not from memory:

- the FAIL count (`grep -cE '^(FAIL|--- FAIL|make: \*\*\*)'`) and the `ok` package count;
- that the **expensive** stages actually executed — `verify-generated`,
  `verify-bundled-package`, `verify-doc-regions`, and a `test/e2e` duration consistent
  with the capstones running (minutes, not seconds);
- that every `go.work` module was covered, not just the root one.

⚠️ **A passing run does not print test names.** Go only names tests on failure without
`-v`, so *absence of capstone names in a green log is expected* and is not evidence they
ran. The duration is the evidence. And beware your own grep: a character class narrower
than the question (`Test[EFJ]Capstone` silently excludes `TestAHCapstone`) will report a
confident zero.

### `instrument failure` is not a product failure — and not a pass either

A capstone can refuse to produce a result rather than return one it cannot stand behind:

```
instrument failure: binary_toolchain_mismatch: built=go1.27.1 pinned=go1.24.4 (go.work)
--- FAIL: TestAHCapstone
```

That is the local toolchain, not the release: the maintainer's ambient Go had moved ahead
of the repository pin. The remedy is the pinned-toolchain recipe in `CONTRIBUTING.md`
(put the pin's `bin` first on PATH), then re-run.

⛔ **Do not record it as a pass on the grounds that it is "only the instrument".**
Inability to evaluate the result is not a pass — that is the same reasoning the gate
exists to refuse. Fix the environment and get a real verdict.

### Pull before you review, not after

The review reads files **from disk at the root you name**. A checkout that is behind its
upstream grades a tree that does not contain the code under review, finds nothing wrong,
and can return a clean result. weft-local guards against this. After resolving the root it
compares `HEAD` against the local remote-tracking ref (or `--base-ref` when supplied)
and never fetches, so the comparison uses the state as of the last fetch.

- Behind the upstream, including diverged, is refused with `REVIEW_ROOT_BEHIND_UPSTREAM`
  naming the branch, the upstream, the count and the fix. Fetch and update the checkout,
  then re-run.
- A branch with no upstream proceeds with a `review_root_freshness` warning naming the
  fix (`git branch --set-upstream-to=<remote>/<branch>`, or pass `--base-ref`).
- A detached HEAD (a CI checkout or gate worktree) is refused with
  `REVIEW_ROOT_DETACHED` unless `--base-ref` is supplied. Supply `--base-ref` and, if
  behind it, update the checkout and re-run; an unresolved `--base-ref` is refused with
  `REVIEW_ROOT_BASE_UNRESOLVED`.
- A root that is not inside a Git work tree proceeds with a freshness warning.

A refusal is not a verdict: update the root and run the review again.

## Build/CI verdict on the deployed commit

Before a release is marked `deployed`, the project's build/CI must have a
completed verdict on the exact commit being deployed. This extends
[Characterise the green](#characterise-the-green-do-not-accept-it) from the local
gate to the project's own build system. Characterising the green establishes that
the suite really ran on the tree you hold; this section establishes that the
project's CI verdict describes that same commit. Neither substitutes for the
other: a characterised local green does not stand in for a CI verdict, and a CI
green does not stand in for a characterised local run. A refusal from either
governs.

**Bind to the commit, not the branch.** CI green on main is a different claim once
main has moved. Resolve the commit named in the deploy note once, record the full
SHA, and use that value in every query:

```sh
DEPLOY_COMMIT=$(git rev-parse --verify '<commit-from-deploy-note>^{commit}')
```

Stop if resolution fails.

**Discover this project's CI before choosing a status command.** No CI system is a
default. Start from the repository at the deployed commit:

```sh
git remote -v
git ls-tree -r --name-only "$DEPLOY_COMMIT"
```

From that inventory, read the project's build and release documentation and its
pipeline configuration at that commit (`git show "$DEPLOY_COMMIT:<path>"`). Then
query the live CI settings and trigger inventory through the interface the project
documents, including externally configured pipelines. Identify the applicable
required builds, their provider, and whether they run before or after merge. File
presence alone does not establish an enabled pipeline, and absence of a familiar
config file does not establish no CI. Settings change: discover them again for each
deploy. Two repositories measured on 2026-09-25 gave opposite answers. One had its
forge's built-in CI disabled by decision and ran its CI after merge on another
provider, so a clean merge state there meant only "nothing blocking", never "checks
passed". The other had no CI by decision and gated on a local check of the exact
commit, so a forge CI run there was no verdict either way.

**Ask the discovered system about the full SHA.** Use its documented commit filter,
capture the output and the exit status to files
(`<query> > /tmp/deploy-ci.log 2>&1; echo $? > /tmp/deploy-ci.rc`), and read both.
Query every applicable required build, following pagination, and read the
authoritative current attempt rather than selecting an old success. Require the
returned revision to equal `DEPLOY_COMMIT`; a pull-request head or a synthetic merge
revision is not evidence for a different final commit. Record the provider and
repository, the SHA, run IDs or URLs, status, conclusion, timestamp, the commands
and their captured output in the deploy note.

The result is exactly one of four outcomes:

- **GREEN on the deployed commit → proceed.** Every applicable required build
  completed successfully on that SHA. This is the only CI pass; a successful query
  is not a successful build.
- **RED on the deployed commit → refuse.** Fix the failure and query again. If the
  deployed commit changes, update the deploy note and repeat this check for the new
  SHA.
- **NO VERDICT YET → refuse.** Queued, running, pending or `WORKING` is not a pass:
  wait for completion and query again. The following are also no verdict: cancelled
  or skipped required builds, configured CI with no matching run, an unknown result,
  a revision mismatch, and query or permission errors. Resolve them; do not relabel
  them as no CI. Inability to evaluate is not a pass, for the same reason an
  `instrument failure` is not one.
- **NO CI DISCOVERABLE → proceed with a named gap, not a CI pass.** Only after the
  discovery commands succeed and establish that no CI is configured, record
  `CI_NOT_CONFIGURED` in the deploy note with the SHA, the discovery commands and
  their output, and the statement "no build/CI evidence accompanies this deploy". A
  project with no CI stays deployable; a provider you cannot read is not one.

Why this exists: on a real release on 2026-09-20 the checklist cited CI success on
`e6148890`, one more commit landed, and `9db7b958` was marked deployed while its CI
was still `WORKING`. Every other check could pass while the evidence described a
different artifact. "Not failing" never substitutes for a completed verdict.

**What this does not establish.** This requirement is not enforced:
`release_shipped` does not read this section, so it holds only if the operator
carries it out. A green verdict on the deployed commit establishes build/CI success,
not that the deploy itself succeeded; verify the deployed environment separately
(the `deploy-verification` skill).

**Surfaces that follow this section.** The weft-sdlc `deploy-ceremony` skill asks this
question as its own checklist entry and points here rather than restating the rules.
A downstream plugin that generates its own copy of that skill inherits the pointer on
regeneration; its generated copy is not hand-edited. A provider-specific deploy-ceremony
skill that supplements the generic one may diverge, and whether it needs its own
wording of this check is a question for the repository that owns it.

## On `force=true`

`force=true` skips the gate. Its only legitimate use is to revert a release
from `deployed` back to `in_progress` when a deploy failed and its tasks must
be reopened. It is not an "I know better" escape hatch — bypassing the gate to
ship reintroduces the unverified-deploy-state failure mode the gate exists to
prevent.
