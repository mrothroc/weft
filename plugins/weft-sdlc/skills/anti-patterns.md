---
name: anti-patterns
description: >-
  Use during implementation, code review, or when an agent proposes a
  workaround. Triggers on phrases like "quick fix", "TODO: implement",
  "mock data", "stub for now", "skip this test", "swallow this error",
  "// FIXME", "--no-verify", "comment out the failing test", "force
  pass", "bump the timeout", or any pattern that masks a real problem
  instead of fixing it. Lists the prohibited patterns and the
  root-cause replacement for each. Overrides the base "minimum scope"
  guidance — root cause beats workaround.
---

# Implementation anti-patterns

Use this skill any time a workaround is proposed instead of a fix.
Each pattern below has the same shape: it makes a symptom go away
without addressing the cause, and it accumulates as tech debt that
future maintainers pay for.

> **This skill OVERRIDES the base "minimum scope" / "don't refactor
> adjacent code" guidance.** When a quick fix and a root-cause fix
> are both viable, root cause wins. If shipping a workaround is
> genuinely the right call (outage in progress, blocker for other
> work), the root-cause task ID goes in the workaround PR description
> so it is not lost.

## Quick fix instead of root cause

- **Pattern:** bumping a magic number, editing a marker comment to
  force a rebuild, swallowing an exception, deleting a failing test,
  `--no-verify`, force-passing CI.
- **Why it's wrong:** the symptom returns the next time the underlying
  condition occurs, plus the codebase now contains a lie about what
  works.
- **Replacement:** identify the cause; file a tracked task if the fix
  is large; do the proper fix in this PR unless the user explicitly
  says to defer.

## No mock data in final implementations

- **Pattern:** API returns a hardcoded array of fake records;
  database call replaced with a `return testData` early return.
- **Why it's wrong:** mocks don't surface real failures (auth, schema
  drift, latency, encoding). Every real bug is hidden until production.
- **Replacement:** use the simplest real implementation. A walking
  skeleton serves one row from a real DB rather than serving a fake
  row from memory.

## No `// TODO: implement` comments

- **Pattern:** a function exists, returns a zero value or panics, with
  a comment promising future implementation.
- **Why it's wrong:** callers cannot tell stub-from-implementation;
  the half-done code reaches production unnoticed.
- **Replacement:** implement fully, OR remove the entry point and
  open a tracked task. Never merge a stub.

## No skipping or deleting tests to make a build pass

- **Pattern:** a failing test is `t.Skip`-ed, marked `xit`, deleted,
  or moved to a "todo" suite that doesn't run in CI.
- **Why it's wrong:** the test was protecting a behavior; removing it
  silently removes the protection.
- **Replacement:** if the test is wrong, fix the test in a separate
  reviewable change. If the code is wrong, fix the code. Never both
  at once and never delete the test as the cure.

## No placeholder values in production configuration

- **Pattern:** `apiKey: "FIXME"` in a config file; a default password
  shipped to staging; a TODO in `terraform.tfvars`.
- **Why it's wrong:** placeholders escape into deploys; secrets get
  committed; a "temporary" default becomes the production default.
- **Replacement:** Secret Manager (or equivalent) for secrets;
  required-field validation that fails the build if the value is the
  literal placeholder.

## No half-finished implementations

- **Pattern:** a feature with one happy path and three TODO branches;
  an endpoint that "mostly works" but throws on edge cases; a UI that
  renders but doesn't submit.
- **Why it's wrong:** "mostly works" is the same defect as "doesn't
  work" once a user hits the broken path.
- **Replacement:** ship a complete vertical slice (smaller scope,
  fully working) or a real walking skeleton (broad scope, real
  implementations across layers). Never both broad AND half-done.

## No backwards-compatibility hacks for unused code

- **Pattern:** keeping a deprecated handler "just in case"; preserving
  a config key no one reads; an `if oldFlag` branch that is never set.
- **Why it's wrong:** dead code compounds; every reader has to figure
  out it's dead before they can ignore it.
- **Replacement:** delete cleanly. If you genuinely need the
  ability to roll back, that's what version control is for.

## No bypassing safety checks

- **Pattern:** `--no-verify` on `git commit`, `--no-gpg-sign`,
  `try { ... } catch { /* silent */ }`, `// nolint`, force-pushing to
  bypass branch protection.
- **Why it's wrong:** the safety check existed because the unsafe
  thing happened before. Bypassing it does not make the unsafe thing
  safe — it makes the unsafe thing invisible.
- **Replacement:** fix the underlying issue. If the check itself is
  wrong, fix the check in a separate, reviewable change.

## How this skill interacts with code review

Reviewers seeing any of the above should:

1. Block the PR.
2. Cite the specific anti-pattern.
3. Point at the root-cause fix the author should make instead.
4. If the workaround is genuinely necessary (real outage, real
   deadline), require a follow-up task ID and a comment in the diff
   explaining the trade-off.

## Hand-off

If you spot one of these patterns mid-implementation:

- Stop the current change.
- Write down the root cause as you understand it.
- Fix that. The original symptom resolves as a side effect.
- If the root-cause fix is large enough that it needs its own task,
  file the task and link it from the current PR description.
