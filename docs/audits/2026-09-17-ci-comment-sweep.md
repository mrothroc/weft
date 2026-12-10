# OSS CI-comment sweep — 2026-09-17

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

Audited base: `ddde0cc61b9a7d5f609a67d60127ea7b08e9f625`.
Scope: this weft OSS checkout only. No sibling repository was read or changed.


> As-built update: This is historical audit evidence. The scheduler/gated_pipeline_e2e_test.go entry refers to a file retired with the local scheduler runtime; it is not a link to a current execution path.

## Method and counts

The inventory contains **1,927 files**: all **1,924 non-vendor Go files**
(including tests, nested modules, generated files, and Go files under docs),
root `Makefile`, `.githooks/pre-commit`, and `.githooks/pre-push`.
There is **no `scripts/` directory** at this base. `rg --files --hidden
--no-ignore -g '!.git' -g '!**/vendor/**'` confirmed no ignored Go files were
missing. Scope is paths ending `.go`, equal to `Makefile`, or starting
`scripts/` or `.githooks/`; paths containing a `vendor` component are excluded.

This deliberately broad search does not reproduce the earlier five-hit count:
there are **526 matching whole-line comment/source blocks**, plus **6 inline
source candidates**, or **532 candidates total**. Each is triaged below.
A candidate is a maximal consecutive run of lines beginning with optional
whitespace then `//` or `#`, with this case-insensitive expression anywhere in
it (including continuations):

```text
\bCI\b|cloud[ -]?build|github[ -]?actions?|weft-cli-release|\b(?:job|trigger|pipeline|platform|environment)s?\b
```

The deliberately loose `cloud[ -]?build` also matches "cloud builder"; words
such as "platform", "trigger", and "pipeline" match ordinary runtime concepts.
Quoted fixture source is retained as a false positive, not silently discarded.
Whole blocks prevent wrapping from hiding a named reference.
Supplementary `rg -n -i` searches used:

```text
\S.*//.*(\bci\b|cloud.?build|github.?action|\b(job|trigger|pipeline|platform|environment)s?\b)
/\*.*(ci|pipeline|trigger|platform|environment)|\b(jenkins|circleci|travis|buildkite|ubuntu-latest|windows-latest|macos-latest)\b
(//|#).*(six|four|[0-9]+) platforms
```

The inline pass adds the six ledger entries at the end. A Go scanner pass found zero matching actual `/* ... */` comments.
Block-comment delimiter inspection and the other supplementary searches found no additional CI comment
referents (a Makefile generated-path glob was a non-comment match). These are
lexical search candidates, not an automated semantic guard or proof that arbitrary
natural-language paraphrases cannot escape discovery.

**Triage: 5 real, 502 false positive, 25 generic-and-harmless.**

The two known timeout sites are already corrected at this base (ledger 248 and
496), so they are false positives for a *currently stale* reference. The older
five-hit report's exact regex and two false-positive locations were not supplied;
this ledger independently publishes all our candidates instead of claiming to
reproduce an unavailable method. The generic "CI runners differ" text is in
ledger 95. Its adjacent test-selection commentary is not a named retired CI job.

## History evidence: gravestones, not ghosts

All five remaining real blocks are **gravestones**. No ghost was established.
An empty string-history search would not prove a ghost, especially for resources
that could have been created outside repository configuration.

| Real hit (base lines) | Evidence and classification |
|---|---|
| R1 `Makefile:20` (claim at 29–31) | `d2fa78dc`, 2026-06-07, added the staging rationale saying CI runs check then parity-suite. The separate parity step existed; its config was deleted in `9344b292`, 2026-06-29. |
| R2 `Makefile:676` | `69c1edbe`, 2026-06-02, introduced the dedicated target and `id: parity-suite` in `devops/cloudbuild-ci.yaml`; that config was deleted in `9344b292`, 2026-06-29. |
| R3 `internal/app/cross_mode_parity_test.go:67` | Same `69c1edbe` introduction and `9344b292` deletion. The target survives, but its independent CI step/status does not. |
| R4 `internal/cli/daemon_engine.go:40` | `7f6b2855`, 2026-05-28, introduced the lookup rationale in `internal/cli/daemon.go`; `c82a2340`, 2026-07-02, moved it. `6d69d7e5`, 2026-05-27, declared the CI `golang:1.25` image; `9344b292`, 2026-06-29, deleted its config. |
| R5 `internal/cli/daemon_engine_test.go:59` | Same image/config history and `7f6b2855` introduction in `internal/cli/daemon_test.go`, later moved by `c82a2340`. This is OSS's former CI image, not an inference about the separate hosted provider repository. |

Commands actually used to establish the history (dates from git, not new timing
measurements):

```sh
git log --all --format='%h %ad %s' --date=short -S 'cloud CI golang' -- '*.go'
git log --all --format='%h %ad %s' --date=short -S 'golang:1.25' -- devops/cloudbuild-ci.yaml
git log --all --format='%h %ad %s' --date=short -S 'make parity-suite' -- Makefile internal/app/cross_mode_parity_test.go devops
git log --all --format='%h %ad %s' --date=iso-strict -S 'parity-suite' -- devops/cloudbuild-ci.yaml
git show 7f6b2855
git show 6d69d7e5:devops/cloudbuild-ci.yaml
git show 69c1edbe -- devops
git show 9344b292 --name-status -- devops/cloudbuild-ci.yaml devops/cloudbuild-release.yaml
git show 9344b292^:devops/cloudbuild-ci.yaml
```

Current ground truth: `.github/workflows/ci.yml` has job `check` on
`ubuntu-latest`, running `make check`; Makefile `check-impl` includes
`parity-suite`. `.github/workflows/release.yml` has job `release`, also on
`ubuntu-latest`, running `make release-snapshot`. The replacement workflows
were added in `d8581fa6` on 2026-06-29. The release snapshot delegates to
`stage-and-build-host`. This validates the surviving target/config references
in the ledger; references explicitly saying an old config is dead are historical,
not claims of current existence. `verify-generated` and `lint-core-purity` are
Makefile prerequisites, not assumed workflow job IDs. `check-modules` includes
core and sdlc-contract; the checkout contains the wire specs used by core tests.

### Previously corrected subjects (not newly rewritten)

- `internal/plugin/transport_stdio_lifecycle_test.go:556`: `git log --all -S
  'weft-cli-release' -- '*.go'` identifies `0f2bb894` (2026-06-15) and correction
  `7f5823d5` (2026-08-20). `db2a9635` (2026-03-29) added the release pipeline;
  `9344b292` (2026-06-29) deleted it: a pipeline gravestone. More precisely,
  `6d69d7e5`'s `devops/terraform/cicd/main.tf` calls the old trigger out-of-band
  and describes its planned rename; git does not establish when that live trigger
  was actually renamed or deleted. The "4-platform" claim is not verified by
  that history and is not repeated as evidence. `0f2bb894` followed the
  six-build-step config and serialization changes; existence of a pipeline is
  not proof of its alleged load or timing.
- `test/e2e/local_worker_test.go:18`: `git log --all -S 'Cloud Build' --
  test/e2e/local_worker_test.go` identifies `397bc96f` (2026-06-07) and correction
  `7f5823d5` (2026-08-20). The old comment named `weft-ci`; the config named
  `weft-ci-on-push-main`, introduced by `6d69d7e5` (2026-05-27), removed by
  `9344b292` (2026-06-29). Environment gravestone; concurrent-service load and
  its asserted causal timing were not independently established.

The current timeout comments already explicitly disclaim reproducible calibration
and describe failure backstops. They are unchanged. Their previously recorded
measurements are not new evidence from this audit. Neither the 60-second bound
nor the 15/45-second worker bounds, nor any other executable value, changed.

## Rewritten rationale text

These are the complete replacement passages for the five real claims; surrounding
rationale and code remain in place.

R1, Makefile staging:

```text
real binary at test-compile time — both locally and in CI (`make check`
includes `parity-suite` through check-impl). The standalone `make parity-suite`
and `make test` entry points use this same staging dependency.
inventory.json is left alone:
```

R2, Makefile parity target:

```text
A dedicated target permits a focused local rerun. CI invokes it through
check-impl inside the check job; failures fail that job and are diagnosed
from the parity-suite output in its log. Coverage map (one test per AC dimension):
```

R3, parity test CI wiring:

```text
CI runs `make parity-suite` through `make check` (check-impl), so parity
regressions fail the check job. It is not a separate workflow step or PR
status; inspect the parity-suite output in the check log to diagnose failures.
The target selects these tests with `^TestCrossModeParity_` alongside other
structural guards — keep the test names and selector in sync.
```

R4, lookup seam (replacement ends the existing sentence about runtime executors):

```text
dependencies. Registration checks availability on the current host; tests
can stub this lookup without installing either executor.
```

R5, lookup test (surrounding PATH and .mcp.json rationale retained):

```text
and not a build/test-time dependency. Stubbing availability isolates
this assertion from the current host PATH. The behavior under test is that
```

These passages assert no timing, percentage, runner-content measurement, or
platform count. Image version text is removed as a retired referent, not changed
as an executable value. No recalibration is needed to state these purposes honestly.

## Mechanism and limits

Option **a**: the CI section of CONTRIBUTING.md now requires comment sweeps during
retirement. [The existing process-learnings document](../research/learnings-from-corrections.md#ci-retirement-must-include-code-comments)
records why options b and c were rejected. AC5 is not applicable: no guard was
introduced and no guard false-positive rate or mutation proof is claimed.

This OSS sweep says nothing about the hosted provider's incidence. That is measured
separately by an internal task and is out of scope. No hosted CI run,
live infrastructure deletion, or performance calibration was verified here.
Generic timing assertions elsewhere in the ledger are not certified by this
named-environment audit.

## Verification

- `make build` passed before running tests, with the supplied toolchain PATH.
- `go test ./internal/cli -run '^TestBuildEngineFactory_CodexUnaffected$' -count=1`
  passed.
- `make parity-suite` passed (the integration selector reported no matching tests;
  the app and plugin-model parity tests ran).
- A temporary Go `scanner.Scanner` comparison against HEAD confirmed identical
  non-comment token streams for all three edited Go files. Removing full-line
  comments from both Makefile versions yielded byte-identical remaining content.
- `git diff --check`, `make lint-comment-id-leak lint-docs-vocab
  lint-docs-identifiers lint-gofmt` passed.
- No performance experiment, full `make check`, or hosted CI run was performed;
  the change is comments and the documented retirement mechanism only.

## Full candidate ledger

Locations are base-commit block start lines (not necessarily the matching line).
Every broad hit is included. "False positive" includes valid current references,
explicitly historical references, and non-CI meanings. "Generic-and-harmless"
means harmless with respect to **named retired CI referents**, not certification
of every surrounding assertion. The source at the recorded base supplies full
context without duplicating large comment blocks here.

| # | Base path:line | Triage | Reason |
|---|---|---|---|
| 1 | `.githooks/pre-commit:1` | false positive | `.github/workflows/ci.yml` declares push/PR checks on main and runs `make check`; the former hand-installed hook is explicitly described as previous. |
| 2 | `.githooks/pre-commit:29` | false positive | `.githooks/pre-commit` invokes `make lint-comment-id-leak`; `Makefile` also includes that target in `check-impl`, reached by the current CI workflow. The PR incident is labeled as past. |
| 3 | `.githooks/pre-push:1` | false positive | `.github/workflows/ci.yml` runs `make check`; `.githooks/pre-push` invokes the listed drift guards. Retired workflow filenames are explicitly prefixed with “was”. |
| 4 | `Makefile:20` | real | R1: separate post-check parity invocation retired |
| 5 | `Makefile:55` | false positive | `Makefile` target `hooks` sets `core.hooksPath=.githooks`; `.github/workflows/ci.yml` runs `make check` on push/PR. The hand-installed hook is explicitly historical. |
| 6 | `Makefile:80` | false positive | `Makefile` defines `verify-generated` and includes it in `check-impl`; `.github/workflows/ci.yml` runs `make check`, and `.githooks/pre-push` invokes the same guard. |
| 7 | `Makefile:209` | false positive | The absent `vendor-consistency.yml` is explicitly called “dead”; the current `Makefile` target `verify-vendor` exits successfully when `vendor/` is absent. |
| 8 | `Makefile:241` | false positive | `Makefile` defines `generate-schemas`; `GENERATED_PATHS` includes `plugins/weft-local/schemas/tasks.json`, and `verify-generated` runs through `check-impl` in the current CI workflow. |
| 9 | `Makefile:257` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 10 | `Makefile:344` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 11 | `Makefile:508` | false positive | `Makefile` defines `lint-gofmt` and includes it in `check-impl`, reached from `.github/workflows/ci.yml`; the missing enforcement is explicitly past tense (“was”). |
| 12 | `Makefile:676` | real | R2: separate parity CI step retired |
| 13 | `Makefile:941` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 14 | `Makefile:946` | false positive | `Makefile` target `check-modules` loops over `core` and `sdlc-contract` and is a `check-impl` prerequisite; `.github/workflows/ci.yml` runs `make check`. |
| 15 | `Makefile:977` | false positive | `.github/workflows/release.yml` runs `make release-snapshot`, whose Makefile recipe calls `stage-and-build-host`; the former host-only build is explicitly described as previous. |
| 16 | `core/execproc/execproc.go:38` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 17 | `core/execproc/execproc.go:46` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 18 | `core/execproc/execproc.go:54` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 19 | `core/execproc/execproc_other.go:7` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 20 | `core/executor/checkpoint.go:11` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 21 | `core/executor/checkpoint.go:14` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 22 | `core/executor/checkpoint.go:38` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 23 | `core/executor/checkpoint.go:75` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 24 | `core/executor/credentials.go:8` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 25 | `core/executor/dehydration.go:133` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 26 | `core/executor/driver.go:51` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 27 | `core/executor/metrics.go:64` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 28 | `core/executor/runtime.go:182` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 29 | `core/executor/runtime_checkpoint.go:9` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 30 | `core/executor/runtime_checkpoint.go:18` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 31 | `core/executor/workspace.go:64` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 32 | `core/executor/workspace_gitclone.go:51` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 33 | `core/gate/classifier.go:42` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 34 | `core/gate/gate.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 35 | `core/gate/interfaces.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 36 | `core/gate/interfaces.go:31` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 37 | `core/gate/interfaces.go:36` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 38 | `core/gate/interfaces.go:48` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 39 | `core/gate/interfaces.go:117` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 40 | `core/gate/interfaces.go:124` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 41 | `core/gate/metrics_test.go:332` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 42 | `core/gate/runner.go:38` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 43 | `core/plugin/manifest_json.go:21` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 44 | `core/plugin/registry.go:57` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 45 | `core/plugin/registry.go:69` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 46 | `core/plugin/registry.go:90` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 47 | `core/plugin/transport/codes.go:3` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 48 | `core/plugin/transport/schema_conformance_test.go:127` | false positive | `specs/plugin/schemas` exists in the repository checked out by `.github/workflows/ci.yml`; `check-modules` tests `core`. The standalone-module case is explicitly conditional. |
| 49 | `core/process/statemachine.go:5` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 50 | `core/process/statemachine_test.go:215` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 51 | `core/registry/doc.go:1` | false positive | `Makefile` defines `lint-core-purity` and includes it in `check-impl`; `.github/workflows/ci.yml` runs `make check`. The referenced guard is current. |
| 52 | `core/result/result.go:49` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 53 | `core/routing/doc.go:1` | false positive | `Makefile` defines `lint-core-purity` and includes it in `check-impl`; `.github/workflows/ci.yml` runs `make check`. The referenced guard is current. |
| 54 | `core/worker/loop.go:48` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 55 | `core/worker/loop_resume.go:123` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 56 | `core/worker/loop_resume.go:172` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 57 | `core/worker/loop_resume_test.go:664` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 58 | `core/worker/policy.go:5` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 59 | `core/worker/workflow_checkpoint.go:11` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 60 | `core/worker/workflow_checkpoint.go:18` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 61 | `core/worker/workflow_checkpoint_test.go:111` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 62 | `core/worker/workflow_retry_test.go:491` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 63 | `core/worker/workflow_runworkstage_characterization_test.go:193` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 64 | `core/worker/workflow_test.go:892` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 65 | `docs/architecture/primer_authorship_test.go:14` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 66 | `docs/architecture/primer_authorship_test.go:17` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 67 | `docs/architecture/primer_authorship_test.go:45` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 68 | `docs/architecture/primer_authorship_test.go:197` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 69 | `internal/app/app.go:506` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 70 | `internal/app/app.go:508` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 71 | `internal/app/app_bundles.go:166` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 72 | `internal/app/app_bundles.go:252` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 73 | `internal/app/app_bundles.go:402` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 74 | `internal/app/app_bundles.go:489` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 75 | `internal/app/app_executors.go:123` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 76 | `internal/app/app_plugins.go:118` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 77 | `internal/app/app_plugins_disabled_test.go:33` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 78 | `internal/app/app_plugins_disabled_test.go:165` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 79 | `internal/app/app_plugins_disabled_test.go:205` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 80 | `internal/app/app_plugins_disabled_test.go:251` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 81 | `internal/app/app_plugins_disabled_test.go:269` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 82 | `internal/app/app_plugins_test.go:104` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 83 | `internal/app/app_plugins_test.go:150` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 84 | `internal/app/app_quest_manifest_ownership_test.go:61` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 85 | `internal/app/app_quest_manifest_ownership_test.go:108` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 86 | `internal/app/app_test.go:98` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 87 | `internal/app/app_test.go:197` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 88 | `internal/app/app_test.go:257` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 89 | `internal/app/app_test.go:263` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 90 | `internal/app/core_boot_test.go:23` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 91 | `internal/app/cross_mode_parity_decision_test.go:1` | false positive | `Makefile` target `parity-suite` selects `^TestCrossModeParity_` in `internal/app/...`; `check-impl` includes that target and `.github/workflows/ci.yml` runs `make check`. |
| 92 | `internal/app/cross_mode_parity_design_test.go:1` | false positive | `Makefile` target `parity-suite` selects `^TestCrossModeParity_` in `internal/app/...`; `check-impl` includes that target and `.github/workflows/ci.yml` runs `make check`. |
| 93 | `internal/app/cross_mode_parity_epic_test.go:1` | false positive | `Makefile` target `parity-suite` selects `^TestCrossModeParity_` in `internal/app/...`; `check-impl` includes that target and `.github/workflows/ci.yml` runs `make check`. |
| 94 | `internal/app/cross_mode_parity_journey_test.go:1` | false positive | `Makefile` target `parity-suite` selects `^TestCrossModeParity_` in `internal/app/...`; `check-impl` includes that target and `.github/workflows/ci.yml` runs `make check`. |
| 95 | `internal/app/cross_mode_parity_lockdown_test.go:1` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 96 | `internal/app/cross_mode_parity_project_test.go:1` | false positive | `Makefile` target `parity-suite` selects `^TestCrossModeParity_` in `internal/app/...`; `check-impl` includes that target and `.github/workflows/ci.yml` runs `make check`. |
| 97 | `internal/app/cross_mode_parity_release_test.go:1` | false positive | `Makefile` target `parity-suite` selects `^TestCrossModeParity_` in `internal/app/...`; `check-impl` includes that target and `.github/workflows/ci.yml` runs `make check`. |
| 98 | `internal/app/cross_mode_parity_task_test.go:1` | false positive | `Makefile` target `parity-suite` selects `^TestCrossModeParity_` in `internal/app/...`; `check-impl` includes that target and `.github/workflows/ci.yml` runs `make check`. |
| 99 | `internal/app/cross_mode_parity_test.go:1` | real | R3: separate parity CI status retired |
| 100 | `internal/app/cross_mode_parity_test.go:623` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 101 | `internal/app/plugin_precedence_composition_test.go:106` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 102 | `internal/app/tools_refresh_test.go:15` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 103 | `internal/app/tools_refresh_test.go:50` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 104 | `internal/authconfig/access_unix.go:7` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 105 | `internal/authconfig/access_windows.go:7` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 106 | `internal/authconfig/auth_runtime_config.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 107 | `internal/authconfig/auth_runtime_config.go:20` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 108 | `internal/authconfig/snapshot.go:15` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 109 | `internal/cli/auth.go:191` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 110 | `internal/cli/auth.go:216` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 111 | `internal/cli/auth_test.go:647` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 112 | `internal/cli/cloud_image_digest.go:5` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 113 | `internal/cli/daemon_engine.go:35` | real | R4: CI image retired |
| 114 | `internal/cli/daemon_engine_test.go:57` | real | R5: CI image retired |
| 115 | `internal/cli/daemon_verbosity_test.go:254` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 116 | `internal/cli/daemon_worker.go:175` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 117 | `internal/cli/daemon_worker.go:296` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 118 | `internal/cli/daemon_worker.go:807` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 119 | `internal/cli/daemon_worker.go:956` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 120 | `internal/cli/daemon_worker_backend_precedence_test.go:66` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 121 | `internal/cli/daemon_worker_c2_plugin_backend.go:100` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 122 | `internal/cli/daemon_worker_classifier_backend.go:10` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 123 | `internal/cli/daemon_worker_classifier_backend.go:36` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 124 | `internal/cli/daemon_worker_classifier_backend_test.go:26` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 125 | `internal/cli/daemon_worker_omega_backend_test.go:169` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 126 | `internal/cli/daemon_worker_omega_backend_test.go:183` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 127 | `internal/cli/daemon_worker_omega_backend_test.go:212` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 128 | `internal/cli/install_assets.go:33` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 129 | `internal/cli/install_assets.go:172` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 130 | `internal/cli/install_assets_test.go:14` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 131 | `internal/cli/plugin_list.go:24` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 132 | `internal/cli/plugin_list_source_tier_test.go:26` | false positive | `Makefile` makes `test` depend on `stage-bundled-binary`; CI reaches `test` through `check-impl`. The assertion derives its expectation from `plugin.DiscoverAll`. |
| 133 | `internal/cli/pluginproxy/cloud_parity_test.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 134 | `internal/cli/pluginproxy/e2e_stdlib_dispatch_test.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 135 | `internal/cli/precedence_inversion_e2e_test.go:70` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 136 | `internal/cli/releases_helpers.go:27` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 137 | `internal/cli/root.go:235` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 138 | `internal/cli/worker_roster_test.go:35` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 139 | `internal/cli/worker_roster_test.go:197` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 140 | `internal/cli/worker_start.go:278` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 141 | `internal/cli/worker_start_detach_other.go:7` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 142 | `internal/cli/worker_start_detach_unix.go:7` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 143 | `internal/cli/worker_start_dup_other.go:7` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 144 | `internal/cli/worker_start_test.go:77` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 145 | `internal/cli/worker_start_test.go:97` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 146 | `internal/cli/worker_stop.go:29` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 147 | `internal/cli/worker_stop.go:45` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 148 | `internal/cli/worker_stop.go:113` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 149 | `internal/cli/worker_test.go:567` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 150 | `internal/daemon/benchmark_queue_test.go:85` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 151 | `internal/daemon/config.go:46` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 152 | `internal/daemon/config.go:55` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 153 | `internal/daemon/config.go:59` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 154 | `internal/daemon/daemon.go:288` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 155 | `internal/daemon/daemon.go:429` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 156 | `internal/daemon/daemonproto/classify.go:7` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 157 | `internal/daemon/escalation.go:17` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 158 | `internal/daemon/escalation_test.go:10` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 159 | `internal/daemon/gated_escalation_e2e_test.go:20` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 160 | `internal/daemon/gated_escalation_e2e_test.go:166` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 161 | `internal/daemon/scheduler/gate_adapter_test.go:280` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 162 | `internal/daemon/scheduler/gated_pipeline_e2e_test.go:12` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 163 | `internal/daemon/scheduler/runtime_dispatch.go:15` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 164 | `internal/daemon/scheduler/runtime_dispatch.go:63` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 165 | `internal/daemon/scheduler/runtime_dispatch.go:127` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 166 | `internal/daemon/scheduler/runtime_dispatch.go:166` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 167 | `internal/daemon/scheduler_payload.go:19` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 168 | `internal/daemon/scheduler_payload.go:36` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 169 | `internal/daemon/scheduler_payload.go:38` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 170 | `internal/executor/builtins/builtins.go:80` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 171 | `internal/executor/codex/task_token_test.go:56` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 172 | `internal/executor/opencode/executor.go:34` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 173 | `internal/executor/stdio/executor.go:207` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 174 | `internal/install/codex_native_assets_test.go:203` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 175 | `internal/install/installer.go:41` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 176 | `internal/install/provenance.go:33` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 177 | `internal/install/regression_v605_test.go:15` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 178 | `internal/install/regression_v605_test.go:97` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 179 | `internal/install/regression_v605_test.go:206` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 180 | `internal/install/regression_v605_test.go:230` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 181 | `internal/install/regression_v605_test.go:274` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 182 | `internal/install/regression_v605_test.go:421` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 183 | `internal/mcp/daemon_apply_test.go:87` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 184 | `internal/mcp/daemon_test.go:868` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 185 | `internal/mcp/docs/generate.go:3` | false positive | `Makefile` generates the served document via `generate-served-docs`, includes its output in `GENERATED_PATHS`, and runs `verify-generated` through `check-impl` in CI. |
| 186 | `internal/mcp/docs/topics.go:9` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 187 | `internal/mcp/docs/topics.go:21` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 188 | `internal/mcp/docs_tool_test.go:28` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 189 | `internal/mcp/provenance_test.go:181` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 190 | `internal/mcp/review_tracker_test.go:332` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 191 | `internal/mcp/review_tracker_test.go:875` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 192 | `internal/mcp/stale_binary.go:15` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 193 | `internal/plugin/assets/types.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 194 | `internal/plugin/browser.go:17` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 195 | `internal/plugin/bundled/bundled_test.go:58` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 196 | `internal/plugin/bundled/bundled_test.go:162` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 197 | `internal/plugin/bundled_materializer.go:430` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 198 | `internal/plugin/discovery.go:26` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 199 | `internal/plugin/discovery.go:222` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 200 | `internal/plugin/discovery.go:233` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 201 | `internal/plugin/discovery.go:239` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 202 | `internal/plugin/embedded_builtin.go:11` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 203 | `internal/plugin/embedded_builtin.go:50` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 204 | `internal/plugin/envsubst.go:12` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 205 | `internal/plugin/gate_router.go:158` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 206 | `internal/plugin/gate_router_test.go:220` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 207 | `internal/plugin/installed_discovery_test.go:77` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 208 | `internal/plugin/installed_discovery_test.go:92` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 209 | `internal/plugin/installed_discovery_test.go:115` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 210 | `internal/plugin/installed_discovery_test.go:120` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 211 | `internal/plugin/installed_discovery_test.go:277` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 212 | `internal/plugin/installed_discovery_test.go:299` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 213 | `internal/plugin/installed_discovery_test.go:379` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 214 | `internal/plugin/manager_reload.go:101` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 215 | `internal/plugin/manifest.go:35` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 216 | `internal/plugin/manifest.go:111` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 217 | `internal/plugin/manifest_json.go:8` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 218 | `internal/plugin/manifest_json.go:32` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 219 | `internal/plugin/manifest_json.go:38` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 220 | `internal/plugin/manifest_json.go:59` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 221 | `internal/plugin/manifest_json.go:150` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 222 | `internal/plugin/manifest_json.go:187` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 223 | `internal/plugin/platform.go:8` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 224 | `internal/plugin/platform_test.go:38` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 225 | `internal/plugin/plugin_env.go:11` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 226 | `internal/plugin/plugin_env.go:34` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 227 | `internal/plugin/plugin_env.go:52` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 228 | `internal/plugin/plugin_env.go:72` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 229 | `internal/plugin/plugin_env.go:124` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 230 | `internal/plugin/plugin_env.go:127` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 231 | `internal/plugin/plugin_env_allowlist.go:10` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 232 | `internal/plugin/plugin_env_allowlist.go:23` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 233 | `internal/plugin/plugin_env_allowlist.go:60` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 234 | `internal/plugin/plugin_env_allowlist.go:143` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 235 | `internal/plugin/plugin_env_allowlist_test.go:153` | false positive | `.github/workflows/ci.yml` sets `jobs.check.runs-on: ubuntu-latest`, a POSIX runner; the Windows behavior is presented as a separate conditional case. |
| 236 | `internal/plugin/resolve_test.go:11` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 237 | `internal/plugin/testhelper_net_test.go:8` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 238 | `internal/plugin/transport_http_auth.go:20` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 239 | `internal/plugin/transport_stdio.go:91` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 240 | `internal/plugin/transport_stdio.go:115` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 241 | `internal/plugin/transport_stdio.go:136` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 242 | `internal/plugin/transport_stdio.go:207` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 243 | `internal/plugin/transport_stdio_cleanenv_test.go:15` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 244 | `internal/plugin/transport_stdio_cleanenv_test.go:25` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 245 | `internal/plugin/transport_stdio_cleanenv_test.go:92` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 246 | `internal/plugin/transport_stdio_falselatch_test.go:431` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 247 | `internal/plugin/transport_stdio_lifecycle.go:20` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 248 | `internal/plugin/transport_stdio_lifecycle_test.go:556` | false positive | The comment explicitly says the previous release pipeline was deleted on 2026-06-29 and the ceiling is not calibrated today; `.github/workflows/ci.yml` confirms GitHub Actions. This classifies the retired referent, not the timing measurements. |
| 249 | `internal/plugin/transport_stdio_recovery.go:76` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 250 | `internal/plugin/transport_stdio_recovery.go:87` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 251 | `internal/plugin/transport_stdio_test.go:169` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 252 | `internal/process/e2e_test.go:245` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 253 | `internal/process/embedded/embed.go:8` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 254 | `internal/process/escalation.go:27` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 255 | `internal/process/escalation_e2e_test.go:46` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 256 | `internal/process/escalation_e2e_test.go:68` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 257 | `internal/process/escalation_e2e_test.go:93` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 258 | `internal/process/escalation_e2e_test.go:104` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 259 | `internal/process/gate_integration_test.go:159` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 260 | `internal/process/orchestrator.go:479` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 261 | `internal/process/preconditions_test.go:186` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 262 | `internal/process/resolver_test.go:239` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 263 | `internal/process/resolver_test.go:249` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 264 | `internal/process/resolver_test.go:253` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 265 | `internal/process/statemachine_test.go:174` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 266 | `internal/procidentity/gone_unix.go:13` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 267 | `internal/procidentity/identity.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 268 | `internal/procidentity/identity.go:23` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 269 | `internal/procidentity/identity.go:47` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 270 | `internal/procidentity/identity.go:63` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 271 | `internal/procidentity/identity_test.go:12` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 272 | `internal/procidentity/identity_test.go:112` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 273 | `internal/procidentity/probe_other.go:5` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 274 | `internal/taskevents/owner_other.go:7` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 275 | `internal/testutil/assetplugin/assetplugin.go:134` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 276 | `internal/testutil/processfixture/processfixture.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 277 | `internal/testutil/processfixture/processfixture.go:14` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 278 | `internal/worker/credential.go:13` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 279 | `internal/worker/credential.go:107` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 280 | `internal/worker/credential.go:114` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 281 | `internal/worker/credential.go:128` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 282 | `internal/worker/credential.go:140` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 283 | `internal/worker/credential_chain.go:1` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 284 | `internal/worker/credential_chain.go:144` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 285 | `internal/worker/credential_chain_test.go:50` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 286 | `internal/worker/credential_chain_test.go:87` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 287 | `internal/worker/logsink/logsink_test.go:139` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 288 | `internal/worker/logsink/redact.go:104` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 289 | `internal/worker/logsink/redact.go:138` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 290 | `internal/worker/roster/roster.go:85` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 291 | `internal/worker/roster/roster.go:96` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 292 | `internal/worker/roster/roster_fleet.go:16` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 293 | `internal/worker/roster/roster_fleet.go:21` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 294 | `internal/worker/roster/roster_fleet.go:26` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 295 | `internal/worker/roster/roster_fleet.go:53` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 296 | `internal/worker/roster/roster_fleet_test.go:164` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 297 | `internal/worker/roster/roster_test.go:30` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 298 | `internal/worker/roster/roster_test.go:71` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 299 | `internal/worker/runtimeregistry/identity.go:36` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 300 | `internal/worker/runtimeregistry/identity.go:70` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 301 | `internal/worker/runtimeregistry/lock_other.go:10` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 302 | `internal/worker/runtimeregistry/terminate_other.go:5` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 303 | `internal/workerlabels/labels.go:24` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 304 | `internal/workerlabels/labels.go:41` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 305 | `internal/workerlabels/labels.go:101` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 306 | `pkg/c2/evidence/reporters.go:52` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 307 | `pkg/c2/evidence/reporters.go:71` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 308 | `plugins/builtin.go:8` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 309 | `plugins/overlay.go:10` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 310 | `plugins/overlay_test.go:153` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 311 | `plugins/overlay_test.go:163` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 312 | `plugins/weft-local/code_review_root_test.go:160` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 313 | `plugins/weft-local/code_review_worktree_test.go:21` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 314 | `plugins/weft-local/embed.go:40` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 315 | `plugins/weft-local/embeddedstorage/storage_handler_release_deploy_gate_test.go:476` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 316 | `plugins/weft-local/embeddedstorage/storage_handler_releases.go:689` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 317 | `plugins/weft-local/entityservice/audit_test.go:344` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 318 | `plugins/weft-local/entityservice/relational_test.go:258` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 319 | `plugins/weft-local/entityservice/review_results.go:12` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 320 | `plugins/weft-local/gateprovider/json_factory.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 321 | `plugins/weft-local/gateprovider/json_factory.go:35` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 322 | `plugins/weft-local/gateprovider/json_factory.go:44` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 323 | `plugins/weft-local/gateprovider/json_factory.go:79` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 324 | `plugins/weft-local/gateprovider/json_factory.go:115` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 325 | `plugins/weft-local/gateprovider/json_factory_test.go:99` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 326 | `plugins/weft-local/gateprovider/plan_decode.go:10` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 327 | `plugins/weft-local/gates/design/design.go:55` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 328 | `plugins/weft-local/gates/design/design_pipeline.go:5` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 329 | `plugins/weft-local/gates/design/design_pipeline.go:16` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 330 | `plugins/weft-local/gates/design/design_pipeline_test.go:41` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 331 | `plugins/weft-local/handlers_core.go:31` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 332 | `plugins/weft-local/handlers_deps.go:530` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 333 | `plugins/weft-local/handlers_design.go:288` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 334 | `plugins/weft-local/handlers_guidance_test.go:267` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 335 | `plugins/weft-local/internal/gates/acceptance/acceptance_check_gate.go:64` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 336 | `plugins/weft-local/internal/gates/acceptance/acceptance_check_gate_test.go:170` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 337 | `plugins/weft-local/internal/gates/acceptance/stochastic.go:79` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 338 | `plugins/weft-local/internal/gates/design/dimensions.go:31` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 339 | `plugins/weft-local/internal/gates/design/sections.go:9` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 340 | `plugins/weft-local/internal/gates/design/security_veto_parity_test.go:34` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 341 | `plugins/weft-local/internal/gates/design/widened_veto_integration_test.go:10` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 342 | `plugins/weft-local/internal/gates/design/widened_veto_integration_test.go:33` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 343 | `plugins/weft-local/internal/gates/design/widened_veto_integration_test.go:102` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 344 | `plugins/weft-local/internal/gates/plan/design_coverage.go:71` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 345 | `plugins/weft-local/internal/gates/verification/build_test_gate.go:78` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 346 | `plugins/weft-local/internal/gates/verification/build_test_gate.go:91` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 347 | `plugins/weft-local/internal/gates/verification/build_test_gate.go:105` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 348 | `plugins/weft-local/internal/gates/verification/build_test_gate.go:151` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 349 | `plugins/weft-local/internal/gates/verification/build_test_gate_test.go:146` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 350 | `plugins/weft-local/internal/gates/verification/build_test_gate_test.go:419` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 351 | `plugins/weft-local/internal/gates/verification/build_test_gate_test.go:613` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 352 | `plugins/weft-local/internal/gates/verification/build_test_gate_test.go:841` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 353 | `plugins/weft-local/internal/gates/verification/failure_classifier.go:5` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 354 | `plugins/weft-local/internal/gates/verification/signatures.go:5` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 355 | `plugins/weft-local/internal/gates/verification/test_log_index.go:207` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 356 | `plugins/weft-local/internal/gates/verification/timeouts.go:26` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 357 | `plugins/weft-local/internal/gates/verification/timeouts.go:37` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 358 | `plugins/weft-local/internal/inputvalidator/inputvalidator.go:65` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 359 | `plugins/weft-local/internal/inputvalidator/inputvalidator.go:86` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 360 | `plugins/weft-local/internal/model/project.go:5` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 361 | `plugins/weft-local/internal/model/project.go:26` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 362 | `plugins/weft-local/internal/review/openapi_parity_test.go:3` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 363 | `plugins/weft-local/internal/review/pipeline.go:9` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 364 | `plugins/weft-local/internal/review/pipeline.go:28` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 365 | `plugins/weft-local/internal/review/pipeline.go:44` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 366 | `plugins/weft-local/internal/review/pipeline.go:61` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 367 | `plugins/weft-local/internal/review/pipeline.go:67` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 368 | `plugins/weft-local/internal/review/pipeline.go:85` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 369 | `plugins/weft-local/internal/review/pipeline.go:132` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 370 | `plugins/weft-local/internal/review/pipeline_test.go:11` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 371 | `plugins/weft-local/internal/review/review_test.go:221` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 372 | `plugins/weft-local/internal/review/review_test.go:653` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 373 | `plugins/weft-local/internal/review/score.go:5` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 374 | `plugins/weft-local/internal/review/score.go:53` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 375 | `plugins/weft-local/internal/review/score.go:91` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 376 | `plugins/weft-local/internal/review/score.go:133` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 377 | `plugins/weft-local/internal/review/types.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 378 | `plugins/weft-local/internal/review/types.go:46` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 379 | `plugins/weft-local/internal/reviewbudget/reviewbudget.go:101` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 380 | `plugins/weft-local/internal/reviewbudget/reviewbudget_test.go:146` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 381 | `plugins/weft-local/internal/service/prerequisite_policy.go:17` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 382 | `plugins/weft-local/internal/service/releases.go:70` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 383 | `plugins/weft-local/internal/service/review_cache_envelope.go:5` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 384 | `plugins/weft-local/internal/service/tasks_session.go:49` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 385 | `plugins/weft-local/internal/sharedreleases/adapter.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 386 | `plugins/weft-local/internal/sharedreleases/ops_adapter_test.go:645` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 387 | `plugins/weft-local/internal/sharedtasks/adapter.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 388 | `plugins/weft-local/internal/sharedtasks/adapter.go:75` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 389 | `plugins/weft-local/internal/sharedtasks/adapter_test.go:292` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 390 | `plugins/weft-local/internal/sharedtasks/adapter_test.go:322` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 391 | `plugins/weft-local/internal/sharedtasks/adapter_test.go:331` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 392 | `plugins/weft-local/internal/sharedtasks/adapter_test.go:352` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 393 | `plugins/weft-local/internal/sharedtasks/adapter_test.go:455` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 394 | `plugins/weft-local/internal/sharedtasks/adapter_test.go:534` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 395 | `plugins/weft-local/internal/storage/sqlite/migrations/runner.go:174` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 396 | `plugins/weft-local/internal/storage/sqlite/schema_migrations_v33_v34_test.go:129` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 397 | `plugins/weft-local/internal/storage/sqlite/schema_migrations_v39_v40_test.go:95` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 398 | `plugins/weft-local/internal/taskpolicy/design_authorship.go:12` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 399 | `plugins/weft-local/internal/tools/gentaskschema/main.go:1` | false positive | `Makefile` defines `verify-generated`, includes `plugins/weft-local/schemas/tasks.json` in `GENERATED_PATHS`, and runs the guard through `check-impl` in CI. |
| 400 | `plugins/weft-local/internal/verification/acparse.go:103` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 401 | `plugins/weft-local/internal/verification/doc.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 402 | `plugins/weft-local/internal/verification/exec_core.go:56` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 403 | `plugins/weft-local/pluginserver/bridge_gate_wire.go:38` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 404 | `plugins/weft-local/review/review.go:53` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 405 | `plugins/weft-local/review/review.go:59` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 406 | `plugins/weft-local/review/skipped.go:8` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 407 | `plugins/weft-local/reviewadapter/code.go:32` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 408 | `plugins/weft-local/reviewadapter/codereviewwire/artifact.go:10` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 409 | `plugins/weft-local/reviewadapter/codereviewwire/codereview.go:101` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 410 | `plugins/weft-local/reviewadapter/design.go:10` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 411 | `plugins/weft-local/reviewadapter/design_antileniency_integration_test.go:11` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 412 | `plugins/weft-local/reviewadapter/design_antileniency_integration_test.go:99` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 413 | `plugins/weft-local/reviewadapter/designs_review_sideeffects_test.go:29` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 414 | `plugins/weft-local/reviewadapter/designs_review_sideeffects_test.go:180` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 415 | `plugins/weft-local/reviewadapter/designs_review_sideeffects_test.go:320` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 416 | `plugins/weft-local/reviewadapter/designs_review_sideeffects_test.go:359` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 417 | `plugins/weft-local/reviewadapter/plan.go:12` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 418 | `plugins/weft-local/reviewadapter/review_test_helpers_test.go:16` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 419 | `plugins/weft-local/reviewadapter/review_test_helpers_test.go:31` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 420 | `plugins/weft-local/reviewstatus/host_review_status_e2e_test.go:129` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 421 | `plugins/weft-local/reviewstatus/review_status_http_test.go:188` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 422 | `plugins/weft-local/reviewstatus/review_status_http_test.go:319` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 423 | `plugins/weft-local/runtimegates/acceptance_check_gate_runner.go:153` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 424 | `plugins/weft-local/runtimegates/acceptance_check_gate_runner.go:220` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 425 | `plugins/weft-local/runtimegates/acceptance_check_gate_runner.go:248` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 426 | `plugins/weft-local/runtimegates/acceptance_check_stochastic_test.go:194` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 427 | `plugins/weft-local/runtimegates/verification_gate_runner.go:124` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 428 | `plugins/weft-local/runtimegates/workflow_verification_e2e_test.go:31` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 429 | `plugins/weft-local/schemas/generate.go:3` | false positive | `Makefile` defines `verify-generated`, includes `plugins/weft-local/schemas/tasks.json` in `GENERATED_PATHS`, and runs the guard through `check-impl` in CI. |
| 430 | `plugins/weft-local/sharedhandlers/designs/handler.go:9` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 431 | `plugins/weft-local/sharedhandlers/designs/handler.go:34` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 432 | `plugins/weft-local/sharedhandlers/designs/handler.go:44` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 433 | `plugins/weft-local/sharedhandlers/designs/review_transition.go:50` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 434 | `plugins/weft-local/sharedhandlers/designs/review_transition.go:123` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 435 | `plugins/weft-local/sharedhandlers/designs/review_transition_test.go:110` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 436 | `plugins/weft-local/sharedhandlers/designs/types.go:114` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 437 | `plugins/weft-local/sharedhandlers/releases/doc.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 438 | `plugins/weft-local/sharedhandlers/releases/handler.go:55` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 439 | `plugins/weft-local/sharedhandlers/releases/ops.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 440 | `plugins/weft-local/sharedhandlers/releases/ops.go:64` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 441 | `plugins/weft-local/sharedhandlers/tasks/claim_authorship.go:66` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 442 | `plugins/weft-local/sharedhandlers/tasks/claim_authorship.go:74` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 443 | `plugins/weft-local/sharedhandlers/tasks/claim_waiver_test.go:203` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 444 | `plugins/weft-local/sharedhandlers/tasks/handler.go:83` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 445 | `plugins/weft-local/sharedhandlers/tasks/handler.go:323` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 446 | `plugins/weft-local/sharedhandlers/tasks/handler.go:386` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 447 | `plugins/weft-local/sharedhandlers/tasks/handler.go:494` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 448 | `plugins/weft-local/sharedhandlers/tasks/interfaces.go:46` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 449 | `plugins/weft-local/sharedhandlers/tasks/interfaces.go:148` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 450 | `plugins/weft-local/sharedhandlers/tasks/provenance.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 451 | `plugins/weft-local/sharedhandlers/tasks/provenance.go:29` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 452 | `plugins/weft-local/sharedhandlers/tasks/provenance_test.go:25` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 453 | `plugins/weft-local/sharedhandlers/tasks/provenance_test.go:64` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 454 | `plugins/weft-local/sharedhandlers/tasks/types.go:118` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 455 | `plugins/weft-local/storage/pluginadapter/storage_adapter_review_results.go:43` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 456 | `plugins/weft-local/workflow/policy.go:25` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 457 | `plugins/weft-local/workflow/policy.go:31` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 458 | `plugins/weft-local/workflows/embed.go:13` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 459 | `plugins/weft-local/workflows/embed.go:36` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 460 | `plugins/weft-local/workflows/embed.go:60` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 461 | `plugins/weft-local/workflows/names_characterization_test.go:11` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 462 | `plugins/weft-platform/embed.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 463 | `plugins/weft-platform/embed.go:18` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 464 | `plugins/weft-platform/embed.go:25` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 465 | `plugins/weft-platform/embed.go:32` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 466 | `plugins/weft-platform/embed_test.go:9` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 467 | `plugins/weft-platform/embed_test.go:30` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 468 | `plugins/weft-sdlc/embed.go:30` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 469 | `plugins/weft-sdlc/embed_test.go:85` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 470 | `plugins/weft-sdlc/integration_test.go:11` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 471 | `plugins/weft-sdlc/integration_test.go:85` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 472 | `plugins/weft-sdlc/integration_test.go:137` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 473 | `sdlc-contract/authorship/authorship.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 474 | `sdlc-contract/contract.go:58` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 475 | `test/e2e/auth_bff_e2e_test.go:163` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 476 | `test/e2e/auth_bff_e2e_test.go:328` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 477 | `test/e2e/cli_test.go:17` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 478 | `test/e2e/code_review_e2e_test.go:95` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 479 | `test/e2e/code_review_e2e_test.go:187` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 480 | `test/e2e/code_review_e2e_test.go:307` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 481 | `test/e2e/code_review_e2e_test.go:452` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 482 | `test/e2e/daemon_e2e_test.go:495` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 483 | `test/e2e/daemon_e2e_test.go:703` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 484 | `test/e2e/daemon_e2e_test.go:916` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 485 | `test/e2e/default_plugin_e2e_test.go:132` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 486 | `test/e2e/default_plugin_e2e_test.go:150` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 487 | `test/e2e/default_plugin_e2e_test.go:185` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 488 | `test/e2e/design_authorship_continuity_e2e_test.go:41` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 489 | `test/e2e/design_coverage_e2e_test.go:108` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 490 | `test/e2e/design_coverage_e2e_test.go:218` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 491 | `test/e2e/design_enforcement_e2e_test.go:149` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 492 | `test/e2e/design_review_e2e_test.go:14` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 493 | `test/e2e/foreign_db_boot_test.go:11` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 494 | `test/e2e/kb_learning_cycle_e2e_test.go:172` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 495 | `test/e2e/kb_learning_cycle_e2e_test.go:210` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 496 | `test/e2e/local_worker_test.go:18` | false positive | The comment explicitly says the former CI environment was removed on 2026-06-29 and the bounds are uncalibrated; `.github/workflows/ci.yml` confirms the stated move to GitHub Actions. |
| 497 | `test/e2e/main_test.go:58` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 498 | `test/e2e/mcp_env_helpers_test.go:13` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 499 | `test/e2e/mcp_env_helpers_test.go:30` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 500 | `test/e2e/review_e2e_test.go:14` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 501 | `test/e2e/review_e2e_test.go:56` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 502 | `test/e2e/smoke_exit_gate_e2e_test.go:11` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 503 | `test/e2e/smoke_exit_gate_e2e_test.go:46` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 504 | `test/e2e/smoke_exit_gate_e2e_test.go:242` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 505 | `test/e2e/v74_neutral_envelope_e2e_test.go:59` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 506 | `test/e2e/v74_neutral_envelope_e2e_test.go:113` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 507 | `test/e2e/weft_local_migration_smoke_test.go:116` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 508 | `test/integration/cloud_hitl_test.go:765` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 509 | `test/integration/plugin_lifecycle_test.go:36` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 510 | `test/integration/plugin_lifecycle_test.go:277` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 511 | `test/integration/plugin_lifecycle_test.go:328` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 512 | `tools/domain-import-inventory/config.go:26` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 513 | `tools/domain-import-inventory/main.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 514 | `tools/gen-lifecycle/main.go:195` | false positive | `Makefile` target `verify-generated` regenerates outputs and checks their git diff; `check-impl` includes it and `.github/workflows/ci.yml` runs `make check`. No retired CI job is named. |
| 515 | `tools/lint-core-purity/cli_report.go:230` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 516 | `tools/lint-core-purity/main_test.go:219` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 517 | `tools/lint-core-purity/pending_test.go:527` | generic-and-harmless | No named retired CI referent; no calibration claim verified |
| 518 | `tools/lint-core-purity/vocabulary.go:148` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 519 | `tools/lint-core-purity/vocabulary.go:156` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 520 | `tools/lint-core-purity/vocabulary.go:183` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 521 | `tools/lint-core-purity/vocabulary.go:248` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 522 | `tools/lint-docs-vocab/main.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 523 | `tools/lint-timefmt/main.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 524 | `tools/lint-wire-detail-leak/main.go:46` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 525 | `tools/lint-wire-payload-shape/registry.go:1` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 526 | `tools/lintvocab/backend.go:94` | false positive | Runtime/test/domain vocabulary, OS portability, or ordinary environment; not CI configuration |
| 527 | `core/executor/runtime.go:213` | false positive | Inline runtime comment or quoted lint fixture; not CI configuration |
| 528 | `core/plugin/manifest.go:44` | false positive | Inline runtime comment or quoted lint fixture; not CI configuration |
| 529 | `internal/mcp/review_tracker_test.go:316` | false positive | Inline runtime comment or quoted lint fixture; not CI configuration |
| 530 | `internal/plugin/manifest.go:321` | false positive | Inline runtime comment or quoted lint fixture; not CI configuration |
| 531 | `internal/worker/logsink/logsink_test.go:145` | false positive | Inline runtime comment or quoted lint fixture; not CI configuration |
| 532 | `tools/lint-core-purity/provider_cloud_test.go:32` | false positive | Inline runtime comment or quoted lint fixture; not CI configuration |
