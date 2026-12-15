# Mutation proof — how to show a check actually discriminates

A check nobody has watched **fail** is not a proven check. Break the property it
guards, watch it fail with the expected message, restore, watch it pass, and keep
both transcripts. This document is the method, and the ways it has gone wrong in
this repository.

Related method documents: [reachability-proof-method.md](reachability-proof-method.md)
(which instrument answers "is this symbol dead"), and
[guard-proof-inventory.md](guard-proof-inventory.md) (which of this repository's
guards have a proof, and at which tier).

## Why a green is not enough

Instances where "the test is green" was false comfort:

- a `diff -qr -x 'weft-local'` that pruned 100% of the tree it was diffing (`-x`
  matches basenames at every depth);
- a test asserting a hard-coded constant, thereby locking in the defect it should
  have caught;
- a lint blind to camelCase columns — `ORDER BY createdAt` evaded it entirely;
- ownership tests that stayed green under **both** mutations of the predicate they
  claimed to guard, because the call sites discarded the predicate's error;
- a `rowid` tiebreak applied to a site, marked fixed, and incapable of fixing that
  site's actual defect.

Corollaries: a *surprising* mutation result usually means your model of the defect
is wrong, not just your confidence. Three passes cannot distinguish a flake from a
20% failure rate, so when a decision depends on the rate, measure it
([maintainer-guide.md § Proportionate verification](../maintainer-guide.md#proportionate-verification)). And your own shell can manufacture a confident
wrong answer: `tail`/`head` truncating evidence, a pipe masking an exit status
(`$?` is the last stage's), a stale checkout.

## Assert the mutation applied

`perl`/`sed` exit 0 on zero substitutions. A pattern that matches nothing changes
nothing, compiles, and the test **passes** — a transcript identical to a successful
proof. Worse, it argues the wrong way: a mutant that compiles and passes reads as
"the test does not discriminate", which is confident evidence against working code.

```bash
cp "$SRC" "$BAK"; perl -0pi -e 's/OLD/NEW/' "$SRC"
diff -q "$SRC" "$BAK" >/dev/null && { echo "MUTATION DID NOT APPLY"; cp "$BAK" "$SRC"; exit 1; }
```

Match the **smallest distinctive substring**, never a line with assumed indentation:
gofmt alignment drifts between writing a harness and running it. `diff` always
works; a byte-count delta cannot see a reordering mutation. Restore from saved
bytes, never with `git checkout`/`git reset` — worktrees share one git common dir,
and those commands reach state outside your file.

## Ways a green lies

- **A test can assert the defect.** A config test pinning a dead model id; a fixture
  where both arms landed on the same state, so the assertion passed with *and*
  without the fix; a test named `"execution timeout fails task and returns nil"`.
  Such a test goes red when the defect is fixed — **that is the correct outcome.**
  Do not weaken the fix to keep it green; record why the old assertion existed.
- **`dupl` is structurally hostile to discriminating tests.** A discriminating pair
  shares its setup and differs in one variable, which *is* near-duplicate code. The
  cheapest way to silence the lint is to delete an arm. Factor to a table, then assert
  both case names still appear and pass in `-v` output.
- **A refactor between proof and commit invalidates the proof**, including one a lint
  hook forced on you. The same holds for an amend or a rebase: a green certifies the
  tree you ran, not the one you pushed. Re-run afterwards.
- **An arm count overstates coverage unless each refusal branch has a mutant that
  only its own arm catches.** Arms run in sequence and share fixtures, so an arm
  written for branch X can be satisfied by branch Y failing first. Neutering one
  branch then leaves the whole selftest green. The fix has two halves, and the second
  is the one that gets omitted: build fixtures where *exactly one* command fails, and
  **order isolating arms before shared-failure arms**, or the shared arm reports first
  and the isolating arm never speaks.
- **A proof of a shared script is not a proof of the target.** A selftest that drives
  the guard's extracted comparison script (rather than a reimplementation) is better
  than a copy — but it skips the target's prerequisites and argument wiring, so it
  cannot see a defect that lives there. [guard-proof-inventory.md](guard-proof-inventory.md)
  records the tiers and the rows that were overclaimed.
- **Blindness and self-healing destruction look identical.** A guard whose
  prerequisite regenerates its input will overwrite a discrepancy and then truthfully
  report none: rc 0 and a clean `git status`, exactly as if it had never seen the
  discrepancy. The remedies are opposite (a richer input vs. refusing before
  regenerating), and only file **content** captured before and after the run tells
  them apart.
- **One guard's run can invalidate the next probe.** When a guard mutates the tree,
  a second guard run afterwards measures the first guard's output, not the condition
  you introduced. Re-establish the mutation independently for each arm.
- **A selftest that proves a refusal must emit the refusal.** Its passing output
  contains `ERROR:` lines. Read the exit status from its own file; never grep a log
  for `ERROR` to decide whether something failed.
- **A redundant mechanism hides its sibling's mutant.** When two mechanisms produce
  the same observable outcome, removing one leaves an end-to-end test green. Skipping
  the engine termination helper's KILL phase did not fail the unified dispatch
  capstone, because the standard library's wait-delay kill and the per-PID cleanup of
  owned descendants still removed the engine; a fixture child placed in the engine's
  process group was removed by that cleanup too. Prove the mechanism where it is the
  only owner (its unit tests), mutate the end-to-end test against the outcome it can
  see (here: disable termination altogether), and write the boundary into the test's
  comment ([e2e-capstones.md](e2e-capstones.md#unified-dispatch-one-workflow-through-every-placement)).
- **A red for the wrong reason is not a red.** A mutant whose test fails somewhere
  other than its intended assertion has proven nothing about that assertion. Check
  that the failure names the intended witness. One mutation runner's sandbox denied
  `/bin/ps`, so mutants failed in teardown's process census instead of on their
  assertions; a red count looked complete while one mutant would in fact have
  passed. Rerun under a runner that permits the instruments the test needs, with an
  unmutated positive control under the same runner.

- **A passing control is not a detection.** A mutant counts as caught only when
  someone ran the test with the mutation applied and saw it fail on the intended
  assertion. A mutant the runner could not conclude (a sandbox denial, a timeout)
  is *unproven*, even when the same test passes on unmodified code: that pass shows
  the test runs, nothing more. Report it as unproven, or run it yourself and quote
  the failing assertion. One land-admission check was first reported as covered on
  exactly that inference; applying the mutation by hand took a minute and produced
  the real evidence.
- **A fixture that claims "unchanged" must be captured before the edit.** A golden
  written from the edited code agrees with it by construction. Capture it by running
  the existing inputs at the base commit, and say in the change how it was captured.
  A golden over a pure function also says nothing about the path that calls it: one
  change kept its gate-level golden green while rerouting every caller through a
  different transaction. Pin the path as well (which functions run, in which order).

## Instruments that have given confident wrong answers here

- **Substring probes.** `verify-x` matches inside `verify-x-selftest`; use an
  exact-word match (`tr ' ' '\n' | grep -qx`). A `.PHONY` list may span several
  lines, so a `head -1` probe silently under-counts.
- **Single-line greps on prose.** Wrapped sentences and typographic quotes defeat a
  literal grep. Collapse whitespace on both sides and carry a negative control, or
  the probe cannot distinguish "absent" from "my matcher is broken".
- **Counts without a commit and a noun.** Five honest, different numbers existed for
  one Makefile in one release (target lines, `.PHONY` tokens, non-selftest targets,
  guards that can refuse, and the same after a merge). A count is a measurement of a
  population at a revision; state both, or state the enumerating command instead.
- **Go test-log timestamps.** A failing test's `t.Errorf`/`t.Logf` output is
  buffered and flushed at completion, so those lines carry flush times. They
  establish order, never elapsed time.
- **A timestamp overlap.** A disturbance and a build can share a wall-clock window
  and run on different machines. Match the execution host as well as the time.

## Verifying a merge: which version landed?

After a rebase-and-amend cycle, two versions of a change can satisfy the same
symbol probe. Use three probes:

1. **positive** — the new behaviour is present;
2. **negative** — a string unique to the version you did *not* ship returns zero;
3. **instrument control** — the *same* negative pattern where it legitimately still
   matches returns non-zero.

Probe 3 is the one usually skipped and the one that makes probe 2 mean anything.
Run it hardest when the negative tells you what you want to hear: a broken probe
returning the desired answer is far more dangerous than one that surprises you.
After a squash merge the branch is no longer an ancestor of main, so compare content,
not ancestry.

## The direction of a failure predicts whether it is caught

Across one release's measurement errors, probes that failed in the **reassuring**
direction (a wrong "present", a wrong "zero") produced conclusions that survived,
while probes that failed **loudly** (a refused edit, an unmatched pattern) corrected
themselves at no cost. Prefer instruments that fail closed on a pattern they cannot
match.
