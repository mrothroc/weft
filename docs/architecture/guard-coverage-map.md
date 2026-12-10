# Guard coverage: the empty cells

Measured against `2e509ca0` on 2026-09-26. This is an observation map, not a
proposal to add guards. Its taxonomy comes from recorded failures; its verdicts
are judgments about supplied inputs and execution stages, not generated facts.
Re-run the membership commands below when the tree changes.

The original measurements remain pinned to `2e509ca0`. Later evidence is
identified separately: pre-publication PR #1223
merged as `151549cb`; the selftest work previously identified by `6c386576`
merged through pre-publication PR #1224 as
`6fb04b1d`, the checkout used for this revision. Its target-level selftests and
stage additions are not retroactively credited to the original map. The
supplemental V25 cell below was measured at `6fb04b1d`.

## Later verification changes (2026-10-17)

The observations below retain their recorded revisions; they describe historical
behavior. Private-snapshot generation subsequently removed the overwrite mechanism.
At `dd832ebdf`, a real-target probe refused an edited whole-file artifact and
preserved its SHA-256, while an omitted registered region still passed. The current
implementation derives region coverage from the registry and adds a real-target
selftest in a disposable repository. See the
[current proof inventory](guard-proof-inventory.md) for its scope. These changes
do not retroactively expand the historical measurements below.

## Uncovered and partial gaps

### Highest-severity partial gap: plain `make check` can discard uncommitted work

**V25 is partial, but its missed case destroys the evidence.** At `6fb04b1d`,
`verify-generated` depends on `generate` and is an exact-token prerequisite of
`check-impl`. Plain `make check` therefore reaches the same destructive path:
generation overwrites the measured hand-edited served document, then the drift
comparison reports the regenerated state clean. This is the primary verification
command silently discarding uncommitted work, not merely a surprising manual
guard invocation. The claim applies when execution reaches regeneration; it
does not claim every file in `GENERATED_PATHS` is overwritten in full.

This is the map's only measured cell where the candidate mechanisms are
**observationally identical at the reassuring result, yet the remedy direction
inverts**. Both blindness and destruction can report no discrepancy; neither
an exit code nor a final Git status establishes what happened to the original
content. The initial probes stopped at that shared observation.

| Candidate mechanism | Descriptive remedy direction for this partial cell |
|---|---|
| Blindness: the discrepancy survives outside the observer's input | Richer input so the observer can see it. |
| Destruction: regeneration removes the discrepancy before comparison | Refusal before regeneration, while the original input still exists. |

That distinction required content observations across execution, with the
[independent mutation arms and registered-region control](#supplemental-mutation-at-6fb04b1d-generated-edit-erased-before-comparison)
below. These are directions, not a proposed guard or implementation. Generation
is also what makes generator-versus-committed drift detectable: dropping that
prerequisite would trade this defect for the guard's actual purpose.

### Uncovered classes — the AC4 deliverable

**These classes have no observer in the mapped families with their current
inputs.** The absence of an observer is not an instruction to build one.

| Class | Why no observer: exactly one classification | decision | Input boundary |
|---|---|---|---|
| **V01 — A formerly materialized schema constraint disappears with its cause** | **(a) No supplied artifact exposes the historical relationship.** | **recorded** — [AG decision](ask-what-the-cleanup-removed.md#decision-do-not-build-a-guard-for-this) | The former derived constraint is not supplied alongside the current schema. Regeneration can agree with a source that has lost the constraint. |
| **V02 — A test's former subject retires while its assertion keeps passing** | **(a) No supplied artifact exposes the former discrimination relationship.** | **recorded** — [AG decision](ask-what-the-cleanup-removed.md#decision-do-not-build-a-guard-for-this) | Current pass/fail does not say whether the same refusal path still caused it. A parser rejection can replace the contract refusal the test originally exercised. |
| **V03 — A conversational premise-refutation tally is asserted as an in-tree fact** | **(c) Its source is not in the tree.** | **recorded** — [AG's missing-source analysis](ask-what-the-cleanup-removed.md#the-control-that-did-work) | There is no repository ledger of the conversational population. A generator has no source to reconstruct; this is not closeable by a guard over this tree. |

For (a), the missing prerequisite is richer input, not another predicate over the
same input. For (c), even that source is absent from the tree. Classification
(b) would mean an artifact already exposes an entirely unobserved class but no
deployable check expresses it. No whole-class empty row measured here earns
(b); partially observed classes belong in the matrix and its remedy directions,
not in this list. A future empty row should say `decision: none on record` if
no decision can be found, rather than silently borrowing AG's disposition.

AG deliberately decided against a general guard for its removal family. Its
[reversal condition](ask-what-the-cleanup-removed.md#decision-do-not-build-a-guard-for-this)
requires a checkable property that flags the recorded instances across their
different surfaces, demonstrated on this corpus without signal-burying false
positives. This map cites that decision; it does not reopen it. Individually
pinning a discovered site does not establish general historical observation. That
reversal condition was tested on 2026-09-26 and not met; the firing and
sensitivity numbers are in
[the measured record](ask-what-the-cleanup-removed.md#the-reversal-condition-measured).

**The prose/checklist disagreement recorded alongside these absences is
partially covered, not empty.** It has literal content tests and agentic prose
review. Its unguarded document population and paraphrase gap are V10 below.
Omitting that instance from the intake description hid a different verdict;
putting it in this uncovered list would repeat the error.

### Distinguishing missing input from an unexpressed check

The boundary between (a) and (b) needs an experiment on the supplied input,
not an inference from a guard's name. If violating and compliant cases have the
same representation, another predicate over that representation cannot
distinguish them: (a) requires richer input. If the artifact exposes the
difference, the question is instead whether a deployable check can express it.

The operative-step corpus measurement in pre-publication PR #1223
provides a concrete vocabulary boundary. Its claim-token predicates, including
the broadest token-presence candidate, all missed a step ordering the prohibited
act without using that token. No predicate restricted to recognizing that
vocabulary can recognize the missing wording; supplying more variants of the
same token does not supply the semantic relationship. That is an (a)-shaped
input failure **for the token-only representation**, not proof that the full
prose artifact lacks the information.

The experiment's P4 candidate is why (a) was **rejected for the full prose
artifact**: armed with the witness's own wording, it did hit the violation.
It missed further paraphrases and also flagged **the correct prohibition** as
a violation. That polarity error is worse than a bare false-positive rate
reveals: flagging the rule itself trains readers to dismiss the check's output.
The corpus exposes both an expressibility limit of the token projection and
the inadequacy of a witness-specific phrase extension. V10 remains partial,
governed by AC3b; this experiment does not move it into the AC4 uncovered list,
design a replacement, or reopen AG's recorded decision.

## What a cell means

`yes` means the named family observes the bounded class on its stated input and
stage. `partially [key]` means there is a concrete observer but the keyed limitation
remains. `no` means that family supplies no observation of that class; it does
not mean the class is globally empty. Every partial key below has a missed case
and a **partial-row remedy direction**, distinct from classifications (a)/(b)/(c).
Directions describe the missing input, scope or proof, not a proposed new guard.

The matrix measures capability when invoked. A skipped hook, an unmatched CI
event, an unselected provider or an unevaluated workflow edge supplies no
observation in that run. A warning/report is distinguished from enforcement.
The class is the actual defect, not its guard's reassuring name. A scanner
catching a known spelling is not a semantic proof about every spelling.

Agentic review is included: [ADR 0016](../adr/0016-a-verification-surface-must-be-shown-expressible-before-it-is-built.md)
records why reading prose can carry process-bearing obligations that artifact
links cannot. This does not grant reviewers unprovided history, a conversation
ledger or guaranteed detection. [Code review's documented input](code-review-invocation.md)
is provider-dependent; this measurement does not inspect an external provider's
implementation. AG's “no observer” concerns the missing relationships, not the
possibility that an informed person can discover them by asking a new question.

“No guard reads prior state” would be false. `verify-generated` compares with
`HEAD`; changed-issue lint and acceptance checks also inspect Git information.
What is not supplied is **the historical materialized schema constraint, or a
test's former discrimination relationship**. Those are narrower absences than
“Git is never read.”

### Observation, stage and proof are separate axes

| Axis | Question | Evidence for `verify-bundled-package` |
|---|---|---|
| Observation | Does this guard observe this bounded violation class? | F4/V12's direct mutation at `2e509ca0` made the target refuse nonbinary staged drift, then pass after restoration. That verdict stands. |
| Stage | Which invocation actually runs that observation? | The target is selected by `check-impl` and pre-push; a particular run still needs its own execution evidence. |
| Discriminating proof | Does the claimed proof mechanism detect a broken refusal branch? | `TestInventory_MatchesEmbedFS` is not that proof. Later selftests and branch-isolation mutations are separate evidence in pre-publication PR #1224. |

[`TestInventory_MatchesEmbedFS`](../../internal/plugin/bundled/bundled_test.go)
calls `Inventory()`, walks the embedded filesystem, and compares the results.
It mutates nothing. That consistency assertion can remain green if the target's
refusal logic is disabled. Neither an adjacent test nor a selftest's existence
establishes discrimination. Conversely, questioning that claimed proof does not
refute the directly measured F4/V12 observation.

**An arm count overstates coverage unless each refusal branch has a mutant
that only its own arm catches.** The [recorded isolation failure](guard-proof-inventory.md#finding-verify-generated-is-blind-outside-generated_paths)
left a selftest green after an operational branch was neutered: an unrelated
branch's failure satisfied its arms. Isolating the branches exposed that gap.
The measurement has not established this isolation property for the pre-existing
selftests as a population; their names and arm counts earn no such credit.
The later proof mechanisms do not make the historical map a proof-coverage map.

Extraction adds another reason to keep these axes separate. The preserved
diagnostics of `verify-generated` and `verify-bundled-package` remain
byte-identical, but pre-publication PR #1224 records
an introduced and repaired fail-open during extraction. Message equality is
not behavior equality. The current
[`verify-generated-drift`](../../internal/scripts/verify-generated-drift)
deliberately uses `set -u` and captures command statuses explicitly: blanket
`set -e` would abort before their interpretation. Its isolated refusal arms,
not the absence or presence of that shell option alone, supply the relevant
proof. This is not an outstanding fail-open finding.

### Preserve the condition each observer receives

An observer can change its own input. Exit status and final Git status do not
establish what happened to the bytes that existed before it ran. Record content
before and after; when comparing guards, independently re-establish the mutation
for each invocation. Otherwise a later guard measures its predecessor's output.
The [V25 measurement](#supplemental-mutation-at-6fb04b1d-generated-edit-erased-before-comparison)
shows why this is necessary: regeneration erased the violation before a
comparison truthfully reported its new state clean.

## Stage membership is not observation

**Read the body after locating the target. A property can be enforced through a
different target.** The worked example is
`lint-core-purity-host-test-report`: it is informational and absent from
`check-impl`, but [the enforce path](../../tools/lint-core-purity/cli_report.go)
calls `runHostTestEnforce`, using the same `scanHostTestImports` machinery.
`lint-core-purity` runs that path in CI and pre-push. The
[enforce/report tests](../../tools/lint-core-purity/host_test_enforce_test.go)
distinguish a rejecting scan from a successful report. Target absence did **not**
establish property absence. This inference error was reproduced during this
measurement; it is recorded as V24 without attributing it to a person.

The report also fixes the inventory noun: non-selftest `lint-*`/`verify-*`
**targets** are not synonymous with **enforcing guards**. Its `-go run …`
recipe has a leading dash that makes make ignore command failure, so this
invocation cannot refuse. Counting that informational
target as enforcing would overstate admission coverage even though its scan
observes a property. Enumeration below reports targets, not enforcing guards.

Likewise, **`make check` covers the nested workspace modules**: its
[`check-impl` prerequisite](../../Makefile) includes `check-modules`, which derives
modules from `go.work`, runs their tests, and refuses an empty nested-module
population. `make test`, a root `go list ./...`, and a root `go build ./...` remain
root-module-only. The intake AC incorrectly assigned that narrower reach to
`make check` itself. That is reach advertised as absent, the mirror of
[ADR 0017's](../adr/0017-a-guards-advertised-reach-suppresses-the-fix-for-its-gaps.md)
overclaim. The ADR's status at this measurement is **Proposed; not
operator-ratified**; its general suppression prediction is not a measured causal
result.

The later accepted validation supplies runtime evidence as well as that static
membership reading. The 2026-09-26 run, from 12:47:42 to 13:03:16 PDT, returned
status `0` under `go1.24.4 darwin/arm64`, matching the `go.work` toolchain pin.
Its captured output includes `ok wefthq.dev/weft/core/worker` and
`==> go test ./... in ./sdlc-contract`. The fresh targeted root, core and
sdlc-contract runs also returned `0`; `test/e2e` completed in `379.612s`, with
no `FAIL` lines in the full log. Earlier full-check and module captures are
void because their execution window overlapped external process termination;
an exit code alone cannot distinguish a disturbed run from a valid one.

Other stage distinctions that change interpretation:

- Pre-commit selects staged Go **paths**, then reads working-file lengths. An
  untouched over-cap file is invisible there; the whole-tree pre-push/CI scanner
  observes it subject to the shared exclusions. This is a commit-stage gap,
  not a globally empty class. [Hook bodies](../../.githooks/pre-push) record it.
- Pre-commit's pin lookup runs before the Go-only early exit; its installed
  linter/version/config checks run later, and a missing linter is explicitly
  skipped. The similarly named Make target is a prerequisite of manual `lint`,
  not CI. Its selftest does not make the live version target a CI prerequisite.
- Vendor verification has a pre-push/manual stage but passes without a vendor
  directory. It observes no present vendor population in that branch.
- CI delegates to `make check`; it does not run every target in the Makefile.
  Hooks require installation. The [workflow](../../.github/workflows/ci.yml) and
  [hook bodies](../../.githooks/pre-commit), not target names, establish scheduling.

## Re-derive membership without copying inventories

Run from the repository root. This prints the target population and exact
prerequisite membership; counts stay in command output, not standing prose:

```sh
python3 - <<'PYMAKE'
from pathlib import Path
import re
s = Path('Makefile').read_text()
all_targets = re.findall(r'^((?:lint|verify)-[A-Za-z0-9_-]+):', s, re.M)
targets = [t for t in all_targets if not t.endswith('-selftest')]
selftests = [t for t in all_targets if t.endswith('-selftest')]
check = set(re.search(r'^check-impl:(.*)$', s, re.M).group(1).split())
print('non-selftest targets', len(targets), 'prefixed selftest targets', len(selftests))
for target in targets:
    print(target, 'direct-check-prerequisite' if target in check else 'not-direct')
PYMAKE
rg '^[A-Za-z0-9_-]+-selftest:' Makefile
rg -n '^make |go vet|golangci|file_length' .githooks/pre-commit .githooks/pre-push
rg -n '^check-impl:|^check-modules:|^test:|^vet:|^parity-suite:' Makefile
cat .github/workflows/ci.yml
```

Use exact tokens, not a substring test: searching for a target also finds its
`-selftest` sibling. Read recipes for transitive calls and inline predicates;
the command labels only *direct* prerequisites. Hook inline version checks are
not another invocation of the identically purposed Make target.

The gate sources contribute different things:

- [`core/process/gate_inventory.go`](../../core/process/gate_inventory.go) defines
  the inventory contract and validates supplied binding membership.
- [`internal/plugin/gate_inventory.go`](../../internal/plugin/gate_inventory.go)
  collects declarations from selected/enabled owners. It reads bundle gate names
  and the selected **review** component's vocabulary, not the local manifest's
  legacy **gates** category list.

Both are mechanisms: opaque names arrive from callers/manifests.
**Zero is established by reading the body, not by a zero grep.** Their existence
is not a name-bearing contribution.

Keep executable catalog identifiers, manifest gate-type categories, in-process
registry keys, returned gate names, and workflow bindings distinct. These are
separate representations with overlap, not an additive total. The
characterization table's `registryKey` and `wantName` are not interchangeable;
its process/family context also matters. `bundle.gates` republishes the catalog,
not a new set of implementations. Declarations do not prove callable handlers,
as [the authoring-surface model](gate-authoring-surfaces.md) explains.

```sh
python3 - <<'PYCATALOG'
from pathlib import Path
import re
s = Path('plugins/weft-local/internal/gatecatalog/catalog.go').read_text()
values = dict(re.findall(r'^\s*(\w+)\s*=\s*"([^"]+)"', s, re.M))
refs = re.findall(r'\{Name:\s*(\w+),', s)
assert refs and all(ref in values for ref in refs)
print('catalog entries', len(refs))
for ref in refs:
    print(ref, '=>', values[ref])
PYCATALOG
rg 'registryKey: "' plugins/weft-local/internal/runtimeinit/gate_catalog_characterization_test.go
rg 'handles_gate_types:' plugins/weft-local/plugin.yaml
sed -n '/BEGIN generated executable gate inventory/,/END generated executable gate inventory/p' plugins/weft-local/plugin.yaml
rg -n '^\s+gate:' sdlc-contract/workflows/*.yaml .weft/process.yaml
cat plugins/weft-local/internal/runtimeinit/workflow_gate_resolution_test.go
cat plugins/weft-local/pluginserver/bridge_gate_registry.go
```

The catalog command resolves `Entries` identifiers to their constants; a literal
search restricted to `Entries` misses its representation. Canonical lifecycle
bindings and this repository's project override are both inspected because the
active workflow determines the transition stage.

## Observation families and their stages

P1 denotes Makefile observers; P2 denotes SDLC gates; P3 denotes test observers.
P6 is agentic review, counted once through its P2 provider route. Hooks and CI
are stages, not extra guard populations. Runtime diagnostics supplement these
with observations unavailable to CI. Family membership is obtained by the
commands and linked source bodies, not a frozen list of target names.

| Key | Input family / population | Membership source and execution stage |
|---|---|---|
| F1 | Post-state Go AST, imports, selected SQL/wire strings / P1 | Makefile `go run ./tools/lint-*` and purity script recipes; check-impl for selected targets, purity also pre-push. Read each scanner's roots, waivers and exclusions. |
| F2 | Post-state prose paths, tokens and topic references / P1 | `rg -n '^lint-(docs|skill|comment)|internal/scripts/lint-docs' Makefile`; selected CI targets, provenance scanner also pre-commit. |
| F3 | Registered region and generated-artifact round trip / P1 + P2 | `cat .weft/doc-generators.yaml`; Makefile generation/path recipes; `docsCurrentGate.Check`. CI, generation at pre-push, selected workflow/direct gate. Regeneration changes working bytes before comparison; see V25. |
| F4 | Nonbinary staged package/source comparison / P1 | Makefile bundled verification recipe and staging script; CI/pre-push. Runtime binary is exempt from the byte comparison. |
| F5 | Module, formatter and tool environment / P1 | `rg -n '^verify-(module|golangci)|^lint-gofmt:|^lint:|^check-modules:' Makefile`; module/formatter CI, version check manual lint. |
| F6 | Selected staged paths and changed-package issues / inline hook | `cat .githooks/pre-commit`; commit only. Working content, Go early exit and optional diff-scoped linter delimit reach. |
| F7 | Whole-tree line lengths / P1 | `cat internal/scripts/lint-file-length internal/scripts/file-length-config.sh`; CI/pre-push, excluding generated and allowlisted files. |
| F8 | Post-state tests, characterization, content assertions, capstones / P3 | `git ls-files '*_test.go'`; Makefile test/parity/integration/module recipes. CI or targeted invocation; tags and filters select subjects. |
| F9 | Seeded selftest inputs and guard verdicts / P3 linked to P1 | `rg '^[A-Za-z0-9_-]+-selftest:' Makefile`, then recipe bodies; selected CI prerequisites. Overlaps F8 where implemented as Go tests; not an independent coverage vote. |
| F10 | Static declaration/binding comparison / P2 + P3 | Inventory mechanisms, manifest/YAML and resolution test above; workflow authoring/load/dispatch and tests. No handler execution proof. |
| F11 | Supplied document structure and evidence presence / local P2 | Catalog evidence contracts and gateprovider/runtimeinit/pluginserver factories; direct or bound gate/review. Structural approval is not semantic review. |
| F12 | Workspace build/test commands and acceptance references / local P2 | `rg -n 'Check|Diff|New.*Runner' plugins/weft-local/runtimegates plugins/weft-local/internal/gates/verification plugins/weft-local/internal/gates/acceptance`; selected transition/direct invocation. |
| F13 | Current lifecycle, store and worktree evidence / P2 | `cat plugins/weft-local/internal/runtimeinit/gates_lifecycle.go`; gateprovider/internal gates and their service callers; selected lifecycle transitions. |
| F14 | Prose and source read by an agentic reviewer / P6 via P2 | Review routing plus [invocation contract](code-review-invocation.md), [ADR 0016](../adr/0016-a-verification-surface-must-be-shown-expressible-before-it-is-built.md); explicit/routed plan, design and code reviews. Provider and supplied inputs matter. |
| F15 | Installed artifact and runtime identity / runtime supplement | [Freshness/provenance surfaces](host-binary-staleness.md) and their named implementations; live MCP or operator CLI, not an observation of all installations from CI. |
| F16 | Conditional vendor regeneration / P1 | Makefile vendor recipe; pre-push/manual, inactive without vendor input. |
| F17 | Informational host-test import scan / P1 | Report recipe and `scanHostTestImports`; manual/nonblocking. Its enforcing sibling is F1. |

## Failure-derived classes

V01–V03 and their instances are above. The following classes have at least a
partial observer. References describe recorded failures, not assertions that
those historical defects still exist at this revision. Codes are cross-reference
keys, not a count of a stable source population.

| Class | Real instance supporting the class |
|---|---|
| V04 — Scanner population or recognizer differs from its claimed reach | The newline guard/probe/harness cases below; basename-pruning in [`verify-bundled-package`](../../Makefile); camelCase ordering missed before pre-publication PR #1035. Also the catalog representation and Git/toolchain population errors below. |
| V05 — Test asserts the defect or does not distinguish outcomes | Dead-model pin pre-publication PR #1189, coincident-state fixture pre-publication PR #1188 and pre-publication PR #1198, timeout-return assertion pre-publication PR #1190, ownership predicate pre-publication PR #1048. Deleting a discriminating arm to appease duplicate-code lint has the same outcome. |
| V06 — Applied remedy cannot affect the diagnosed defect | The rowid tiebreak cannot repair unequal timestamp values' lexical inversion: [timestamp encoding](timestamp-encoding.md), pre-publication PR #1037. |
| V07 — Test reach is mistaken for production reach | Live `IsTransientGateError` path surviving a panic probe, and the opposite test-only construction case: [reachability method](reachability-proof-method.md). |
| V08 — Evidence belongs to the wrong revision or predates a proof-changing refactor | Merge probe matching a comment, negative pattern excluding digits, and post-proof refactor recorded in the local mutation-proof/merge-verification orientation; portable context: [commit-bound verification](../../sdlc-contract/docs/release-deploy-ceremony.md), pre-publication PR #1212. |
| V09 — Derivable fact is copied into prose and becomes stale | Schema-version and ADR-ratification summaries in local orientation; generated regions drifting in pre-publication PR #1122, corrected/guarded in pre-publication PR #1126; [enforcement-fact spike](skill-enforcement-fact-guard-spike.md). |
| V10 — Operative prose contradicts its surrounding narrative or code | AG's [prose/checklist instance](ask-what-the-cleanup-removed.md#the-instances); literal/paraphrase cell measured at `2e509ca0` below. The change from pre-publication PR #1223, merged as `151549cb`, adds mutation-backed regression evidence and the guard's own [reach comment](../../plugins/weft-sdlc/skill_content_test.go) explaining its semantic limit under ADR 0016. |
| V11 — Declared or advertised enforcement exceeds executable stage reach | Worker skipped provider activation; declaration versus callability: [authoring surfaces](gate-authoring-surfaces.md), pre-publication PR #1147 and pre-publication PR #1148. |
| V12 — Nonbinary staged package or inventory differs from its generating source | Source-only schema changes shipped stale help in pre-publication PR #1010 and pre-publication PR #1011; [bundled staging](bundled-plugins.md#bundled-staging-the-drift-you-can-merge). Installed state is separately V22. |
| V13 — Timestamp-leading SQL has no total order for equal timestamps | See pre-publication PR #1025 and the [tiebreak scanner](../../tools/lint-order-by-tiebreak/main.go). |
| V14 — Timestamp text order differs from chronological order | [Encoding defect and write paths](timestamp-encoding.md), pre-publication PR #1040, pre-publication PR #1049, and pre-publication PR #1062. |
| V15 — Domain ownership leaks through imports, vocabulary, schema or wire mirrors | Quest tables in the SDLC store: [table-ownership history](../../tools/lint-table-ownership/main.go); duplicated protocol vocabulary: [daemon constant history](../../tools/lint-daemon-method-consts/main.go); [domain extraction](domain-extraction-final-state.md). |
| V16 — An advertised parameter is unconsumed or unavailable through a required surface | See pre-publication PR #1120, AG suppression retirement, and deploy-surface incidents in [CLI/MCP parity tests](../../internal/cli/pluginproxy/cli_mcp_parameter_parity_test.go). |
| V17 — An alternate lifecycle entry bypasses a prerequisite | Direct-update bypass pre-publication PR #1186; [ADR 0001](../adr/0001-design-primer-authorship-continuity.md) records how pre-claiming removes a later check's subject. |
| V18 — Failure or inability to evaluate becomes success or loses its disposition | Timeout pre-publication PR #1190, missing audit pre-publication PR #1174 and pre-publication PR #1176, startup pre-publication PR #1185, unevaluated score pre-publication PR #1182. |
| V19 — Workspace success hides missing standalone dependencies or module tests | Core's undeclared dependency pre-publication PR #1170; root-only commands in the [reachability method](reachability-proof-method.md). |
| V20 — Ambient tool differs from the declared formatter/linter policy | [Canonical formatter ADR](../adr/0005-canonical-gofmt-toolchain.md), pre-publication PR #1129 through pre-publication PR #1134. |
| V21 — Fixture scheduling or observation produces a false signal | Fabricated timing calibration pre-publication PR #1082, signal before state pre-publication PR #1085, missing SQLite busy timeout pre-publication PR #1137. |
| V22 — Correct checkout differs from installed/served bytes or selected provider | [Documentation provenance ADR](../adr/0013-documentation-precedence-and-provenance.md), stale host pre-publication PR #1158, installed assets pre-publication PR #1157. |
| V23 — A broken instrument agrees with the correct answer by accident | The guessed-name zero replayed below; [reachability controls](reachability-proof-method.md#search-traps-that-make-the-grep-half-useless) explain why absence without a known-live control is not evidence. Distinct from V04: re-obtaining the same answer does not validate the instrument. |
| V24 — Existing observation is advertised as absent | This measurement's intake claimed root-only `make check`, inferred absent host-test observation from an unscheduled report target, and nearly inferred unrun phases from absent names in a build log. The [Makefile](../../Makefile), [shared enforce scan](../../tools/lint-core-purity/cli_report.go) and runtime evidence above refute those substitutions. This is the underclaim mirror of V11. |
| V25 — Uncommitted hand edit to a generated documentation artifact | Supplemental measurement at `6fb04b1d`: `verify-generated` erased an edit before reporting clean, while an independently established registered-region mutation made `verify-doc-regions` refuse. [Captured arms and ordering control](#supplemental-mutation-at-6fb04b1d-generated-edit-erased-before-comparison); [whole-file generator](../../tools/gen-served-docs/main.go). |

### Errors produced by this measurement itself

#### Honest counts expose a reporting error without a broken instrument

The cleanest teaching case is stronger than the probe failures: **each counting
instrument worked and each result was honest**. Confusion arose only when a
bare integer was reported without the sampled population and revision. This
isolates the defect to naming, rather than reducing the lesson to checking
the instrument. These are revision-bound observations, not a current inventory:

| Population counted | At `2e509ca0` | At `6fb04b1d` |
|---|---:|---:|
| `lint-*`/`verify-*` target-definition lines | 44 | 46 |
| `lint-*`/`verify-*` tokens on the first `.PHONY` declaration | 43 | 45 |
| Non-selftest `lint-*`/`verify-*` target definitions | 23 | 23 |
| Enforcing `lint-*`/`verify-*` targets, excluding the failure-ignoring report | 22 | 22 |
| `lint-*`/`verify-*` selftest target definitions | 21 | 23 |

At both `2e509ca0` and `6fb04b1d`, `.PHONY` is declared on **five declaration
lines**; `verify-doc-regions` occurs on **Makefile line 87**, never **line 1**.
Consequently, `head -1` honestly samples the first declaration but silently
misses a `check-impl` prerequisite if reported as the whole inventory. Scanning
all declarations and deduplicating tokens has a different noun again. The
informational report's failure-ignoring command separately explains why
non-selftest target definitions and enforcing targets differ.

The target-definition and selftest populations changed **within this release**,
between the named revisions. Even an honestly labelled count without its
revision would already be stale. This is the concrete AC6 reason for the
lightweight path: naming the enumerating command is the only stable form for
membership; a fixed number is evidence only about its named population and
revision. Reproduce the observations without freezing a live inventory:

```sh
python3 - <<'PYPOPULATIONS'
import re
import subprocess
for revision in ('2e509ca0', '6fb04b1d'):
    source = subprocess.check_output(['git', 'show', revision + ':Makefile'], text=True)
    definitions = re.findall(r'^((?:lint|verify)-[A-Za-z0-9_-]+):', source, re.M)
    nonself = [name for name in definitions if not name.endswith('-selftest')]
    declarations = [(line, text) for line, text in enumerate(source.splitlines(), 1)
                    if text.startswith('.PHONY:')]
    first = [name for name in declarations[0][1].split()[1:]
             if re.match(r'^(lint|verify)-', name)]
    all_phony = {name for _, text in declarations for name in text.split()[1:]
                 if re.match(r'^(lint|verify)-', name)}
    print(revision, 'target-definition lines', len(definitions),
          'selftest definitions', len(definitions) - len(nonself),
          'non-selftest definitions', len(nonself),
          'first-PHONY tokens', len(first), 'all-PHONY unique tokens', len(all_phony))
    print(revision, 'PHONY declarations', len(declarations),
          'verify-doc-regions declaration lines',
          [line for line, text in declarations if 'verify-doc-regions' in text.split()[1:]])
    # Enforcement needs the body, not another membership count.
    report = re.search(r'^lint-core-purity-host-test-report:\n(\t[^\n]+)', source, re.M)
    assert report and report.group(1).lstrip().startswith('-go run ')
    print(revision, 'failure-ignoring report command', report.group(1).strip())
PYPOPULATIONS
```

#### Why the substitution recurs

**A membership test is cheap and reading the body is not.** Under time pressure,
the cheap instrument can be substituted while the more expensive claim is
reported. This measurement reproduced that substitution across inventories,
wrapped prose, workspace discovery and build logs. Recognizing the substitution
is more useful than memorizing the individual failures.

**The direction in which a probe fails predicts whether it gets caught.**
Prefer a probe that **fails closed on a pattern it cannot match**: report an
unestablished observation, rather than treating an unvalidated negative as
evidence. Check the same instrument on a known-visible case and a negative
control. An alarming mismatch can trigger investigation; a reassuring answer
can survive as a wrong conclusion.

#### Instrument failures: a newline inside a pattern

This release recorded the same boundary on a guard, a probe and a verification
harness, discovered independently. Their failure directions differ:

| Surface | Measurement and consequence | Failure direction |
|---|---|---|
| Guard | In pre-publication PR #1223's pattern-side-collapse mutation, the coordinator guard stayed green with a dead embedded-newline entry. `TestCoordinatorTaskDiscipline_ForbiddenLiteralsStillDiscriminate` alone rejected the affected re-wrap arm; restoration returned it to green. | Silent at the guard; the regression test supplies the missing signal. This was a mutation, not a shipped defect at `2e509ca0`. |
| Probe | A single-line `grep -F` reported a wrapped AC sentence absent. Whitespace-collapsed inspection found it; an unrelated negative control remained absent. | Alarming: the false absence provoked a correction. |
| Harness | A heredoc split an embedded newline in test literals, so mutation arms injected fragments and stayed green. That output read as evidence that a working guard did not fire; implausible simultaneous control failures exposed the injection error. | Reassuring: a malformed experiment produced confident evidence against working code. |

The guard's source settles an important revision distinction: `2e509ca0`
already normalized both body and pattern. The change from pre-publication PR #1223
extracted that behavior and made its discrimination permanent. Describing it as
a newly fixed shipped newline defect would repeat the mistaken reading that
the mutation and regression test corrected. An absent phrase and a dead
pattern give the guard the same green observation; an instrument exercising
the pattern from outside that guard distinguishes them.

The other direction checks agree with this principle. A guessed alternation
and a substring stage probe returned reassuring wrong answers; a read-back
that lowercased its subject but mismatched its query would have driven a
redundant edit. A visually identical variation-selector mismatch made an edit
refuse instead. The refusal exposed the byte mismatch before a change could
be claimed. These are properties of the measurements, not their operators.

#### Membership substitutions on other surfaces

The failed inventory instrument was a guessed alternation passed to `grep -cE`.
It counted matching **lines**, selected only guessed names, and mixed gate
representations. The very same probe gave the correct empty answer on mechanism
files without being able to establish it. Correct-by-accident agreement is V23;
under-enumerating the catalog is V04. Reproduce the distinction without treating
its outputs as an inventory:

```sh
# Historical broken probe: a prior-selected intersection, NOT an enumeration.
for source in core/process/gate_inventory.go internal/plugin/gate_inventory.go \
  plugins/weft-local/internal/gatecatalog/catalog.go \
  plugins/weft-local/internal/runtimeinit/gate_catalog_characterization_test.go
do
  printf '%s\n' "$source"
  grep -cE '"(review_clean|design_review|code_review|acceptance_check|verification|docs_current|release_shipped)"' "$source"
done
# Compare with identifier resolution and registry-key extraction above;
# establish the mechanism contribution by reading its construction path.
```

A separate substring probe falsely included a live version target because its
selftest was scheduled. These are measurements of an instrument's limitations,
not accusations about its operator. The accidental zero is why the no-cell
mutation below has a failing control in the **same harness invocation**.

The workspace supplied another instance: `.go` evidence under gitignored
`scratch/` was invisible to ordinary `git status` but discovered as packages by
`go vet ./...`. Renaming the evidence to a non-Go suffix removed that accidental
input. Git membership did not describe toolchain membership. The disturbed
full-check run containing that diagnostic is void as validation; the input
selection mistake remains a recorded measurement error.

The accepted full-check log then exposed the same substitution on a build
surface. Searching it for capstone test names and the strings
`verify-doc-regions` or `check-modules` returned no matches and nearly became
a claim that those phases had not run. Nonverbose `go test` prints package
results, not individual test names; a Make target can print its command's
effects without printing its own name. The doc-region verify invocation and
its successful JSON result, the end-to-end package result, and the nested-module
lines provide the actual observations. **Absence of a target name in a log is
not absence of the target running.** This does not turn a package result into
an individual-test transcript; the selected command and source determine that
scope.

The skill population is also measured rather than copied into this document:

```sh
python3 - <<'PYSKILLS'
from pathlib import Path
import re
base = Path('plugins/weft-sdlc')
shipped = {p.name for p in (base / 'skills').glob('*.md')}
subjects = set(re.findall(r'skills/([a-z-]+\.md)', (base / 'skill_content_test.go').read_text()))
assert subjects and subjects <= shipped
print('shipped', len(shipped), 'content-test subjects', len(subjects))
print('not named by content tests:', *sorted(shipped - subjects), sep='\n')
PYSKILLS
rg -n 'ReadFile|skills/' plugins/weft-sdlc -g '*test.go'
```

Read the other tests too: filesystem readability, manifest membership and
nonempty bodies do not observe narrative/checklist agreement. **Content tests
cover selected shipped skills; the other skills can contradict themselves while
those tests stay green.** Within a selected skill, paraphrases also escape the
literal predicate. These are separate population and semantic misses. The
partial-row direction is to extend the existing content check's subject
population where its predicate applies; this does not promise semantic
contradiction detection or reopen AG's general no-guard decision.

### A disposition demonstrated at the guard

pre-publication PR #1223, merged as `151549cb`,
separates an expressible wrapping property from semantic interpretation. Its
shared `collapseForPhraseMatch` and `forbiddenPhraseAppears` preserve
normalization on both sides; its permanent regression test proves the wrapped
entries still discriminate. That expands the **proof of reach**, not the
coordinator guard's already-normalized matching behavior at `2e509ca0`.

The [reach comment on `TestCoordinatorTaskDiscipline_ExecutorClaimsItsOwnTask`](../../plugins/weft-sdlc/skill_content_test.go)
states the remaining semantic narrowness beside the predicate, calls the
semantic reach change a representation change under ADR 0016, and explicitly
warns that adding a synonym only arms the matcher against one witness. The
commit deliberately leaves that change unbuilt. This is the constructive
disposition: prove the expressible boundary and state the declined boundary
in place. V10's partial verdict now has the source comment, the measured
literal/paraphrase arms, and the permanent regression as supporting evidence;
none claims general prose agreement.

## Matrix: inputs against recorded classes

The panels cover every family/class pair. Keys in partial cells resolve to the
limitations table immediately after the panels. Test-family cells are summaries
of the indicated existing tests, not claims that every test in that family
observes the class. In particular F8/V01 is a no-cell supported by a bounded
package-suite mutation; it is not a claim that every test in the repository was
executed under that mutant. F12 describes the command/reference predicate; when
it delegates to a real test suite, that suite's semantic observations are F8,
not additional independent evidence. F14 partials describe expressibility in the
reviewer's available prose/source input, not a mutation-measured detection rate.

### Historical loss and instrument limits

| Family | V01 | V02 | V03 | V04 | V05 | V06 |
|---|---|---|---|---|---|---|
| F1 | no | no | no | partially [scan] | no | no |
| F2 | no | no | no | partially [textscope] | no | no |
| F3 | no | no | no | no | no | no |
| F4 | no | no | no | no | no | no |
| F5 | no | no | no | no | no | no |
| F6 | no | no | no | no | no | no |
| F7 | no | no | no | no | no | no |
| F8 | no | no | no | partially [test4] | partially [test5] | partially [test6] |
| F9 | no | no | no | partially [seed] | no | no |
| F10 | no | no | no | no | no | no |
| F11 | no | no | no | no | no | no |
| F12 | no | no | no | no | no | no |
| F13 | no | no | no | no | no | no |
| F14 | no | no | no | partially [review4] | partially [review5] | partially [review6] |
| F15 | no | no | no | no | no | no |
| F16 | no | no | no | no | no | no |
| F17 | no | no | no | no | no | no |

### Reach, prose and staging

| Family | V07 | V08 | V09 | V10 | V11 | V12 |
|---|---|---|---|---|---|---|
| F1 | no | no | no | no | no | no |
| F2 | no | no | partially [textfacts] | no | no | no |
| F3 | no | no | partially [regions] | no | no | no |
| F4 | no | no | no | no | no | yes |
| F5 | no | no | no | no | no | no |
| F6 | no | no | no | no | no | no |
| F7 | no | no | no | no | no | no |
| F8 | no | partially [test8] | partially [test9] | partially [test10] | partially [test11] | partially [test12] |
| F9 | no | no | no | no | no | no |
| F10 | no | no | no | no | partially [declarations] | no |
| F11 | no | no | no | no | no | no |
| F12 | no | no | no | no | no | no |
| F13 | no | partially [currentevidence] | no | no | no | no |
| F14 | partially [review7] | partially [review8] | partially [review9] | partially [review10] | partially [review11] | partially [review12] |
| F15 | no | partially [identity] | no | no | no | no |
| F16 | no | no | no | no | no | no |
| F17 | no | no | no | no | no | no |

### Runtime and domain contracts

| Family | V13 | V14 | V15 | V16 | V17 | V18 |
|---|---|---|---|---|---|---|
| F1 | partially [order] | partially [time] | partially [boundary] | no | no | no |
| F2 | no | no | partially [textboundary] | no | no | no |
| F3 | no | no | no | no | no | no |
| F4 | no | no | no | no | no | no |
| F5 | no | no | no | no | no | no |
| F6 | no | no | no | no | no | no |
| F7 | no | no | no | no | no | no |
| F8 | partially [test13] | partially [test14] | partially [test15] | partially [test16] | partially [test17] | partially [test18] |
| F9 | partially [seedorder] | partially [seedtime] | partially [seedboundary] | no | no | no |
| F10 | no | no | no | no | no | no |
| F11 | no | no | no | no | no | partially [structure] |
| F12 | no | no | no | no | no | partially [workspace] |
| F13 | no | no | no | no | partially [edges] | partially [outcomes] |
| F14 | partially [review13] | partially [review14] | partially [review15] | partially [review16] | partially [review17] | partially [review18] |
| F15 | no | no | no | no | no | partially [freshness] |
| F16 | no | no | no | no | no | no |
| F17 | no | no | partially [report] | no | no | no |

### Environment, identity and measurement

| Family | V19 | V20 | V21 | V22 | V23 | V24 |
|---|---|---|---|---|---|---|
| F1 | no | no | no | no | no | no |
| F2 | no | no | no | no | no | no |
| F3 | no | no | no | no | no | no |
| F4 | no | no | no | no | no | no |
| F5 | partially [modules] | partially [tools] | no | no | no | no |
| F6 | no | partially [hook] | no | no | no | no |
| F7 | no | no | no | no | no | no |
| F8 | partially [test19] | partially [test20] | partially [test21] | partially [test22] | partially [test23] | no |
| F9 | partially [seedmodule] | partially [seedtool] | no | no | partially [seed] | no |
| F10 | no | no | no | no | no | no |
| F11 | no | no | no | no | no | no |
| F12 | partially [rootmodule] | no | no | no | no | no |
| F13 | no | no | no | no | no | no |
| F14 | partially [review19] | partially [review20] | partially [review21] | partially [review22] | partially [review23] | partially [review24] |
| F15 | no | no | no | partially [identity] | no | no |
| F16 | no | no | no | no | no | no |
| F17 | no | no | no | no | no | no |


### Supplemental generated-document cell at `6fb04b1d`

This panel adds V25 without re-dating the original matrix. F3 is supported by
its direct mutation/control below; the other partials are input analysis of the
named existing observers, not additional mutation runs. A proof of a comparison
branch does not prove preservation of the input before regeneration.

| Family | V25 |
|---|---|
| F1 | no |
| F2 | no |
| F3 | partially [generatededit] |
| F4 | partially [stageddocedit] |
| F5 | no |
| F6 | no |
| F7 | no |
| F8 | partially [servededit] |
| F9 | no |
| F10 | no |
| F11 | no |
| F12 | no |
| F13 | no |
| F14 | partially [review25] |
| F15 | no |
| F16 | no |
| F17 | no |

## Partial-cell limitations and remedy directions

These directions apply only to partial cells. They are not AC4 classifications
and do not specify a new guard. Shared keys mean the same input limitation
applies to each referenced cell.

| Key | What it misses | Direction for the partial row |
|---|---|---|
| scan | Nonvacuity checks detect empty/failed scans, not omitted nonempty subsets or every lexical form. | Compare the real subject population and seed missed forms in the existing proof surface. |
| order | Recognized literal timestamp keys lack a second key; dynamic SQL and second-key uniqueness remain unproved. | Distinguish literal recognition from runtime ordering evidence. |
| time | Recognized formatting calls are checked; arbitrary encoders and external legacy values remain outside the write-path rule. | Trace the actual persisted representation and its readers. |
| boundary | Each import, vocabulary, schema or wire rule has roots, exemptions and syntactic limits; none proves all ownership. | Use the relevant existing rule for each boundary and retain its exclusions. |
| textscope | Selected text scopes and nonvacuity checks cannot discover all semantically relevant documents. | Compare supplied subjects with shipped artifacts. |
| textfacts | Tokens, references and paths can be validated while an unregistered prose claim stays stale. | Keep source-derived facts in the existing registered representation where applicable. |
| textboundary | Selected forbidden vocabulary is observed, not all semantic domain coupling in prose. | Retain semantic review for the unexpressed boundary. |
| regions | Only registered regions and generated paths are compared; other prose may disagree with source. | Use current source references for unregistered prose and existing generation for derivable regions. |
| generatededit | Declared regions of registered targets are checked; an out-of-region edit can go unreported and regeneration can erase it before comparison. | Distinguish a missing read from generator ownership and preserve the pre-run bytes when interpreting the existing checks. |
| stageddocedit | The staged comparison observes nonbinary bundled documentation drift, not all generated documentation or an edit overwritten upstream. | Keep the artifact comparison scoped to its supplied staged bytes. |
| servededit | `TestServedDoc_MatchesCanonical` compares this served copy with its source, but a later invocation cannot inspect an edit already overwritten by regeneration. | Attribute this existing observer to the pre- or post-regeneration input it actually receives. |
| review25 | Review can inspect a supplied edit and its generator ownership, but cannot inspect discarded working bytes that were never supplied. | Keep the original edit and its authority distinct from the regenerated result in the review evidence. |
| modules | Declared workspace modules are tested/built/vetted; undeclared external consumers are not. | State the workspace and standalone module boundaries separately. |
| tools | Pinned formatter/module checks run in CI; the installed golangci version target does not. | Attribute tool evidence to its actual executable and invocation stage. |
| hook | Go-only and changed-issue scope omit other packages/issues; a missing linter can skip the check. | Keep the hook result scoped; whole-workspace evidence comes from its separate existing command. |
| seed | Existing selftests reject known offenders and some vacuous scans, not every absent subject or misleading zero. | Pair the actual negative observation with a known-visible positive control. |
| seedorder | Seeded ordering clauses cover recognized cases, not arbitrary dynamic SQL or key uniqueness. | Keep fixture recognition and actual query behavior distinct. |
| seedtime | Seeded formatter cases cover specified encodings, not every external writer or historical row. | Keep scanner discrimination separate from persisted data validation. |
| seedboundary | Boundary fixtures exercise specified offenders, not every syntax or excluded directory. | Describe the seeded boundary separately from the scanner population. |
| seedmodule | Synthetic missing production/test dependencies are exercised, not every dependency/consumer topology. | Retain standalone real-module evidence alongside the fixture proof. |
| seedtool | Pin lookup and formatter fixtures do not establish that every live tool invocation uses the pin. | Separate proof of lookup logic from live executable identity. |
| declarations | Name membership is checked; callable handlers, selected routing and actual evaluation are not established. | Follow the selected runtime route in addition to the declaration. |
| structure | Missing sections or empty evidence are visible; structurally complete nonsense and false evidence can pass. | Supply semantic review or behavioral evidence, not just presence. |
| workspace | Build/test failures can reject; an unsound suite or environmental INFO pass cannot establish the claimed behavior. | Read the command result and its environmental scope. |
| rootmodule | The direct verification gate does not establish all modules in a multi-module workspace. | Retain explicit module-level evidence and distinguish it from make check. |
| currentevidence | Current worktree/store status does not bind a manual proof or all review history to the submitted revision. | Bind the reported evidence to the revision it actually measured. |
| edges | Selected service/transition prerequisites reject known violations; alternate routes and disabled/waived policy differ. | Verify the actual entry path and governing policy. |
| outcomes | Current required lifecycle/review evidence is checked, not truth of every successful payload or historical causal chain. | Keep outcome, policy action and persisted evidence distinct. |
| identity | Selected build/asset/provenance comparisons cannot attest every installation or an arbitrary proof transcript. | Name the selected authority and measured revision or bytes. |
| freshness | Freshness refusal handles stale/unverifiable identity, not all operational or review failure classes. | Do not generalize identity admission into successful execution. |
| report | The manual scan can report host-test imports but cannot refuse; it observes no other domain boundary. | Use its existing enforcing sibling for admission evidence. |
| test4 | Fixture and characterization tests cover discovered scanner gaps, not all omitted populations. | Keep controls for the actual scanner input being claimed. |
| test5 | Specific outcome pairs now discriminate; ordinary green tests do not evaluate whether other assertions are decorative. | Preserve both discriminating arms and repeat proof after changing an assertion. |
| test6 | Timestamp regressions expose the recorded mismatched remedy, not whether every proposed remedy affects its diagnosis. | Measure the failing property itself, not the presence of a changed line. |
| test8 | Selected provenance/review fixtures bind some identities, not every manual proof after a refactor. | Repeat the relevant proof against the final changed subject. |
| test9 | Content and generation fixtures pin selected facts, not every hand-maintained summary. | Read current authorities for claims outside the pinned population. |
| test10 | F8/V10 was measured at `2e509ca0`; unlisted skills and contradictory paraphrases pass outside literal reach. The change from pre-publication PR #1223 pins discrimination and states this limit in the [guard's reach comment](../../plugins/weft-sdlc/skill_content_test.go). | Extend the existing check population where its predicate applies; semantic agreement still requires review. |
| test11 | Routing/activation and opt-out fixtures cover selected install shapes, not every declared handler or stage. | Attribute successful evaluation to the actual owner and route. |
| test12 | Bundled package fixtures exercise specific package properties, not the whole source/staged comparison on every run. | Use the existing full staged comparison for the bounded V12 claim. |
| test13 | Known equal-timestamp cases are exercised; arbitrary dynamic query forms and uniqueness are not. | Use representative ordering behavior for the query being changed. |
| test14 | Fixed-width and selected storage tests do not inspect every legacy row or external writer. | Keep write-format and data-population evidence separate. |
| test15 | Parity/schema/import fixtures exercise known boundaries, not every domain leak. | Report which boundary the test actually observes. |
| test16 | Advertised-to-consumed and bundled CLI/MCP tests omit reverse advertisement, types and installed external schemas. | Name the direction and provider of the existing contract test. |
| test17 | Regression tests cover known alternate routes, not all possible entry paths or configurations. | Include the changed entry route in existing lifecycle verification. |
| test18 | Timeout/startup/audit/score regressions pin specific failure channels, not all success-shaped lies. | Trace the returned and persisted outcome for the affected path. |
| test19 | Module-related fixtures do not change root go test traversal; selected runner/tag scope still matters. | Report the executing module and command. |
| test20 | Tool-policy fixtures do not attest the tool selected in a different shell. | Capture the actual Go/tool version for the reported run. |
| test21 | Corrected synchronization fixtures reduce known races; a few successful runs do not measure a flake rate. | Observe completion at the asserted state and measure rates when needed. |
| test22 | Provenance/capstone fixtures model selected installations, not the operator’s live process. | Inspect the actual served artifact authority. |
| test23 | Nonvacuity/control fixtures validate selected instruments, not every ad hoc probe. | Run a known-visible control with the same instrument and flags. |
| review4 | Unprovided artifacts and unexamined recognizer/traversal branches can still be omitted. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review5 | A reviewer may read an assertion without executing a discriminating mutation. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review6 | A plausible explanation can survive without a behavioral demonstration of the remedy. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review7 | Uninspected entry points or cross-package references can make test-only evidence look production-reachable. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review8 | A reviewer cannot validate an unavailable transcript or a later unreviewed refactor. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review9 | Companion authorities or unprovided prose copies may be missed. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review10 | Semantic contradiction is expressible in prose but may be missed in this draw or an unprovided companion. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review11 | Declared metadata may be mistaken for an untraced production invocation. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review12 | Reading selected files is not an exhaustive byte comparison of staged output. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review13 | A reviewer may miss equal-key behavior or second-key nonuniqueness without data evidence. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review14 | A formatter name alone does not expose every reader’s lexical assumptions. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review15 | Review can miss cross-boundary behavior not present in the supplied files. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review16 | Unprovided handlers, schemas or installed providers remain outside its input. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review17 | An alternate lifecycle entry or operator setting may be absent from the review context. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review18 | An unexercised error/audit path can look correct from the successful path. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review19 | Workspace success can be accepted without checking module isolation or traversal. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review20 | Tool identity in the eventual execution shell is not established by reading policy prose. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review21 | Source review cannot establish a runtime failure rate from a few passes. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review22 | Source review does not inspect an unrelated installed process or asset. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review23 | A convincing zero can be accepted without validating the instrument on a known-visible case. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |
| review24 | An incorrect absence claim can survive unless the recipe body and shared call path are inspected. | Supply the missing scope/evidence to the existing reviewer; approval remains a fallible observation. |


## Supplemental mutation at `6fb04b1d`: generated edit erased before comparison

**F3/V25 is partial. Plain `make check` reaches the path that destroys the edit.**
This later measurement is separate from the original `2e509ca0` probes. Its
subject, [`internal/mcp/docs/plugin-environment-and-transport.md`](../../internal/mcp/docs/plugin-environment-and-transport.md),
is in `GENERATED_PATHS` but has no generated-region markers (the HTML-comment form shown below) and is not
a target in [the region registry](../../.weft/doc-generators.yaml). Its
[whole-file generation directive](../../internal/mcp/docs/generate.go) instead
copies the canonical source through [`gen-served-docs`](../../tools/gen-served-docs/main.go).

The stage reach was verified at `6fb04b1d` with the exact prerequisite token,
not a substring or an inferred target name:

```sh
git show 6fb04b1d:Makefile | sed -n '/^verify-generated:/,+1p'
git show 6fb04b1d:Makefile | sed -n '/^check-impl:/p' | tr ' ' '\n' | grep -qx -- 'verify-generated'
```

The first command shows `verify-generated: generate`; the exact-token check
succeeds. The `check` wrapper invokes `check-impl`, so the destructive side
effect is on the ordinary verification path. Generation is necessary to this
target's generator-versus-committed comparison; that trade-off is recorded
without proposing a prerequisite change.

### Gap arm: record the bytes before and after

An appended HTML comment was confirmed present, and Git reported the file
modified, before invoking `make verify-generated`. The recorded result was:

```text
before: inserted comment present; file modified
verify-generated: exit 0
verify-generated: OK (generated artifacts match their Go sources)
after: inserted comment absent; file clean
```

`verify-generated` runs generation before its diff against `HEAD`. The
whole-file generator overwrote the edit, so the guard truthfully reported the
state it had just created. A green result and a final clean status cannot
establish that the original input was inspected or preserved. The lost comment
cannot be recovered from that regenerated file or the guard's result without
separately preserved evidence.

From an **independently re-established** modification to the same file,
`make verify-doc-regions` alone returned exit `0`, `"current":true` and
`"findings":[]`. Its registry and region boundaries do not include this input.
That is a read-scope miss, distinct from `verify-generated` destroying the edit.
The remedy direction inverts: blindness calls for a richer read, whereas
destruction calls for refusal before regeneration consumes the original input.
This describes the boundary; it does not propose or scope a guard.

### Positive control: a registered region can refuse

The control changed content inside the declared
`runtime-gates-overview` region of
[`internal/mcp/docs/platform-overview.md`](../../internal/mcp/docs/platform-overview.md),
a registered target. The opening marker is exactly:

```text
<!-- weft:generated id=runtime-gates-overview -->
```

A guessed `BEGIN`/`END`
marker is not this syntax: a substitution against that guess can change no
bytes while a subsequent green falsely reads as nondiscrimination. The
mutation was confirmed applied before invocation:

```text
verify-doc-regions: exit 2
"current":false
"code":"stale_region"
"severity":"HIGH"
```

This is a positive control of the actual `verify-doc-regions` invocation, not
an assumption from its name. The supplied measurement records saved-byte
restoration of both files and a final status containing only this coverage
document. No mutation was rerun for this documentation revision.

An earlier competing report that `verify-doc-regions` refused “the same tree”
cannot be reconstructed: its subject file was not recorded. It cannot be
distinguished from an in-region edit to a registered target and supplies no
evidence about this out-of-region subject. Only the identified mutation arms
above are credited here. An unrecorded subject can make even a correct
observation unusable.

### Ordering control: the first result invalidated the next probe

The first attempt ran `verify-generated` before `verify-doc-regions` and
recorded both green. That second observation is **void for the introduced
condition**: regeneration had already removed it. Only separate invocations
from independently re-established mutations measure each guard's reach. This
confound also applies when regeneration precedes tests or review.

A source check narrows the claim that no observer covers the out-of-region
edit: [`TestServedDoc_MatchesCanonical`](../../internal/mcp/docs/served_doc_sync_test.go)
compares this exact served document with its canonical source. Its body provides
an observer of the mismatch **before regeneration**; this is a source-derived
capability, not an additional mutation result. `check-impl` schedules
`verify-generated` before the later tests, so that later observer receives the
regenerated bytes. The blanket claim that nothing can observe this edit would
be false; the measured loss of the original input remains true. V25 stays
partial under AC3b and does not belong in the AC4 uncovered list.

## Mutation evidence at the measured revision

Every mutation below was asserted to change bytes before running the observer.
Exact original bytes were saved; restores matched their SHA-256 and left an
empty Git diff. Each subprocess's status was captured directly. The final tree
was clean, including the skill and its read-only test file. These are bounded
cell measurements, not mutation coverage of every cell.

### Yes: F4 / V12 — nonbinary staged drift

Added a harmless YAML comment to the staged plugin manifest, leaving its source
unchanged. Ran the actual `make verify-bundled-package` before, during and after
the mutation. `verify-bundled-package` refuses with the named diagnostic below;
its identity does not depend on whether its implementation is inline or in a
script:

```text
baseline: exit 0; verify-bundled-package: OK
mutated:  exit 2 from make
ERROR: bundled-plugin staged tree differs from generated output.
Files (freshly generated)/weft-local/plugin.yaml and internal/plugin/bundled/staged/weft-local/plugin.yaml differ
restored: exit 0; verify-bundled-package: OK
```

The `make verify-bundled-package` invocation returns make's failure status; the
target's diagnostic and named file, not that status alone, establish detection.
This does not cover the exempt runtime binary or an installed copy.

### No: F8 / V01 — removed strictness, with a live suite control

In `paramcontract.Suppress`, replaced `branch["additionalProperties"] = false`
with `delete(branch, "additionalProperties")`. The package built successfully.
A disposable Go overlay invoked the real function and captured materialized
JSON: the baseline contained the false constraint; the mutant omitted it. That
observational probe was separate from the unchanged package suite.

In **one top-level harness invocation**, separate subprocesses ran:

```sh
go test ./plugins/weft-local/internal/paramcontract -count=1 -v
```

```text
baseline:             exit 0
strictness removed:   exit 0
--- PASS: TestSuppressionExactAndReversible
--- PASS: TestNestedSharedSuppressionDoesNotLeakAcrossActions
restore original bytes
positive control: replace delete(props, path[0]) with _ = props[path[0]]
control build:        exit 0
same suite:           exit 1
suppression not exact:
--- FAIL: TestSuppressionExactAndReversible
empty container still advertised:
--- FAIL: TestNestedSharedSuppressionDoesNotLeakAcrossActions
restore original bytes
same suite:           exit 0
```

The control proves this suite can report a property violation it observes. The
green strictness mutant proves this package suite misses the removed constraint;
it does not prove every repository test is green under that mutant. The
whole-map historical-input claim additionally rests on AG's recorded analysis
of what the observers receive.

### Partially: F8 / V10 — literal rejection, paraphrase acceptance

This cell was measured at **`2e509ca0`**, before pre-publication PR #1223
merged as `151549cb`. Inserted a contrary numbered instruction in the
single-dispatch section of the embedded coordinator skill. The observer was
the actual test, not a copied predicate:

```sh
go test ./plugins/weft-sdlc -run '^TestCoordinatorTaskDiscipline_ExecutorClaimsItsOwnTask$' -count=1 -v
```

```text
baseline: exit 0
literal arm: “Run `tasks action=claim` for every task.”
exit 1
coordinator-task-discipline.md still contains retired pre-claim instruction
restore original bytes
paraphrase arm: “Before handing work to an executor, reserve the task under
  the coordinator identity; start the executor only after that reservation succeeds.”
required anchors retained; mutation byte difference asserted
exit 0
--- PASS: TestCoordinatorTaskDiscipline_ExecutorClaimsItsOwnTask
restore original bytes
exit 0
--- PASS: TestCoordinatorTaskDiscipline_ExecutorClaimsItsOwnTask
```

The paraphrase is an operative instruction contradicting the retained
prohibition. The observed limit belongs to this literal test; it is not evidence
that an agentic reviewer cannot read the contradiction. No mutation or extra
observer was retained in source.

The later PR's pattern-side-collapse mutation is separate evidence, not a
re-attribution of this transcript: the original guard remained green while
`TestCoordinatorTaskDiscipline_ForbiddenLiteralsStillDiscriminate` rejected
the embedded-newline re-wrap arm with `the re-wrap case is dead`; restoring the
collapse restored green. The permanent test in the [merged source](../../plugins/weft-sdlc/skill_content_test.go)
also has a negative arm, so an always-matching predicate cannot satisfy its
proof. Together with the guard's own semantic-reach comment, it makes the
literal boundary inspectable without relying only on a one-time transcript.
