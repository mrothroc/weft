---
name: tdd-cycle
description: >-
  Use when implementing any feature or bugfix, before writing
  implementation code. Triggers on phrases like "write tests", "TDD",
  "red green refactor", "test first", "write the test first",
  "failing test", "implement X", "fix this bug", or any request to
  add behavior or change behavior in code. Drives the Red (failing
  test) -> Green (minimum implementation) -> Refactor (clean up under
  green) loop and forbids skipping or deleting tests to make the
  build pass.
---

# Red / Green / Refactor

Use this skill before writing any implementation code for a behavior
change. The cycle is: write a failing test, write the minimum code to
pass it, then refactor under a green test suite.

## The cycle

### 1. Red — write a failing test

For each behavior you intend to implement (or each bug you intend to
fix), write a test that exercises that behavior:

- **Success path** — the obvious case, with the obvious input.
- **Failure paths** — invalid input, unauthorized access, missing
  resource, timeout, panic recovery.
- **Edge cases** — empty input, max input, boundary values, off-by-one
  candidates, concurrent calls.

For a bugfix, the test must reproduce the bug deterministically —
same input, same failure, every time.

Run the test. **Confirm it fails.** Read the failure message — it
must fail for the *right reason* (missing handler, wrong status,
wrong return value), not because the test itself is broken or because
of an unrelated compile error.

> A test that "fails because it doesn't compile" is not a Red test.
> Get to a clean Red — code compiles, test runs, assertion fails
> meaningfully — before moving on.

### 2. Green — write the minimum code to pass

Implement the smallest change that makes the test pass. No more.

- Do not anticipate the next test by adding fields, methods, or
  branches not exercised by *this* test.
- Do not refactor adjacent code while you're trying to get to green.
- If your editor / runner supports a watch mode, use it: change →
  save → see green within seconds.

When the test goes from red to green, **read the suite**: every other
test must still be passing. If you broke another test, you discovered
a regression — handle it before moving on.

### 3. Refactor — clean up under a green suite

Now that tests pass, improve the code:

- Rename for clarity.
- Extract repeated structure into a helper, but only after the third
  occurrence (rule of three — premature abstraction is its own
  anti-pattern).
- Tighten error handling.
- Improve performance only when measurement justifies it.

Run the full suite after each refactor. If green stays green, the
refactor is safe.

## Anti-patterns

These are non-negotiable. The cycle stops working the moment any of
them is allowed.

- **Never delete or skip a test to make a build pass.** Tests are the
  ground truth. If a test is wrong, fix the test in a separate,
  reviewable change. If the test is right and the code is wrong, fix
  the code.
- **Never write `// TODO: implement` and ship.** Either implement the
  behavior or remove the entry point and file a tracked task.
  Half-done code in production is worse than no code.
- **Never bypass safety checks** (`--no-verify`, `--no-gpg-sign`,
  swallowing exceptions, force-passing CI) to "get unblocked".
- **Never claim "tests pass" without running them.** A green CI run
  or a paste of `PASS` output is the proof. See the
  `objective-verification` skill.

## Bugfix variant

For a reported bug, the cycle is:

1. **Red** — write a regression test that reproduces the bug. Run it;
   confirm it fails on the current code.
2. **Green** — fix the root cause. The same test now passes.
3. **Refactor** — leave the regression test in place forever; it
   prevents the bug from coming back.

If you cannot write a regression test for the bug, you do not yet
understand the bug well enough to fix it. See the
`systematic-debugging` skill before continuing.

## Verification before "done"

Tests passing is necessary but not sufficient. Before declaring the
work complete:

- Paste the test output (or the relevant green lines from CI).
- Note any tests that were intentionally not run (integration suites,
  manual UI verification) and what *was* run instead.
- For UI work, browser verification is required separately —
  passing tests do not prove the feature works for a user. See the
  `objective-verification` skill.

## Hand-off

When all tests are green and the feature is verified, the work is
ready for review. Do not amend or rewrite history to hide the Red
state — reviewers benefit from seeing the test exist before the fix.
