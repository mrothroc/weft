# Verification Pipeline

This document describes weft's multi-stage verification pipeline, the principles governing gate composition, and practical implications for agents and coordinators.

## Core Principle

Reliability is a property of the gate **topology**, not individual gates. Each pipeline stage verifies properties that no later stage can check. Skipping a stage creates errors that are undetectable by all remaining stages.

## Pipeline Stages

The pipeline has four stages, executed in order:

```
Plan/Release Review  ->  Design Review  ->  Implementation  ->  Code Review
     (scope)             (constraints)       (build)            (quality)
```

### What Each Stage Verifies

| Stage | What It Verifies | What It Cannot Verify |
|-------|-----------------|----------------------|
| Plan/Release Review | Task breakdown, sequencing, dependencies, scope coverage | Whether tasks correctly reference source artifacts |
| Design Review | Constraint coverage, KB decision alignment, reference artifacts, architecture approach | Code quality, test coverage, runtime behavior |
| Code Review | Code quality, security, performance patterns, test presence | Missing constraints (reviews what was written, not what was omitted) |
| Local Static (compilation, tests) | Compilation, test pass/fail, structural correctness | Anything semantic or domain-specific |

### The Critical Gap: What Code Review Cannot Catch

Code review evaluates the quality of code that exists. It cannot detect:

- **Missing constraints** -- behaviors that should have been implemented but were not
- **Wrong abstraction** -- well-written code solving the wrong problem
- **Incomplete ports** -- a clean reimplementation that omits critical protocol details, impedance mappings, or retry logic from the source

These are "correct code, wrong design" failures. Only the design stage can catch them, because only the design stage requires the agent to enumerate what it is building against.

## Gate Composition

Gates compose at two levels:

1. **Within a stage (additive):** Multiple gates at the same stage can overlap in coverage. Adding a gate improves detection but with diminishing returns if it checks the same property type.
2. **Across stages (multiplicative):** Gates at different stages check near-independent property types. A bug must evade every stage to reach production. This is why the pipeline's reliability exceeds any individual gate's reliability.

### Typed Coverage

For each guarantee type (e.g., "constraint coverage", "code quality", "structural completeness"), at least one stage must have a gate that can observe violations of that type. If no stage can detect a particular violation type, the pipeline has a **typed blind spot** -- no amount of additional gates at other stages can fix it.

Example: Before the KBConstraintGate was added, "prior decision coverage" had zero observability across all stages. No gate at any stage checked whether a design addressed relevant KB decisions. Adding more code review gates would not have helped.

## Design as Context Primer

The design document serves two purposes:

1. **Materializing constraints.** The act of writing the design forces the agent to enumerate source artifacts, reference constraints, KB decisions, and architectural approach. These become checkable facts.
2. **Priming implementation context.** The same agent writes the design, iterates through review, and carries that context into implementation. Independent design review must judge that understanding before implementation; local structural checks alone cannot do so.

This is why the same agent should handle both design and implementation for a task. Splitting them across agents loses the context that the design process builds.

If code writing is delegated to a spawned subagent or external executor, the primer is delegated with it: the code-writing context must also author the design and carry it through review. Calling a separate-context executor a tool does not preserve continuity; the rule follows where the code is written.

If the original author is genuinely unavailable because they crashed, timed out, or were reassigned, an audited handoff is the sanctioned exception. Follow `weft docs get --topic agent-workflow-gates` for the claim-time procedure.

## Force Bypass (`force=true`)

On weft-local, `force=true` on task `update` bypasses normal transition checks,
including configured transition preconditions, the design-clear guard, and
ordinary implementation dependency admission. Task `batch` has a forced
lifecycle path for valid target statuses. Both keep the task write's concurrency
fence. A forced move can skip reaching design review and attestation. An
explicit `designs review` still runs its rules and `designs attest` requires the
usual evidence. Neither design action offers a force switch.

The hosted review provider's stock task update rejects a force field. Its
completion policy still checks required design provenance when passed a force
argument, and its document review offers no force switch. Check the serving
provider's task and review contracts for the operation you are using.

## The KBConstraintGate

The weft-local `designs review` handler and the dispatched `design.store_review`
hook run the same bounded decision-reference check.

1. Extract at most ten domain terms from `problem_analysis` and `proposed_solution`.
2. Search the task's project for up to five matching human decisions per term.
   Proposed, approved and implemented decisions are eligible.
3. Deduplicate by decision ID and check for significant words from each title
   in the design.
4. Report a MEDIUM finding for an unaddressed decision. It requires revision
   before ordinary approval. Independent review assesses whether the design
   follows each applicable decision.

A completed search with zero matches reports Constraint Coverage as unevaluated
with `no KB decisions found`. A failed or partial search produces
`UNABLE_TO_EVALUATE`. Production review is scoreless. In the compatibility
scorer, the dimension carries weight 0.10 and contributes neither numerator
nor denominator when unevaluated.

## Gate Families

### Managed verification caches

For managed workspaces, the weft-local stdio gates `verification`,
`acceptance_check` (when running Go checks) and `docs_current` place Go builds in `<runtime>/host-go-cache/build` and
modules in `<runtime>/host-go-cache/mod`. Both are writable by verification.
Neither is shared with the engine by default. Use separate runtime roots
for unrelated trust domains. Gate commands execute repository code as the
host user, so cache placement alone cannot isolate malicious commands.

The gates override GOCACHE and GOMODCACHE even in observe mode, including
for command wrappers, base comparisons and documentation generators. Cache
paths come from the host runtime layout. Declaring either name as required
checks its supplied value. Landing continues to use isolated scratch.

For offline use, prewarm the private pair with the project's trusted
toolchain and dependencies while the runtime is idle. Use a private local
filesystem without nested mounts. Drain older plugins before switching
versions. Manual tools and older plugins cannot register their use.

On Linux and macOS, weft-local's gatecache package checks the combined
logical size of build and mod at admission and again when the last
confirmed user leaves. At 8 GiB or more it clears the contents of build
only if modules alone fit and no evaluation holds the pair. It then
remeasures before admitting work. Modules always survive automatic
cleanup. A cold rebuild may follow. Commands can temporarily exceed the
limit, and cancellation or a cleanup failure can defer recovery until
the next admission. Other platforms retain the admission check without
automatic cleanup.

An exclusive directory lock serializes registration and trimming across
plugin processes. Each managed evaluation leaves a private `use-*`
directory under `host-go-cache` from first acquisition through process
cleanup. A crash or unconfirmed drain can leave this registration behind.
It never expires. Inspect `host-go-cache/trim.log` for JSON records of
admission and release trims. The `removed_bytes` field counts logical
file bytes successfully removed, including partial progress on an
incomplete trim.

Unsafe directories still fail admission. If the pair remains at or above
the limit, the budget refusal reports the directory, sizes and manual
cleanup command. For a busy pair, retry after the active users finish.

Stop new evaluations and wait for **all** users of this runtime's caches
to exit, including wrappers and generators. Only after proving that all
users have exited may an operator remove abandoned empty `use-*`
directories. If uncertain, leave the runtime intact and use a separate
private runtime. The commands do not check
for active users. Verify the path in the refusal before running its
command from a trusted directory with the trusted Go toolchain. In the
examples, `cache` is the reported absolute path to `host-go-cache`.

If modules alone are below the limit, keep them for offline use and clean
the build cache only.

```sh
GOENV=off GOFLAGS= GOCACHE="$cache/build" go clean -cache
```

If modules alone reach the limit, build cleanup cannot restore admission.
First confirm that all dependencies can be restored. Then clear both caches.

```sh
GOENV=off GOFLAGS= GOCACHE="$cache/build" go clean -cache &&
  GOENV=off GOFLAGS= GOMODCACHE="$cache/mod" go clean -modcache
```

Recreate a removed module directory with mode `0700` before prewarming
for offline use. Check that the combined logical size is below 8 GiB
before retrying. Cleanup alone does not guarantee admission.

### Repository verification

The `verification` gate owned by `weft-local` reads the admitted workspace's
tier-1 `.weft/process.yaml`. A repository can declare an ordered command plan
with `verification.commands` or supply its own Go test runner as an argv prefix
with `verification.go_test`. The keys are mutually exclusive. For a root Go
module on the build-and-test path, the gate runs `go build ./...`, selects the
changed packages when it can, and appends `-count=1`, `-v` and the selected
checkout packages to the default `go test` or configured prefix, including wrappers.
This runs tests afresh without saving result logs and retains compiled
artifacts. Candidate, base and landing runs preserve an explicit `-count`
or `-test.count` instead, with one or two dashes and a separate or
equals-delimited value. Complete `verification.commands` keep their declared
arguments and caching behavior.

#### Explaining a repository lint rejection

A `verification.go_test` wrapper that stops before ordinary tests because
lint found violations can write one newline-terminated stderr record.
For example, Weft's tagged launcher reports the length guard's findings
in script order.

    WEFT_GO_TEST_PRECHECK/v1 lint ["OVER_CAP: widget/limit_probe.go (1001 lines, cap 1000)"]

Start at column zero and encode the findings as a JSON array of up to eight
strings. Keep the encoded line within 16 KiB and each decoded detail within
4096 bytes. Send `[]` if no finding can be disclosed. The wrapper must
still exit unsuccessfully. The record only explains a rejection.

Weft-local reads this hint only for a complete, unsuccessful candidate
execution without a Go test report or a qualified environment. It ignores
malformed or duplicate records. The gate line and audit diagnostic say
`repository lint failed` and include the first safe detail that fits the
form `RULE: relative/path` with optional parenthesized measurements.
The path must identify a regular file in the checkout. Unsafe details,
including environment values and credential patterns, are dropped before
the diagnostic is shortened. If none survive, the phase text stands alone.
The gate reason, test comparison and verdict are unchanged.

#### Binary consumers

Some tests exercise a changed package through a binary. Declare these in
`verification.binary_consumers` in the tier-one workflow. The weft-local
gate applies the same policy to pool and ad hoc runs. See the
[generated example](../../.weft/process.yaml) and edit Weft's declarations
in [the generator](../../tools/gen-weft-process/main.go). Run
`make generate-weft-process` after an edit.

The block requires a nonempty `build` argv and 1–32 ordered `rules`.
An optional `launcher` argv prefixes each build and each consumer command.
Each rule requires a nonempty `paths` list of literal directory prefixes
such as `core/`, one local `package` such as `./test/e2e/capstones/adhocorch`
and a positive `min_remaining` duration. Optional `run` supplies the Go test
filter. Separate levels with slashes and group alternatives within a level.
Unknown or duplicate keys, empty selections, duplicate package/filter pairs,
unsafe paths, wildcards in directory names and invalid filters fail validation.
Use a root Go module and an explicit `test_timeout`. All floors together
must leave time for builds. Managed declarations must agree with the result
commit. This option cannot accompany `commands` or `environment` and is
unavailable in standalone `.weft/verification.yaml`.

After the usual Go build, compare the changed and untracked names with
each prefix before filtering for Go files. Include deletions and both sides
of a rename. An unavailable inventory selects every rule and the ordinary
full suite. A known miss keeps ordinary selection and limits unchanged.
Run a matched rule once even when no ordinary package changed.
`go_test` controls ordinary checkout tests and base comparison. Explicit
consumer packages outside the workspace still block with
`module_outside_workspace`.

Each selected rule builds from the candidate immediately before its
serialized, uncached `go test -json`. Weft's launcher selects the pinned Go
toolchain for `make -s build` and again for the test. Make stages the bundled
plugin and builds the host. Both commands exclude saved Go settings,
ambient Go flags and binary overrides. A failed build blocks verification
with `consumer_build_failed`. Fix the build before retrying. A timeout,
skipped test, missing pass at the requested filter depth or incomplete
event stream also blocks. Only ordinary failures can receive base comparison.

One `test_timeout` covers all pairs and the remaining ordinary candidate
tests. A build must leave every pending test floor intact. A test must
leave the later floors intact. If a launch cannot fit, the gate blocks
with `consumer_budget_insufficient`, the package and the time required
and available. Narrow the filter or revisit the budget. Weft keeps 15m.
The measured worker case took 11s to build and 29s for adhocorch cases
1, 4, 5, 6 and 10. With 25% margin the pair needs 50s.

The gate reason lists each rule in order with selection, build and test
outcomes where attempted, and reasons such as `path_not_matched` or
`prior_failure`. Rejections carry typed violations. Successful checks
also publish version 1 `binary_consumers` evidence with ordinary package
count and sample, rule details, ordered phase timings, exits and matching
pass counts. When independent modules run, `invocations` also records each
ordinary test directory, package list and exit in execution order. This
report grants no landing receipt. Rejections and
degraded passes carry no success evidence.

The opt-in replay `go test -tags=weft_lint_dispatch ./tools/verification-go-test`
dispatches committed HEAD through the real ad hoc path and checks both the
lint revision and the declared consumers. It needs a host that can observe
processes and the verified linter in the run's `XDG_CACHE_HOME`. When that
variable is unset, the test points it at `$HOME/.cache`. A fresh isolation
HOME therefore holds no linter, and the run fails with `verified linter
unavailable (exit status 3)`, on `main` as on a branch. Export
`XDG_CACHE_HOME` to the cache that holds the installed linter before running
it under `tools/check-runtime-isolation/run-isolated`. That failure is
environmental and says nothing about the change.

#### Ordinary package selection and limits

Weft-local groups changed Go packages by their nearest module. A Go file,
go.mod or go.sum under `testdata` selects its owner package, even when
the fixture has a module of its own. Root and go.work member packages
share the checkout command. Each other module gets one test command in
its own directory, with package arguments relative to that directory.
A dependency change in an independent module widens that module to
`./...`. A checkout wildcard cannot replace an independent run. Without
a usable Git inventory the checkout full-suite fallback cannot identify
independent changes. A known but unresolved module boundary, including
a deleted nested go.mod, blocks with `module_root_unresolved`.

After the root build and any selected candidate consumers, run independent
modules in directory order, then the checkout if selected. Prepared landing
uses the same ordinary selection and order. Stop on failure. Only checkout
tests can receive base comparison. A nested-only change runs no checkout
test wrapper or wrapper-specific checks.

Independent modules use direct `go test -mod=readonly` with `-count=1`,
`-v` and a timeout derived from the remaining phase budget. They ignore
the checkout prefix and its flags. Weft-local sets `GOWORK=off`, disables
saved Go settings, ambient Go flags and downloads, and requires a compatible
toolchain on PATH. Filesystem replacements block with
`module_local_replace_unsupported`. A confirmed offline dependency miss
blocks as an environment finding (`module_cache_missing`) requiring human
action. Prewarm the effective module cache while idle. For example, use
`GOWORK=off go -C tools/wirecompat mod download` with the intended
GOMODCACHE before verification. Landing uses isolated scratch and can
report verification unavailable even after a warm worker passed.

A positive Go duration in
`verification.test_timeout` replaces the adaptive budget for the candidate test
phase and the base rerun. One candidate deadline covers selected consumers
and all ordinary invocations. Landing also shares one test deadline across
its ordinary invocations. Adaptive sizing sums package counts across
directories and uses the wildcard allowance if any entry is wide.
This setting is available with either Go test prefix
and is incompatible with `verification.commands`. When there is no configured
command plan and no root Go module, the gate records a not-applicable result
and continues through the remaining gates after the audit is acknowledged.
A command that cannot start produces an INFO environment finding
containing the command and launch error for plans without environment requirements. Its
`HUMAN_DECISION` action routes the rejection to human review without starting
another engine turn. The check uses the candidate's current declaration and
root admission establishes permission to evaluate that workspace.

Weft-local accepts at most 20 minutes per test phase or 12 ordered
commands. The Go plan reserves 35 minutes for the build, package selection,
base checkout, package lookup, initial and final policy checks and other work,
plus two test budgets. An explicit 15-minute test limit allows 65 minutes
overall. Adaptive selection reserves its 20-minute maximum twice. An ordered
plan reserves 15 minutes plus five minutes per command. Policy validation
rejects unsupported plans before engine execution.

The generated verification declaration covers the longest plan (75 minutes).
Admission and reply each have one additional minute in the host request.
Renewals keep the lease live during evaluation. Lease loss or a shorter
enclosing deadline still takes precedence. Quiet builds and tests can consume
their entire phase without output. Output never extends a deadline. A timed
out candidate stops before base comparison. A base timeout retains candidate
failures. Both reject with the phase, command and limit for human review,
without a gate retry. Environment-qualified commands withhold their arguments.
The managed evaluator waits for process cleanup and refuses an unconfirmed
drain.

If the tier-one workflow has no verification block, weft-local also reads
`.weft/verification.yaml`. This file contains one `verification` mapping
with nonempty `commands` and an optional `environment`. A workflow block
wins as a whole, even when empty. Both sources support the following form.

```yaml
verification:
  commands:
    - [make, check]
  environment:
    required: [PATH, HOME]
    tools:
      go: {exact: "go1.27.3"}
      make: {exact: "4.3"}
    image: build:stable
```

Use at least one environment field. The tier-one workflow also accepts
`environment` alongside an explicit `go_test` prefix and optional positive
`test_timeout`. This form requires a root `go.mod`. The standalone file
still accepts only ordered commands with optional requirements.

For example, a repository that provisions the exact launcher on each
worker and landing verifier could generate this block from the toolchain
directive in `go.work`.

```yaml
verification:
  go_test: [go, run, ./tools/verification-go-test, --, test]
  test_timeout: 15m
  environment:
    tools:
      go: {exact: "go1.27.3"}
```

The probe checks the launcher on the search path. A newer launcher would
fail this check even if the wrapper could select the pinned compiler.
Keep the wrapper for compiler selection. This example describes a possible
adoption, leaving the repository's generated policy unchanged.

The verification gate checks requirements on the executing worker after
workspace admission and before command one or the build. Earlier engine
work can already have run. With a qualified prefix, both the build and
selected tests receive the same filtered environment. Without requirements
the build keeps its inherited environment with the managed cache overrides above.

* `required` checks for nonblank values in the actual command environment.
  It accepts names only, from `PATH`, `HOME`, `TMPDIR`, `GOTMPDIR`, `GOCACHE`,
  `GOPATH`, `GOMODCACHE`, `XDG_CACHE_HOME`, `GOMAXPROCS`, `USER` and `LOGNAME`.
  It sets no values and expands no imports. Enforced stdio inheritance passes
  only `PATH`, `HOME` and `TMPDIR` from that list. The bundled weft-local
  manifest separately declares `consumes_login_name: true`. The host and
  gate forward each nonempty login name independently. Candidate and base
  test prefixes use the same imports. Landing uses its own scratch environment
  without either login name. A missing or blank required name yields
  `missing_env`, so requiring either login name would block landing.
* `tools` compares exact string tokens, including patch components.
  Only `go version` (one line with `go version goN.N.N system/arch`) and
  `make --version` (first line with a vendor, make and `N.N` or `N.N.N`)
  are supported. Other tools fail at policy load with `unsupported_tool`.
  The gate resolves the first executable on the child search path, rejects
  unsafe or workspace hits and uses that path for direct bare invocations.
  Probes run directly outside the checkout with a minimal offline environment,
  two seconds per tool, four seconds total and 4096 bytes per stream.
  Absence yields `missing_tool`, an unequal token yields
  `tool_version_mismatch` and a failed, noisy or unparseable probe yields
  `tool_unverifiable`. The check observes the installed launcher. A wrapper
  may select another compiler. The probe assumes trusted installed tools.
* `image` names a public repository reference of up to 160 ASCII bytes
  with an optional tag or digest. The gate reports `image_unverifiable`
  because it has no trusted runtime identity. This expectation alone
  permits a pass. The gate never pulls, starts or inspects an image.

An unmet prerequisite blocks with a HIGH finding naming the item and
routes to `HUMAN_DECISION`. A passing summary records checked required names,
matched version tokens and any image expectation within 512 bytes.
A bound managed pass also carries a versioned receipt with the public policy
digest. Its `present` list includes only sorted, successfully checked required
names. Optional imports and login values stay out of the identity. Keep credentials out of literal command arguments and public
declarations. For these plans weft-local omits variable values, probe
output and command output from findings and evidence. Commands remain
responsible for their own side effects.

When checkout Go tests produce a correctness failure and a pinned base commit is
available, the gate reruns the failing packages in a private shared clone at the
base commit. The weft-local runner matches each failure once by package
import path, full test name (including subtests) and complete diagnostic
lines before clipping. It ignores Go's framing and elapsed time and
normalizes CRLF. A different assertion, value or source location remains
actionable. A parent with no diagnostic inherits its children's failures.
An empty leaf diagnostic, package error or incomplete comparison cannot
establish a shared failure.

If every failure matches, the runner passes with an INFO finding that says
verification was degraded and lists the affected tests. This grants no
successful check evidence or receipt. Landing still requires successful
command exits. A mixed rejection reports only the unmatched failures, with
a separate diagnostic budget of 2,000 bytes per test. A qualified prefix
rechecks requirements in the clone with its own working directory and the
same configured timeout. It withholds command output, including test names
and diagnostics, and reports the shared failure count on a degraded pass.

In this repository the declared Go wrapper builds the host and bundled
plugin and passes the build context to the tests. Run it with a private
HOME, writable temporary directory and the required Go and support caches.
The CLI tests provide their own plugin and enrollment fixtures. A full
CLI run also needs loopback listeners and process observation.

For a qualified prefix with checkout-only selection the v2 receipt carries a build record instead of
ordered command exits. A zero build exit with `tested` requires an explicit
zero test exit. With `no_packages` the test exit must be absent. The summary
distinguishes these outcomes. Neither an incomplete test run nor a failed
build earns a receipt.

When any independent module runs, a qualified build uses v3. Its
`tested` record replaces the scalar test exit with `invocation_count`
and ordered `invocations`. Each row requires the checkout-relative
directory, the exact package selectors and an explicit zero exit.
The checkout row, if present, comes last with directory `.`. The
existing policy digest, result binding and landing checks still apply.

A passing configured command plan supplies evaluated evidence. The fallback
supplies evidence after a successful build and any selected tests finish with no
findings. When there are no selected packages, a successful build supplies the
evidence by itself. A fallback approval based solely on an environmental
failure supplies no evidence. The bundled acceptance gate similarly marks an
approval that rests solely on inability to inspect the workspace diff.
Those approvals can still permit their edges to advance. The managed
workflow's completion policy requires an acknowledged evaluated pass
somewhere in the run.

### Design Review Gates (`plugins/weft-local/gates/design/`)

| Gate | What It Checks | Dimension |
|------|---------------|-----------|
| StructuralGate | Required sections present, non-empty, alternatives considered, phases defined | Completeness, Depth, Trade-off Analysis, Actionability |
| SecurityHeuristicGate | Sensitive-asset signal AND an unnegated insecure-disposition signal (plaintext, public bucket, TLS disabled, hardcoded credential) | Security |
| KBConstraintGate | References to matching human decisions from the task project | Constraint Coverage |

Production weft-local review lists StructuralGate, SecurityHeuristicGate and
KBConstraintGate with each invocation's completion. A clean security heuristic
leaves security correctness for independent review. The `unevaluated` entries
give the reason each unjudged dimension was excluded.

A complete run without actionable findings returns `STRUCTURAL_PRECONDITION_PASSED`, never `APPROVED`. Any MEDIUM or higher finding, unknown severity, or explicit blocker requires revision. Incomplete execution is `UNABLE_TO_EVALUATE`. All outcomes omit `score`, declare `review_scope: structural` and `review_method: rule_based`, require independent approval, and report explicit `status_transition: null`. Review records evidence while leaving both task and design records unchanged. See [local structural design review](local-structural-design-review.md) for the receipt and approval boundary. Generic code/plan scoring and historical scorer tests remain separate.

### Plan Review Gates (`plugins/weft-local/gates/plan/`)

| Gate | What It Checks | Dimension |
|------|---------------|-----------|
| CompletenessGate | Acceptance criteria presence, work breakdown, and dependency structure | Plan Review |
| DesignCoverageGate | Advisory only, and it never reads design approval. It flags a task with no description (INFO), and a task that many other tasks depend on and that has not reached a design-related or later status (LOW; the dependent-count threshold is `highDependencyThreshold` in `plugins/weft-local/internal/gates/plan/design_coverage.go`). Design approval itself is enforced when implementation would begin, not here. | Design Coverage |
| AdvisoriesGate | Release size, unscored WSJF entries, and dependency-aware WSJF order | Advisory |

weft-local's single and train plan reviews list the rules invoked and report
incomplete dependency-based checks when data is unavailable. A local
`APPROVED` describes the structural policy outcome. The explicit
`planned -> in_progress` transition reruns its own gate on current data and
refuses an empty plan.

### Code Review Gates (`plugins/weft-local/gates/code/`)

| Gate | What It Checks | Dimension |
|------|---------------|-----------|
| StaticGate | File integrity, selected secret/pattern heuristics, Go syntax, companion-test presence, function length | Security, Code Quality, Testing, Best Practices, File Integrity |

The bundled code review is a deterministic static evaluation of the declared
files. It does not compile code, execute tests, perform LLM reasoning, establish
semantic correctness or discover omitted files. Companion-test presence is not
evidence that tests passed or cover the change. Independent build and test
verification remains a separate stage.

The public weft-local tool response declares `review_scope: structural`,
`review_method: rule_based` and `content_evaluated: false`. Read
`checks_run`, `check_results`, and `limitations` alongside the disposition.
A diagnostic can report incomplete coverage alongside findings.

Release-scoped evaluation records applicable/completed check counts for every
file and requires all applicable checks to complete. A Go parse error, cancelled
context, scanner error, unreadable/binary/excluded file, empty roster or budget
failure is incomplete, never a zero-findings pass. Non-Go files have no Go AST
checks; deliberate test-secret exclusions are not represented as checks that ran.
HIGH/CRITICAL findings veto scoped approval even if the weighted score passes.

weft-local admits a static attempt before reading files. It checks the
declared roster against Git blobs and rechecks the clean HEAD at publication.
Without `weft-review.yaml` a complete static pass satisfies release review.
A tracked policy also requires an independent reviewer. The gate checks the
latest attempt per reviewer against the deploy commit, root, policy and
active owner. Even an optional reviewer can veto deployment. Incomplete
attempts supersede previous results for their slots. Version 2 evidence binds
the stored request by digest. See [release review](code-review-invocation.md).

### Structural Gates (weft-local plugin: `plugins/weft-local/internal/gates/`)

These are deterministic gates used in the local plugin pipeline:

| Gate | What It Checks |
|------|---------------|
| PlanStructureGate | Required design sections present and non-empty (backs the `plan_structure` stdio gate) |
| DesignCompletenessGate | Sections have substantive content (minimum character threshold; backs the `design_completeness` stdio gate) |

The standalone structural gates check document shape. Decision-reference
coverage runs in the full weft-local design review.
[KBConstraintGate](#the-kbconstraintgate).

## Scoring Model

Findings have severities with penalty costs. The costs are declared once, in
`SeverityCost` (`plugins/weft-local/internal/review/score.go`), and read only
through `SeverityCostOf`; they are not repeated here because a copy drifts.
CRITICAL costs the most and INFO the least.

A finding's severity is normalized (trimmed and upper-cased) before it is looked up in
`SeverityCost`, and the summary's severity counts use that same normalization, so `High` and
`HIGH` are priced and reported identically. A severity that is still unknown after
normalizing is not priced at zero: it carries the most-severe penalty, and in the
severity-cap mode used by plan review it blocks outright. Such a severity is also named in
the review result's `unknown_severities`, so a map miss is visible to a consumer instead of
being silently indistinguishable from a clean finding.

Per-dimension penalty is capped at 1.0. The score formula:

```
score = sum(dimension_weight * (1 - capped_penalty)) * 100
```

The internal code policy uses the weighted threshold to derive its disposition,
subject to the release-scoped completeness requirement and HIGH/CRITICAL veto.
The internal plan policy uses a severity cap and an advisory budget.
The public local tool responses report these policy outcomes without scores. The
defaults are `DefaultThreshold` in `plugins/weft-local/internal/gates/design/dimensions.go`
(design) and `plugins/weft-local/gates/code/code.go` (code); read them there.

Each scoring fact has one source, and a guard holds it there:

- **Weights live only in `DesignDimensions`.** Workflow YAMLs carry none, and
  `plugins/weft-local/workflows/gate_dimensions_contract_test.go` fails if a weight
  list reappears in a shipped workflow: nothing reads such a list, so a copy is only
  a stale claim.
- **A dimension counts only on a run where a gate declares it** (`CategoryDeclarer`).
  A gate that finds nothing but declares its dimension hands out free credit, so the
  security keyword gate declares Security only when it emits a finding.
- **Every category a gate emits must be a dimension**, or its findings are silently
  dropped from the score (`plugins/weft-local/gates/design/declared_category_guard_test.go`).
- **Severity cost is looked up only through `SeverityCostOf`**
  (`plugins/weft-local/internal/review/severity_lookup_guard_test.go`).
- **The public facade `plugins/weft-local/review` re-exports every
  unevaluated-dimension reason**; `reasons_reexport_test.go` derives the list from
  `internal/review/score.go`.
