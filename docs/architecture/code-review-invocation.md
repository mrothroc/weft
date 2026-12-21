# Invoking `code action=review`: the refusal, the call shape, and what a verdict means

Two things decide whether weft-local's code review runs: **where the root is** (the
allowlist) and **how the call is shaped**. A third, what a returned verdict is worth, is
routinely over-read. The handler is `plugins/weft-local/handlers_code.go`.

For the allowlist mechanism itself see
[code-review-root-allowlist.md](code-review-root-allowlist.md).

## The allowlist: "is this root permitted?"

The effective allowlist is the configured `review_roots` **union a cwd-derived root**
(`WEFT_PROJECT_ROOT`, else the plugin process's cwd), additive and **frozen at plugin
startup**.

That startup freeze is why the same tree behaves differently on two surfaces, and both
observations are correct:

- **CLI** spawns a fresh plugin per invocation, so it admits whatever tree you are
  standing in. Worktree-rooted reviews work.
- **MCP daemon** is long-lived, so its set freezes at daemon boot and a worktree created
  afterwards genuinely *is* refused there.

> The claim that `code action=review` refuses git worktrees outright is **retired**
> (2026-09-02): five agents ran worktree-rooted reviews in one wave with
> `--root` == cwd == the worktree.

## Review the tree you mean to ship

The review reads the named files from disk under `--root`. If that root is behind the
change it should contain, the review grades the wrong tree and returns a clean result.
weft-local refuses that instead of leaving it to discipline. After the root clears
the allowlist and is resolved, the handler compares `HEAD` against the **local
remote-tracking ref** (or `--base-ref` when supplied). It never fetches: the comparison
uses the state as of the last fetch, so fetch before you review.

With no `--base-ref`, exactly one of:

- **Behind the upstream, including diverged (ahead and behind):** refused with
  `REVIEW_ROOT_BEHIND_UPSTREAM`. The message names the branch, the upstream, the count,
  and the fix (`git -C <root> pull --ff-only`, or fetch and rebase), then re-run.
- **No upstream configured:** proceeds with a `review_root_freshness` warning naming the
  branch and the fix (`git branch --set-upstream-to=<remote>/<branch>`, or pass
  `--base-ref`).
- **Current with or ahead of the upstream:** proceeds silently, with no warning field.
- **Detached HEAD (a CI checkout or a gate worktree):** refused with
  `REVIEW_ROOT_DETACHED`. Check out the branch you will merge or deploy, or pass
  `--base-ref`.
- **Not inside a Git work tree:** proceeds with a `review_root_freshness` warning that
  freshness was not checked.

`--base-ref` compares `HEAD` with that ref instead of the upstream, whether or not
`HEAD` is detached. That is how a detached deploy checkout is reviewed:

- **Behind `--base-ref`:** refused with `REVIEW_ROOT_BEHIND_BASE`, naming the base and
  the count.
- **`--base-ref` does not resolve to a commit:** refused with
  `REVIEW_ROOT_BASE_UNRESOLVED`, naming the value.
- **Current with or ahead of `--base-ref`:** proceeds silently.

The same check guards both the unscoped diagnostic and the release-scoped evidence
path. A branch with no upstream is warned, never silently trusted; a detached HEAD is
refused unless `--base-ref` is supplied, so neither detached case passes silently.

An installed review provider applies its own checks as well, and its refusal names its
reason (for example a root diverged from the default branch). With such a provider, a
push in the middle of a multi-call review makes every later call refuse, so hold pushes
to a branch until its review calls have finished. One provider also refuses a branch
whose upstream is missing, including one still tracking a branch deleted after its
merge. Point the upstream at the branch the change merges into
(`git branch --set-upstream-to=origin/main` for a branch cut from `main`): ahead and
not behind is the honest state. Never unset the upstream to get past the refusal; on
weft-local that turns the check into a warning instead of a comparison.

A refusal is not a verdict. Fix the root and run the call again.

## Call shape

`code_files` and `guidance` are **both schema-required** (the handler also accepts the
legacy `files` alias for `code_files`). The bundled plugin advertises `review:code`,
so both CLI and MCP expose the code tool without an additional provider. An
unscoped review remains a local diagnostic; it cannot satisfy the deploy gate.
For release evidence, supply `--project-id` and `--release-id` together, name an
in-progress release belonging to that project, and review its complete related
file set from a clean committed target checkout at the commit being deployed:

```bash
weft code review --project-id <p> --release-id <r> \
  --base-ref <commit before the first release PR> \
  --code-files '["path/one.go","path/one_test.go"]' \
  --root <ABSOLUTE deploy root> --guidance '<what changed and what to scrutinise>'
weft releases update --release-id <r> --status deployed
```

No bypass flags belong to this normal path. Derive the complete related file set
from merged PRs; nothing selects files for you. MCP review takes the corresponding
`project_id`, `release_id`, `base_ref`, `root`, `code_files` and `guidance` parameters; the
actual deploy transition must use the CLI in the target checkout.

On weft-local the static reviewer checks the declared files first. The result reports `review_scope: structural`, `review_method: rule_based`,
`checks_run`, `check_results`, `limitations` and `content_evaluated: false`.
Read the summary and check completion with the disposition. The scoped path
requires tracked regular text files matching Git blobs at HEAD (at the base for
deletions), complete per-file check accounting, and an unchanged clean HEAD through publication. Unreadable,
binary, excluded, malformed Go or over-budget files cannot become a partial pass.
HIGH/CRITICAL findings veto scoped approval regardless of weighted score.

An **unscoped** review (no `project_id`/`release_id`) reports the outcome of
its diagnostic policy. To disclose when the deploy gate would refuse, it reports
`scoped_would_veto` (`true` when any HIGH/CRITICAL finding is present) and,
when true, a `scoped_would_veto_summary` sentence stating that a release-scoped
review would be refused. Both fields appear in the MCP result (which forwards
the plugin envelope verbatim as its content) and in the CLI rendering. A
`disposition` of `APPROVED` with `scoped_would_veto: true` is **not** a pass:
treat it as release-blocking and fix the findings before requesting a scoped
verdict. The weft-local producer sets the fields from the same severity rule
that vetoes scoped approval (`gates/code.WouldVetoScoped`); consumers pass them
through and must not re-derive severity policy.

### Which reviews satisfy deployment on weft-local?

Without `weft-review.yaml`, a complete static pass at the deploy commit
satisfies the code-review check. The built-in roster has `static` then `attest`
so task attestation remains available. Only `static` is required. A release
review opens no optional attestation.

To require independent review, commit `weft-review.yaml` at the repository
root. List static first. Include its ID and at least one judge’s ID in
`required`. Use `attest` for independent human or agent review, or configure
a `command` reviewer. Commands run before attestation. See the
[policy example and attestation command](../../sdlc-contract/docs/release-deploy-ceremony.md).
When the result is `pending_attestation`, the independent reviewer uses
`weft code attest` with the returned `input_id` for that release.

The gate reads stored version 2 evidence for the latest attempt per reviewer.
An incomplete attempt supersedes that reviewer’s earlier pass. Required
results must be present. Every recorded result, even for an optional reviewer,
must match the scope, policy and active `review:code` owner (plugin, discovery
source and component). The host supplies this identity through runtime context.
After an owner change run a fresh review even at the same commit. An unchanged
request can replay its verdict. Version 1 evidence is historical. On
`release_review_required` rerun the release review at the deploy commit.

HIGH and CRITICAL findings from any reviewer veto deployment even on an
approval. Only eligible HIGH findings can be deferred. Supply an audited
deferral for each blocker using its reviewer-specific reference and an open
backlog task with a named test. Security, isolation and data-loss findings
of HIGH severity cannot be deferred. A deferral leaves the verdict intact.

### ⛔ `--root` is REQUIRED whenever `code_files` holds relative paths

Omitting it is a **hard refusal**, not a warning, and it arrives only *after* you have
assembled the file list:

```
INVALID_PARAMS: root is required for code review when code_files contains relative paths;
pass root so review file reads and tool callbacks can be scoped to that request.
```

`--root` must be **absolute** and inside the `review_roots` allowlist (or be the project
root). It also **anchors and confines** each relative `code_files` entry, which is why it
must name *your* worktree when the MCP daemon was launched from a different checkout —
see the allowlist section above. `weft code review --help` states the rule.

⚠️ This is the single most repeated dispatch-brief defect in this repo: a brief whose
example omits `--root` blocks every agent that follows it, and the failure looks like a
schema problem rather than a missing flag. **Grep your own brief for `code review` before
sending it.**

### Size: the cap is a memory guard, not a transmission budget

weft-local bounds file reads with `MaxReviewBytesTotal` in
`plugins/weft-local/internal/reviewbudget`. It protects the plugin process's
memory; read the value at its symbol rather than trusting a figure in prose.
The scoped path also bounds Git blob reads, scanner work and serialized evidence.
A budget failure is an incomplete attempt, never truncation into approval.

### Record a static review of a retained task result

Check out the retained result at its exact head in an allowed checkout. Pass
the run's original base commit as `--base-ref`. The plugin resolves the base
to a commit, requires it to be an ancestor of the checked-out HEAD, and reads
the complete changed-file roster from those two commits. The response includes
the stored `review_result_id`.

```bash
weft code review --task-id <task> --root <result-checkout> \
  --base-ref <original-base-oid> --guidance 'Review the whole result'
```

Weft-local records this task review with its static evaluator. Landing refuses
static reviews, even when they report an approved verdict. The review result
ID identifies the stored review for inspection.

An installed agentic provider can apply a stricter task-review shape. One such
provider requires `--code-files` to equal the complete committed changed-path roster
measured from the default branch, and refuses `--base-ref` on task reviews. A branch
stacked on an unmerged branch therefore cannot be reviewed on its own: its roster
includes the base branch's files. Review and merge stacked changes in order, rebasing
each onto `main` after the one below it lands. Plan splits so that each piece is
reviewable against `main` when its turn comes.

### Attest and land a retained task result on weft-local

Start with a successful, unlocked ad hoc task completion. Use the run that
produced the retained branch. Keep the checkout at that exact head through
attestation. Run the static review above with the original base. Save its
`review_result_id` as `static` and its `input_id` as `digest`. If an old
review lacks that request digest, rerun `weft code review --task-id` with the
original scope. Task attestation supports a static check followed by an
independent attestation.

The default policy digest changed when release attestation became optional.
A task review recorded under the old default can return `policy_mismatch`
at attestation. Rerun the task review with the same original base and the
same head. Use the new result ID and input ID for a fresh task attestation
before landing.

The independent reviewer checks the full file roster and the actual changes,
including deletions, against that request. From the project, an approving
human reviewer runs

```bash
git -C "$checkout" diff --no-renames "$base" "$head" --
weft code attest_task --task-id "$task" --run-id "$run" \
  --static-review-id "$static" --input-id "$digest" \
  --reviewer-kind human --reviewer-id "$reviewer" \
  --disposition approved --summary "$judgment"
```

An agent uses `--reviewer-kind agent --model "$model"`. Use `needs_revision`
with findings or `rejected` for adverse judgments. The plugin records a
separate verdict. Repeating the same submission returns the same receipt.
Reviewer identity is self-declared. Weft-local checks the recorded completing
actor, claimant and static identities ignoring case and surrounding whitespace,
and checks declared implementer models. It cannot authenticate a name, detect
collusion or recognize every model alias.

Save the **independent** result ID as `review_ref`. Restore the operator
checkout and keep the review root reachable. In each ordered item of the
[explicit landing queue](result-landing.md), supply the retained source
(repository common directory, ref, base and head), run ID and attempt, and
copy the returned task and review IDs into both positions shown here.

```json
{
  "review_ref": "<independent-result>",
  "owner_input": {"task_id": "<task>", "review_ref": "<independent-result>"}
}
```

Run `weft land --root "$project" --queue "$queue"`. A task-only input follows
the original completion path and cannot use this receipt. Admission checks
the latest review pair and the signed completion. Missing or stale evidence
yields `missing-review-verdict`. A valid adverse verdict yields
`review-not-approved`. After each confirmed write, check for an applied
settlement and use `weft tasks list_work_logs --task-id "$task"` to match
its audit reference to the operation, applied commit, verified tree, review
and policy digest. The original completion stays in place. Investigate a
flagged settlement before relying on the task audit.

### Accept a human-review stop

On weft-local, find a task-backed `HUMAN_REVIEW_REQUESTED` result with
`weft land inbox --root "$project"`. Use its original base and retained
head for the static review above. Inspect the escalation and the complete
diff. An independent human who accepts it can record that judgment while
the task is paused.

```bash
weft code attest_task --accept-review-stop --task-id "$task" --run-id "$run" \
  --static-review-id "$static" --input-id "$digest" \
  --reviewer-kind human --reviewer-id "$reviewer" \
  --disposition approved --summary "$judgment"
```

Pass the returned `review_result_id` as `--review-ref` with
[`weft land --from-ingress`](result-landing.md#collecting-ad-hoc-results-for-review).
Use the original project and keep the retained branch at the reviewed head.
The reviewer name is self-declared. The store records the time. Acceptance
preserves the original escalation and all landing verification requirements.

### Plugin authors — other review and storage providers

A provider that supports the same flow should derive the reviewer and
submitting principal from authenticated tenant context. Enforce separation from the execution
principal and claimants. Bind the immutable task incarnation, run attempt,
terminal receipt, repository, base, head, policy and entire file manifest.
Persist the prerequisite, acknowledged digest and verdict with idempotent retries.

Only the policy owner resolves the opaque review reference. Recheck execution
attribution at admission and distinguish missing evidence from adverse verdicts.
Attach confirmed land evidence once to the matching completion. Test replay,
self-review, cross-tenant access, incomplete coverage, stale heads and audit
failure. Storage layout and repository identity remain provider decisions.
Core forwards the opaque owner input unchanged.

## Reviewing code that has already merged: pass `--base-ref`

At deploy, pass the commit immediately before the release’s first PR.
This gives reviewers a change interval even when `HEAD` matches the upstream.

```bash
weft code review --project-id <p> --release-id <r> --root "$PWD" \
  --base-ref <main commit just before the release's first PR> \
  --code-files '[...]' --guidance "..."
```

On an unmerged branch, weft-local derives the merge-base of HEAD and
`@{upstream}` if `--base-ref` is omitted. With no upstream it tries
`refs/remotes/origin/HEAD`. The freshness checks above still apply.
An explicit base must resolve. The base must be an ancestor of HEAD.
For a nonempty diff include every changed path, even deletions, and add
related unchanged files. Explain any overlapping release in `--guidance`.

If there is no derivable base or the file diff is empty, weft-local reviews
exactly the declared files at HEAD. The stored request records equal base
and head commits and marks every file `C`. File checks can pass without
a change diff. Reviewers that rely on a diff need the explicit base.

Measured on one provider during a two-release deploy: about thirty release reviews
in a row (65, 13, 7, 4 and even 1 file) ended at the iteration cap with no verdict,
and the provider's logs showed zero diff bytes submitted. The same invocations had
earlier returned APPROVED verdicts that graded files without seeing the change. With
`--base-ref`, the full 65-file review completed in one call.

A provider may also **bound the diff it puts in the prompt**. On that provider the
bound was 128 KiB, and a 323 KB release diff was truncated: the verdict was
diff-grounded but not hunk-complete. Measure before deciding, then batch related
files so each batch's diff fits:

```bash
git diff <base> HEAD -- <files...> | wc -c
```

⚠️ **The raw size understates what the bound sees.** On that provider the bound applies
to the rendered prompt diff, which is XML-escaped. Escaping `&`, `<`, `>` and quotes grew
one Go-heavy patch by about 24 per cent, so a patch of 126,846 raw bytes rendered to
157,635 and lost its tail. The provider later added an omission rule. When the raw
patch exceeds its threshold, it drops large generated `testdata/**.json` patches from
the prompt and lists them as omitted, but code is never dropped. That rule is also
measured on the raw size. A patch just under the threshold is therefore neither
omitted nor whole: it is truncated, and nothing in the verdict says so. Git orders the
patch by path, so a large generated file early in that order spends the budget before
the code is reached. Measure the escaped size of the patch in git order. Keep each
review's code well under the bound (raw code under about 100 KB left margin in
practice), and split by theme when it is not. If a review turns out to have been
truncated, find where the escaped patch crossed the bound. Then have every hunk after
that point read independently before the change merges, and record the read.

## Grouping files

For every provider, **review a change's related files together in one call**, including changed callers
and tests. For an agentic provider, batching preserves cross-file findings; a controlled comparison found that
reviewing related files together beats splitting them, which lost cross-file findings.
Split into themed groups only after a real timeout, iteration cap or size refusal,
keeping interacting changed files together, and read every group's verdict. **Before
splitting on an iteration cap, check that a diff was sent at all** (previous section):
splitting an empty-diff review only multiplies the cost.

⛔ **A timeout, a transport error or a stream that ends with no events is not a
verdict.** Record it and investigate or retry; never count an incomplete evaluation as a
pass, and do not read a transport error as proof that the scope is too large. An
untyped tool error is the same: one returned five minutes in, after the provider had
delivered its tool calls, came back APPROVED on a single unchanged retry. Retry once
unchanged, and investigate if it fails again rather than looping.

⚠️ **An exhausted exploration budget can come back as `NEEDS_REVISION` with zero
findings.** An agentic provider that runs out of iterations may submit that outcome
rather than fail. Treat it as incomplete: it is neither a pass nor a list of defects.
Split the batch and retry it. Dense code needed batches of one or two files, and the
same files were then approved. A failure that comes back within seconds on every call,
including a one-file probe of unchanged code, means the provider is down; there is
nothing to split.

⚠️ **Some files exhaust the budget even when reviewed alone.** In one release, seven files
stayed capped alone, with narrowed guidance, and paired with their siblings. The cap is
on exploration turns, not diff size: even a 2.8 KB diff exhausted it. Splitting can go no
further, so how the file merges is an operator decision, made before merge and recorded.
One accepted substitute is an independent read-only review of the capped files at the
final tree, from a fresh session of a different model family, quoted in the PR body. That
review found real defects the capped reviews never reached, including two HIGH unbounded
waits. A capped or forced result still never counts as APPROVED. Retry a capped file at
each new head anyway: files that stayed capped once have later come back with full
verdicts.

## What a returned verdict is worth

The static result certifies only completion of the declared deterministic checks.
The draw-specific observations below concern an installed agentic provider.

⛔ **Read every call's result, not the last one.** With themed calls the last call can
PASS while an earlier one still says `NEEDS_REVISION`. Keep a record of
each finding and its disposition. On weft-local each reviewer’s latest
attempt supersedes their prior attempt. The gate cannot combine group
verdicts. Review the full release scope before deploying. If that review
cannot complete, escalate the release size decision to the operator.

**Read both verdicts and take the stricter**: top-level `outcome` and the embedded
`review.overall_assessment` can disagree.

⚠️ **But the stricter verdict governs what you INVESTIGATE, not what you obey.** Five
demonstrably false HIGH/CRITICAL findings were refuted at source in a single release.
Verify at the named **symbol** — line numbers are frequently wrong — and let evidence,
not the verdict, decide. Refute the *claim*, not the coordinate: in one release all three
findings were mislocated, two were refuted outright, and the third was **real at a
different line**. Stopping at "the line numbers don't match" would have shipped silent
data loss.

⭐ **An APPROVED review means "no defects this draw surfaced", not "no defects remain."**
Ten consecutive APPROVED rounds on one PR still yielded 13 real defects. Plan for the
burndown to find what review did not.

## Related

- [code-review-root-allowlist.md](code-review-root-allowlist.md) — the allowlist mechanism
- `sdlc-contract/docs/release-deploy-ceremony.md` — the deploy gate and its code-review
  evidence
