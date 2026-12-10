---
name: brainstorming
description: >-
  Use BEFORE any creative or design work — creating a feature, adding
  functionality, modifying behavior, building a component, introducing
  a new abstraction. Triggers on phrases like "build X", "add a
  feature", "let's design", "how should this work", "I'm thinking
  about", "what if we", "create a", or any request that opens with
  intent rather than a specific bug or mechanical refactor. Forces
  three short questions (what is the user trying to accomplish, what
  does success look like, what is the simplest path) before any
  implementation starts.
---

# Brainstorming — explore intent before code

Use this skill before any creative work begins: before writing code,
before drafting PLAN.md, before opening files. The goal is to make
the implicit explicit so the rest of the work targets the right
problem.

## When to invoke

Invoke whenever the user's request is intent-shaped, not
specification-shaped:

- "Build / add / create / design / introduce X."
- "I want a way to ...", "I'm thinking about ...", "what if we ..."
- "How should this work?", "let's design", "let's plan"
- A new feature, a new component, a new abstraction, a new flow.

## When to skip

Skip when the work is mechanical and the intent is unambiguous:

- A bugfix with a clear reproducer (skip to `systematic-debugging` /
  `tdd-cycle`).
- A purely mechanical refactor (rename, move file, extract helper)
  with no behavior change.
- A follow-up to an already-brainstormed plan whose scope hasn't
  shifted.

## The three questions

Before any code is written, get explicit answers to:

### 1. What is the user trying to accomplish?

Not what they asked for verbatim — what they're *trying to do*. The
literal request often hides a higher-level goal that admits a simpler
solution.

If the user asked for a sortable table, ask: do they need to find a
specific row? (Maybe filtering is enough.) Do they need to compare
multiple rows? (Maybe a chart is better.) Do they need to export the
data? (Maybe the table is a side quest.)

### 2. What does success look like?

A concrete, observable signal. "Users can do X without filing a
ticket" is better than "users are happy". "API returns 200 with
correct payload" is better than "endpoint works".

This becomes the Success Criteria in PLAN.md and the assertion in
the first test of the TDD cycle.

### 3. What is the simplest path that meets the success criteria?

Resist the urge to design for hypothetical future requirements.
Three similar lines of code beat one premature abstraction. A single
file that does the job beats a new package. A direct dependency beats
an extracted interface that has only one implementation.

If you find yourself adding flexibility "in case we need it later",
you do not need it now. Future-you can add the seam when the second
caller appears.

## Anti-patterns

- **Don't elaborate beyond what was asked.** If the user asked for
  one button, do not propose four buttons and a settings page.
- **Don't design for hypothetical futures.** YAGNI — you aren't
  gonna need it. Build for the requirement on the table.
- **Don't introduce abstractions before the third occurrence.** Two
  similar things might just be two similar things; three is a
  pattern.
- **Don't propose a new framework / library / pattern as the answer
  to a small question.** The cost of new tooling is paid by every
  future maintainer.
- **Don't skip this step under time pressure.** Time pressure is
  exactly when explicit intent matters most — implicit intent under
  time pressure produces work that gets thrown away.

## Hand-off

Once the three questions have explicit answers:

- The "what they're trying to accomplish" line is the Objective in
  PLAN.md.
- The "what success looks like" answer is the Success Criteria.
- The "simplest path" answer is the Technical Design.

Hand off to the `plan-structure` skill (for multi-step work) or to
the `tdd-cycle` skill (for a one-step change) and start writing.

## Doc pointers

If your intent exploration produces an architectural decision worth
preserving, call `weft docs get --topic design-documents` for weft's
convention on storing design records linked to tasks.
