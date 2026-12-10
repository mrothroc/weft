---
name: systematic-debugging
description: >-
  Use when encountering a bug, test failure, flaky test, or any
  unexpected behavior — BEFORE proposing a fix. Triggers on phrases
  like "this is broken", "test failing", "doesn't work",
  "intermittent", "flaky", "weird behavior", "regression", "stack
  trace", "crash", "hangs", or any symptom report. Walks through
  reproduce -> hypothesize -> validate hypothesis -> fix root cause ->
  add regression test, and forbids "make the error go away" shortcuts
  (--no-verify, swallowing exceptions, deleting failing tests).
---

# Systematic debugging

Use this skill the moment any unexpected behavior surfaces — a test
failure, a stack trace, a misbehaving UI, an intermittent issue.
Resist the urge to "just try a fix"; ad-hoc fixes treat symptoms and
move the bug instead of removing it.

## When to invoke

Invoke on any of:

- Test fails (deterministic or flaky).
- Application crash, panic, or unhandled exception.
- Wrong output, wrong status code, wrong layout, wrong number.
- "It used to work" — i.e. a regression.
- "It works on my machine" — i.e. environment-sensitive behavior.
- A user-reported issue without a known root cause.

## The five steps

### 1. Reproduce

Get a deterministic case before doing anything else:

- A test command that fails every time it runs.
- A sequence of clicks / inputs that reproduces the bug in the
  running app.
- A curl invocation with exact headers and body that produces the
  wrong response.

If the bug is intermittent, your first job is to find the input that
makes it deterministic. Until you can reproduce on demand, you cannot
verify a fix — you can only hope.

### 2. Form a hypothesis

State what you believe the cause is, in one sentence, *before*
changing code:

> "I think the bug is that `parseConfig` returns nil when the file
> exists but is empty, and the caller doesn't check."

A hypothesis is **falsifiable**: there is an experiment whose result
will prove or disprove it. "It's probably a race condition" is not a
hypothesis — "the race is between goroutine A reading X and
goroutine B writing X without the mutex" is.

### 3. Validate the hypothesis

Before writing the fix, run the experiment that confirms the cause:

- Add a print/log at the suspected line; reproduce; check the value.
- Write a tiny test that exercises just the suspected behavior.
- Step through with a debugger.
- Reproduce with the suspected condition removed and confirm the
  bug disappears.

If the experiment disproves the hypothesis, **back up to step 2**.
The wrong fix to a misdiagnosed bug usually creates new bugs.

### 4. Fix the root cause, not the symptom

The fix addresses the *cause* the experiment confirmed:

- If the cause is "parseConfig returns nil", fix `parseConfig` (or
  fix the caller's contract — explicitly).
- If the cause is "missing mutex", add the mutex; do not just retry
  the failing operation.
- If the cause is "stale cache", invalidate the cache properly; do
  not lower the cache TTL to "almost never stale".

Beware the "make the error go away" shortcut catalog:

- `--no-verify`, `--no-gpg-sign` — bypass safety, don't fix the
  unsafe thing.
- `try { ... } catch { /* ignore */ }` — hide the failure, don't
  remove it.
- Deleting / `Skip()`-ing the failing test — kill the canary, not the
  gas leak.
- Bumping a timeout — the slow thing is still slow; you've just made
  the alarm later.
- Restarting / re-running until green — the next user gets the
  failure instead of you.

### 5. Add a regression test

A bugfix without a regression test is a bug deferred. Write a test
that:

- Fails on the pre-fix code (you've already done this in step 1's
  reproducer — capture it as a real test).
- Passes on the post-fix code.
- Lives in the suite forever, asserting the bug stays fixed.

Run the full suite to confirm the fix didn't break a sibling.

## When to escalate

Some bugs exceed the one-agent-one-session budget:

- Hypothesis space is exhausted (you've validated and disproved every
  idea you have).
- The risk of getting the fix wrong exceeds your confidence.
- The bug requires production-only data or coordination with another
  team.
- The reproducer requires environment access you don't have.

Escalation is not failure — it's the right call when the cost of a
wrong fix dominates. Write up what you tried, what you ruled out,
and what the next investigator should try first.

## Anti-patterns

- **"Probably a race condition"** as a verdict — that's a hypothesis,
  not a diagnosis. Validate it.
- **Reading the stack trace once and guessing** — read it twice;
  follow each frame; check what variables held what values.
- **Reverting unrelated changes** to make the symptom move — you've
  hidden the relationship, not fixed it.
- **Destructive recovery** (`git reset --hard`, `rm -rf node_modules`,
  rebuild the database) to clear an obstacle before understanding why
  the obstacle existed. The next person will hit it again.

## Hand-off

Once the fix is in and the regression test is green:

- Paste the regression test name + output as the verification
  evidence (`objective-verification` skill).
- Note the cause in the commit body so future debuggers see the
  pattern.
- If the bug class is broader than the one site you fixed (e.g. "any
  caller of parseConfig that doesn't check nil"), file a follow-up
  task to harden the rest.

## Doc pointers

If debugging an agent-driven workflow in a weft-managed project, call
`weft docs get --topic agent-supervision` for the supervision/escalation
surfaces and `weft docs get --topic multi-executor` for cross-executor
failure modes (escalation chains, gate timeouts, dispatch races).
