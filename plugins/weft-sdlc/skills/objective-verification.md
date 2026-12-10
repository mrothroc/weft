---
name: objective-verification
description: >-
  Use BEFORE claiming work is complete, fixed, passing, or deployed;
  before committing or opening a PR. Triggers on phrases like "it
  works", "it's fixed", "tests pass", "should work", "looks good",
  "ready to merge", "ship it", "done", "complete", or any wrap-up
  language. Demands objective evidence — test output, log entries,
  API response bodies, screenshots for UI, gate evaluation results —
  pasted alongside the claim. For UI work, requires browser
  verification on the running app.
---

# Objective verification — evidence before assertions

Use this skill before declaring any work done. The rule is simple:
**never say it works without showing it works.** Subjective claims
are worthless to reviewers, future agents, and your future self.

## The rule

Every claim of completion must be paired with **objective evidence**.

Subjective: "I fixed the bug." / "Tests pass." / "It works now."

Objective: a paste of test output showing the failing case now green;
a screenshot of the bug no longer reproducing; a log entry showing
the new behavior in production; an API response body matching the
expected schema.

If the evidence is too long for a chat message, link to it (CI run,
PR check, log explorer query) — but the evidence must exist
somewhere a reviewer can verify it.

## Approved evidence forms

| Claim                          | Evidence                                                |
|--------------------------------|---------------------------------------------------------|
| Tests pass                     | Paste of test runner output (`PASS`, `ok`, green CI)    |
| Bug fixed                      | Reproducer no longer reproduces; regression test green  |
| Feature works                  | API response body / screenshot / video                  |
| UI works                       | Browser screenshot AND interaction (not just compiles)  |
| Deploy succeeded               | Cloud Run revision, log entry, health probe response    |
| Performance improved           | Before/after benchmark numbers, profiler output         |
| Gate passed                    | Producer, verdict, scope and revision; score only if supplied             |
| Integration test passes        | Test name + output, with environment details            |

## Per-step verification

This skill pairs with `plan-structure`. Every implementation step in
PLAN.md has its own `Verify:` line; that verify line is where the
evidence lands. Mark the step complete only after pasting the
evidence inline.

```
- Step 2: implement Healthz handler.
  Verify: `go test -run TestHealthzReturns200 ./internal/server/...`
  Evidence: PASS (0.04s) — pasted at <link or below>.
```

## Common failure modes to check

- **"Should work"** — no, *does* it work? Run it.
- **"Compiles, so we're good"** — type-check verifies syntax, not
  behavior. A test or a manual run is required.
- **"The unit tests pass, so the feature works"** — unit tests
  exercise units. End-to-end behavior needs an end-to-end test or
  manual verification.
- **"I think the deploy went through"** — check the actual revision /
  log entry / endpoint response.
- **"Looks good in the editor"** — the editor doesn't run the code.
- **"CI was green earlier"** — earlier is not now. Re-run on the
  current SHA.

## UI / frontend rule

For any UI change, **browser verification on the running app is
required**:

1. Build and run the dev server (or hit a deployed staging URL).
2. Navigate to the affected screen.
3. Perform the user action the change is intended to enable.
4. Take a screenshot showing the new state.
5. Paste the screenshot alongside the claim.

Type-check + unit tests verify code correctness; they do NOT verify
feature correctness. A passing component test with a broken layout
is still broken to the user.

## Anti-patterns

- "I'm pretty sure" / "should be fine" / "this looks right" — no
  hedge words; either you have evidence or you don't.
- Pasting code as evidence — code shows what was changed, not what
  the change does.
- Pasting `git diff` as evidence — same issue; diff shows intent,
  not behavior.
- Linking to a passing CI run from before the change — must be after.
- "I tested it locally" with no artifact — the artifact is the
  evidence; without it, the claim has no weight.

## When objective output certifies the wrong thing

A green paste that answers the wrong question is worse than no evidence: it
buys confidence it did not earn. Before pasting, check that the run actually
certified what you claim.

- **Positive control.** A negative or absence claim — "no callers", "zero
  matches", "not reproduced" — is evidence only when the same instrument, run
  in the same invocation, was first shown to hit on a case known to hit. A zero
  from an instrument you have never watched return non-zero is
  indistinguishable from a broken matcher. Run the control hardest when the
  zero tells you what you want to hear.
- **Show the named test actually ran.** A green suite proves nothing when the
  test was skipped, filtered out, or the runner ran no tests at all. Read the
  runner's skip and "no tests ran" output, and show the specific test executed:
  `-run` with `-v`, the `=== RUN <name>` line and its `PASS`. A test that never
  started cannot have passed.
- **Expected subject and denominator.** Say up front what is being measured and
  how many items should be counted — packages, files, rows — then check the
  output covered that subject and that denominator. "All tests pass" for a suite
  that ran one package of twelve measures the wrong population, not a small one.
- **No-mutation interval with the verified commit recorded.** Record the commit
  SHA the run verified — and whether the tree was clean, or which files were
  dirty — plus the start and end timestamps. Green certifies the tree you ran,
  not the one you pushed: a run that overlapped an edit, a rebase, a
  regeneration or a merge certifies nothing. Re-run afterwards.
- **Preservation delta.** Before deleting, pruning or resetting, count what must
  survive. After, show the before/after counts that prove only the intended
  items went. A cleanup with no preservation count can show it removed
  something, never that it kept what it should have.

Each rule above stands on its own. Maintainers: the worked methods behind
them, including instruments that have given confident wrong answers, are in
the weft source repository at docs/architecture/mutation-proof-method.md and
docs/architecture/reachability-proof-method.md.

## Proving mistake prevention

For a poka-yoke safeguard, show more than an error response. Attempt the invalid
operation through a real entry path and observe that its first harmful effect
never occurred (for example, no queue insertion and no engine launch). Include a
valid control that still succeeds and a mutation removing the protection that
makes the test fail. State the revision, configuration, covered paths and known
exclusions. A post-effect alert detects; a skill sentence advises. Neither proves
prevention. An unavailable check is unknown or refused, never a passing result.
Read `weft docs get --topic acceptance-criteria` for the shared authoring standard.

## Hand-off

Once evidence is pasted:

- For per-step claims, paste alongside the step in PLAN.md.
- For PR / commit-time claims, include in the commit body or PR
  description so reviewers see the verification before approving.
- For deploy claims, include the verification in the release notes /
  changelog so production confidence is auditable.

## Doc pointers

If verifying work in a weft-managed project, the gate evaluation
results recorded by the workflow runner are themselves objective
evidence; call `weft docs get --topic task-lifecycle` for what evidence
weft itself records on each transition.
