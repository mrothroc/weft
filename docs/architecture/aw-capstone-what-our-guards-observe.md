# AW capstone: what our guards observe

AW demonstrates selected syntactic, generated-content, staged-package and runtime
checks on their supplied inputs, together with discrimination for selected
violations. It does **not** establish complete observation of the guard family:
historical constraint and test-subject relationships remain unobserved,
conversational evidence has no repository source, and partial observers retain
population, semantic and execution-stage gaps. Some advertised target-level
proofs exercise only comparison code; generation can even erase the evidence
before comparison, and AW itself shipped a proof record that overstated its
evidence. **The release title, “what our guards actually observe,” is
broader than what shipped: the evidence establishes bounded observations, not
comprehensive knowledge of the family.**

This is a snapshot of `a7c62172`, measured on 2026-09-26, not a set of facts to
copy forward. The [map](guard-coverage-map.md) defines the bounded taxonomy;
the [inventory](guard-proof-inventory.md) describes proof mechanisms. Neither
is an exhaustive ontology or proof of every cell.
[ADR 0017](../adr/0017-a-guards-advertised-reach-suppresses-the-fix-for-its-gaps.md)
has **Status: Proposed; not operator-ratified**. Its warning about advertised
reach applies here, but its causal suppression prediction is not a measured
result of this capstone.

## Later verification changes (2026-10-17)

The observations below retain their recorded revisions; they describe historical
behavior. Private-snapshot generation subsequently removed the overwrite mechanism.
At `dd832ebdf`, a real-target probe refused an edited whole-file artifact and
preserved its SHA-256, while an omitted registered region still passed. The current
implementation derives region coverage from the registry and adds a real-target
selftest in a disposable repository. See the
[current proof inventory](guard-proof-inventory.md) for its scope. These changes
do not retroactively expand the historical measurements below.

## What remains unobserved

At `a7c62172`, counting the map's **classes** by their strongest observer gives
**25 = 1 yes (V12), 21 partial, 3 no**; **22** have at least a partial observer.
Counting **family/class cells** instead gives **425 = 1 yes + 73 partial +
351 no**, across **17 families**. The commands below reproduce those different
denominators. Sampled mutations do not validate the whole matrix.

The [empty classes](guard-coverage-map.md#uncovered-classes--the-ac4-deliverable)
are V01 (a schema constraint disappears with its cause), V02 (a retired test
subject leaves a passing assertion), and V03 (a conversational tally is asserted
as an in-tree fact). V01/V02 lack the historical relationship in their supplied
input; V03 lacks the source population itself. AG's recorded disposition and
AW-3's [measured reversal condition](ask-what-the-cleanup-removed.md#the-reversal-condition-measured)
remain the authority, not an instruction to add a general guard.

For the **21 partial classes at `a7c62172`**, these are the remaining boundaries;
the map's [keyed limitations](guard-coverage-map.md#partial-cell-limitations-and-remedy-directions)
identify the observer and missed case for each cell:

| Classes | What a green result still does not establish |
|---|---|
| V04–V08 | Complete scanner population; assertions that discriminate; remedies that affect their diagnosis; production reach from test reach; proof bound to the final revision. |
| V09–V11 | Current unregistered prose; semantic agreement beyond pinned phrases; actual handler invocation from a declaration. |
| V13–V15 | Total ordering for arbitrary SQL; correct encodings in every writer/legacy row; ownership across every syntax, root and exemption. |
| V16–V18 | Every advertised/consumed parameter direction and provider; every lifecycle entry; truthful returned and persisted outcomes on every failure path. |
| V19–V21 | Undeclared consumers and unselected modules/tags; tool identity in another shell; a runtime failure rate from a few successful runs. |
| V22–V24 | Every installed/served artifact; validity of an ad hoc negative probe; correctness of a claim that an existing observer is absent. |
| V25 | Preservation or observation of an edit discarded before the observer receives it. |

## Generated output: blindness and destruction are separate defects

**Outside the list: blind-and-documented.** The inventory's
[original blind arm](guard-proof-inventory.md#finding-verify-generated-is-blind-outside-generated_paths)
is output absent from `GENERATED_PATHS`. Registered doc regions may be observed
by `verify-doc-regions`; output neither registered there nor listed remains
unseen by both. AW did not fix that input boundary.

**Inside the list: destructive, documented, filed, not fixed in AW.** At
`a7c62172`, `verify-generated: generate` remains a `check-impl` prerequisite.
Plain `make check`, when it reaches generation, can overwrite a hand-edited
served document and then truthfully report the regenerated bytes clean. The
[V25 evidence](guard-coverage-map.md#supplemental-mutation-at-6fb04b1d-generated-edit-erased-before-comparison)
records the destructive witness at `6fb04b1d`; the existing follow-up is recorded
in the release record. The [whole-file generator](../../tools/gen-served-docs/main.go)
explains it.
This does not mean every edit to every listed file is overwritten: some
generators own only regions. Preserve original bytes and use a committed-clean
tree for regeneration. Dropping generation would also drop the source-versus-
committed comparison's purpose; that is not this capstone's remedy.

A planning-time premise for this capstone treated these defects as one,
replacing outside-list blindness with inside-list destruction. A final clean
status and exit zero cannot distinguish them.

## Proof defects and the delta that actually shipped

The inventory's Tier A means proof of the target's wiring, “as make invokes it.”
Its original labels for the following guards were **defects in the inventory**:

| Guard at `a7c62172` | What its named selftest actually proves | What it does not drive |
|---|---|---|
| `verify-generated` | `verify-generated-drift` on synthetic Git inputs and supplied pathspecs. | The target, its `generate` prerequisite, or actual `GENERATED_PATHS`. |
| `verify-bundled-package` | `verify-bundled-compare` on synthetic trees, inventories and caps. | The target's staging, real input population, cap lookup or binary exclusion. |
| `verify-golangci-lint-version` | The real pre-commit hook's failed/empty/malformed pin lookup handling. | The target or its installed-version comparison; the empty-index fixture exits before linting. |

The Makefile's “drives the SAME comparison code” comment is accurate. Sharing
that code does not pin its caller: replacing a target recipe with `true` would
not change the script selftest. The inventory rows are corrected in place.
Other A labels were **not audited for target wiring** by this capstone and are
not re-tiered or collectively endorsed.

For **enforcing prefix-target identities**, the association-based inventory
delta from `2e509ca0` to `a7c62172` is **17 → 19** with a named selftest,
**2 → 2** library-only (`lint-pending-purity`, `verify-doc-regions`), and
**3 → 1** without one. The original absent list was `verify-generated`,
`verify-bundled-package`, `verify-vendor`; AW added comparison discrimination
for the former pair. These are mechanism counts, not counts of proven wiring.

Auditing the *actual predicate* adds the wrongly attributed installed-version
proof to the missing list: **4 → 2 identified persistent-proof gaps**, namely
`verify-vendor` and `verify-golangci-lint-version` after AW. Vendor takes its skip
on this corpus; the version selftest exercises another predicate. This absence
finding is bounded to the Makefile, hook, scripts, tools and Go-test search below.
It does not assert complete branch coverage for the remaining guards. The
library-only pair still lacks persistent target-wiring proof: a changed test
selector can run nothing, and library assertions do not pin CLI exit mapping.
The second target probe below observed that mapping once; it adds evidence,
not a persistent mechanism or a tier upgrade.

## AW-3 and AW-5: disposition is not title fulfillment

AW-3 is **completed as a measured NO**, not cancelled. Its `a7c62172` diff changes
the cleanup record and map, and ships no mechanism. In the map's
historical-relationship sense, the removal class remains observable for **zero
artifacts**; AW-3 added **zero**. Existing comparison with `HEAD` does read prior
text, so “no guard reads prior state” is false. A textual difference does not
establish which lost invariant or former discrimination relationship mattered.
AW-3's title promising a prior-state observer is broader than its deliverable.

AW-5 concluded **class (b), representation change**; it built neither that
representation nor a semantic matcher. At `151549cb` and `a7c62172`, the guard
still checks **3 forbidden literals and 4 required anchors**, as it did at
`2e509ca0`. Its behavioral name is unchanged and still broader than its reach;
the [point-of-use comment](../../plugins/weft-sdlc/skill_content_test.go) states
that limit. Its title promising capability enrichment was not the outcome.

Replaying AW-5's original predicates against `a7c62172` reproduced **15 skill
files / 313 syntactic list items**, and **8/7/20/6 flagged items** for P1/P2/P3/P4
(**2.6%/2.2%/6.4%/1.9%** of that corpus). P1–P3 miss the witness; P4 catches it
but also flags the correct prohibition. These are corpus-specific false-positive
fractions under the reviewed legitimacy of the listed items, not a general
semantic error rate. Crucially, P4 catches **1 of 9 total trials**, including the
original witness: **0 of 8 additional paraphrases**, not “1 of 9 further” as the
task supplement claimed. This rejects those candidates, not every conceivable
budget-bounded predicate over prose.

## What AW removed, moved, or weakened

**AW weakened the truthfulness of its own proof record.** It created the
inventory, including the overclaimed generated, bundled and installed-version
Tier A labels, in `6fb04b1d` (AW-2), rather than merely inheriting them.
At `a7c62172`, that file's history contains only its creation commit. AW shipped
this overstatement two commits after merging ADR 0017 at `2e509ca0`: the release
about actual guard reach introduced a proof record whose advertised reach
exceeded its evidence. Nothing in the guard family caught those claims;
source review in this capstone did. The history commands below establish the
record's origin and ordering.

The final merged diff contains no removed enforcing predicate, old test function,
embedded skill subject, forbidden phrase/reason pair or required anchor/reason
pair. This is a source comparison, supported by literal mutations below, not an
inference from a green suite. At `6fb04b1d`, the Makefile diff's **42 deleted
lines** comprise **2 replaced membership lines**, **10 generated-comparison
lines**, and **30 bundled-comparison lines** moved into scripts. Existing target
names, prerequisites and generated paths remain; no allowlist was widened.

Comparing the old recipes with the final scripts preserves **3 generated and
11 bundled echo templates** after Make's dollar escaping is decoded. That does
not establish unchanged behavior in all cases: explicit operational failures
now have their own diagnostics/status, and moving the bundled cap lookup before
comparison changes which diagnostic appears first when both fail. The extraction
prose's blanket “same messages/exit codes” claim therefore overstates preservation;
the later fixes in the same commit explain the differences.

`verify-generated-drift` deliberately uses explicit Git statuses rather than
blanket `set -e`; its comments and `6fb04b1d` explain that diff's exit one is a
normal drift outcome. The bundled extraction's transient fail-open was fixed
before merge. Neither is evidence that the final generated script was weakened.

AW-5 already collapsed whitespace in **both body and pattern** at `2e509ca0`.
Its shared helpers preserve that behavior; the release index's “widened
whitespace” claim is wrong. The new sibling pins literal membership and firing.
No renamed target/test strands ADR 0017 or the searched docs citations at
`a7c62172`. These checks could catch literal loss, but no automatic check here
proved the truth of the inventory's reach claims; source review exposed them.

## Independent cell observations

These are **two independent draws at `a7c62172`** on the same
implementation—not independent implementations. Both saved bytes, asserted a
real diff, captured observer status unpiped, restored by copy and checked SHA-256.
The no-cell controls ran in the same harness as their negative observation.

| Cell | First draw | Second draw |
|---|---|---|
| **No F8/V03** | Invented conversational tally in the embedded coordinator skill: package test exit **0**; each literal control **1**, restored suite **0**. | Different tally: **0**; literal control **1**, naming the phrase; restored **0**. |
| **Partial F3/V09** | Outside-region fact changed: docregions command **0**; inside-region change **1** via `go run`, `stale_region` HIGH; restored **0**. | Actual `make verify-doc-regions`: outside **0**, inside **2** (entrypoint `exit_code:1`, same finding), restored **0**. |
| **Yes F4/V12** | Real comparison script rejects inventory newline drift **1**. Actual Make target with its extra-doc seam: baseline **0**, added staged input **2**, restored **0**. | Actual Make target with a line appended to committed staged `docs/dependency-management.md`: **0/2/0**, naming the changed file. |

F4/V12 is necessarily reused: it is the only yes cell in the `a7c62172` matrix;
AW-1's mutation used `plugin.yaml`. The other cells differ from AW-1's samples.
Both draws also injected each of the **3 forbidden literals at `a7c62172`**:
all failed with their named `retired pre-claim instruction` diagnostic and
restored green. The second draw tested the embedded-newline spelling as well.

To repeat the observations, use an isolated checkout at `a7c62172` and set
`repo` to its absolute path. For each arm, save the input with `cp`, record its
SHA-256, assert `diff -q` reports a change, redirect observer output to a file
and read its exit status before inspecting that file. Restore from the saved
bytes and verify the hash before the next arm. Do not run regeneration while
an input is mutated.

- **F8/V03 and literal controls:** append a fabricated conversational tally to
  `plugins/weft-sdlc/skills/coordinator-task-discipline.md`, then run
  `go test "$repo/plugins/weft-sdlc" -count=1`. In the same harness, after
  restoration, inject each of `before spawning the subagent`,
  `spawn N subagents only after all claims succeed`, and
  ``run `tasks action=claim` for every task`` separately. The second draw also
  placed a newline between `before` and `spawning`. The tally passes; each
  literal fails naming that phrase; the restored package passes.
- **F3/V09:** in `internal/mcp/docs/platform-overview.md`, change the unmarked
  `four composable primitives` to `ninety-nine composable primitives`. Restore,
  then change `direct gate protocol advertises:` inside the registered region
  to `direct gate protocol advertises no gates:`. From `repo`, the first draw
  ran `go run "$repo/plugins/weft-local/internal/tools/docregions" verify`;
  the second ran `make -C "$repo" verify-doc-regions`. Restore and rerun.
- **F4/V12, comparison arm:** stage real source into a temporary `fresh` root
  with `STAGE_BUNDLED_OUT_ROOT="$fresh" "$repo/internal/scripts/stage-bundled-package"`.
  Copy `internal/plugin/bundled/{staged,inventory.json}` into a temporary `copy`
  root and remove only the copied `staged/weft-local/bin/weft-local` runtime
  binary if present. From `repo`, obtain `cap` with
  `go run "$repo/internal/scripts/bundledcap"`. Run
  `"$repo/internal/scripts/verify-bundled-compare" "$fresh/staged" "$copy/staged" "$fresh/inventory.json" "$copy/inventory.json" "$cap"`
  before, during and after appending a newline to the copied inventory.
- **F4/V12, target arms:** run `make -C "$repo" verify-bundled-package` before,
  during and after each mutation. The first draw sets
  `STAGE_BUNDLED_SELFTEST_EXTRA_DOC_DIR` to the same temporary input directory
  throughout: a `.txt` fixture is ignored at baseline, renamed `.md` and given
  an extra line for the red arm, then restored. The second draw appends a line
  to `internal/plugin/bundled/staged/weft-local/docs/dependency-management.md`
  and restores its saved bytes. Neither arm invokes generation in the worktree.

A one-time observation is not a newly shipped regression test.

## Re-derive the snapshot

Set `repo` to an absolute checkout path. These commands read the named commits;
they do not assume today's worktree is the measured revision.

```sh
repo=/absolute/path/to/weft
python3 - "$repo" <<'PY'
import collections, re, subprocess, sys
r = sys.argv[1]
def read(c, p):
    return subprocess.check_output(['git', '-C', r, 'show', c+':'+p], text=True)
for c in ['2e509ca0', '6fb04b1d', 'a7c62172']:
    s = read(c, 'Makefile')
    names = re.findall(r'^((?:lint|verify)-[\w-]+):', s, re.M)
    checks = [n for n in names if not n.endswith('-selftest')]
    guards = [n for n in checks if n != 'lint-core-purity-host-test-report']
    unit = {'lint-pending-purity', 'verify-doc-regions'}
    paired = [n for n in guards if
        ('lint-core-purity-host-test-selftest' if n == 'lint-core-purity'
         else n+'-selftest') in names]
    print(c, 'prefix definitions/nonself/selftest/enforcing',
          len(names), len(checks), len(names)-len(checks), len(guards))
    print('all selftest targets', len(re.findall(r'^[\w-]+-selftest:', s, re.M)),
          'PHONY declarations', len(re.findall(r'^\.PHONY:', s, re.M)))
    print('associated/library-only/absent', len(paired), len(unit),
          [n for n in guards if n not in paired and n not in unit])
s = read('a7c62172', 'docs/architecture/guard-coverage-map.md')
cells, cols = {}, None
for line in s.splitlines():
    if line.startswith('| Family |'):
        cols = [v.strip() for v in line.strip('|').split('|')[1:]]
    elif cols and re.match(r'^\| F\d+ \|', line):
        vals = [v.strip() for v in line.strip('|').split('|')]
        for c, v in zip(cols, vals[1:]):
            cells[vals[0], c] = 'partial' if v.startswith('partially') else v
classes = {c: max((v for (f, k), v in cells.items() if k == c),
                 key={'no': 0, 'partial': 1, 'yes': 2}.get)
           for f, c in cells}
print('a7c62172 families/classes/cells', len({f for f, c in cells}),
      len(classes), len(cells))
print('classes', collections.Counter(classes.values()),
      'cells', collections.Counter(cells.values()))
PY
```

For **prefix-target definition lines / non-selftests / selftests / enforcing
targets**, this prints **44/23/21/22 at `2e509ca0`**, and **46/23/23/22 at
`6fb04b1d` and `a7c62172`**. Every revision has **5 `.PHONY` declarations**.
Counting **all selftest targets**, including staging, instead gives **22 → 24**.
The enforcing definition excludes the leading-dash informational report but
includes conditional/dormant definitions; it is not the active CI population.
Inspect the recipes to validate that exclusion and the proof association:

```sh
git -C "$repo" show a7c62172:Makefile
git -C "$repo" show a7c62172:.githooks/pre-commit
git -C "$repo" grep -n -i golangci a7c62172 -- '*_test.go' .githooks internal/scripts tools test
git -C "$repo" diff --numstat 6fb04b1d^ 6fb04b1d -- Makefile
git -C "$repo" diff 6fb04b1d^ 6fb04b1d -- Makefile internal/scripts
git -C "$repo" diff 2e509ca0 151549cb -- plugins/weft-sdlc/skill_content_test.go
git -C "$repo" show a7c62172:plugins/weft-sdlc/skill_content_test.go
git -C "$repo" show --format= --name-status a7c62172
git -C "$repo" grep -n -E 'verify-generated|verify-bundled|TestCoordinatorTaskDiscipline_' a7c62172 -- docs
git -C "$repo" log a7c62172 --oneline -- docs/architecture/guard-proof-inventory.md
git -C "$repo" show --format= --name-status 6fb04b1d -- docs/architecture/guard-proof-inventory.md
git -C "$repo" log --reverse --oneline 2e509ca0^..6fb04b1d
```

The AW-5 corpus fractions and paraphrase trial counts above were replayed from
AW-5's original harness against `a7c62172`. That harness and trial corpus are not
in the tree: **those specific counts are not reproducible from the repository**
and are recorded as a measured snapshot. They must not be promoted to a
repository-reproducible proof. The source commands above independently establish
literal/anchor preservation; the mutation instructions establish current firing.

At `a7c62172`, `make check` covers nested workspace modules through
`check-modules`; `make test` is root-only.
