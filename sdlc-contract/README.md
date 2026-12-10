# sdlc-contract

`wefthq.dev/weft/sdlc-contract` is the canonical SDLC contract for the weft platform. It publishes canonical lifecycle YAMLs and SDLC doc bodies that plugins surface via `weft docs get --topic <name>`. The public API enumerates the current workflows and topics; consumers must update their dependency and generated artifacts to adopt changes.

The [routed review profile](review-kind-profile.json) specifies the declaration
for the SDLC selectors. The vocabulary is `change` for a proposed change and
`release` for code review of release scope at a pinned deploy commit. Release
code review is produced by the provider's code tool. The workflow's two
`code_review` bindings select `change`. Design and plan review carry `change`
as routing scope. Static and stochastic acceptance selectors omit the field.
See the [routed gate envelope](../docs/architecture/gate-route-envelope.md).

## What's in this module

```
sdlc-contract/
├── go.mod                                    # wefthq.dev/weft/sdlc-contract
├── doc.go                                    # package documentation
├── contract.go                               # FS(), Read(), MustRead(), Names()
├── contract_test.go                          # canonical-set tests
├── docs.go                                   # DocsFS(), ReadDoc(), Docs(), DocNames()
├── docs_test.go                              # SDLC-doc tests
├── README.md                                 # this file
├── authorship/                              # shared authorship rule + conformance runner
├── plangate/                                # shared release-plan checks + conformance runner
├── workspacescope/                          # shared workspace scope rule + conformance runner
├── workflows/
│   ├── software-engineering.yaml             # task lifecycle
│   ├── design-lifecycle.yaml                 # design document lifecycle
│   ├── release-lifecycle.yaml                # release lifecycle
│   └── escalation-lifecycle.yaml             # escalation lifecycle
└── docs/
    ├── release-planning.md                   # releases/epics/journeys/tasks + WSJF
    ├── design-documents.md                   # design schema + review process
    ├── acceptance-criteria.md                # LLM-verifiable acceptance criteria
    ├── dependency-management.md              # task/release dependency chains
    ├── task-lifecycle.md                     # task status transitions + claiming
    ├── agent-onboarding.md                   # how a spawned agent orients itself
    ├── agent-supervision.md                  # spawning/monitoring/verifying agents
    ├── planning-workflow.md                  # design conversation -> structured work
    └── release-deploy-ceremony.md            # verified release delivery
```

The module also contains provider-independent rules and conformance drivers in
`authorship`, `plangate` and `workspacescope`. Their evidence types describe shared policy,
while entity models, persistence, gates and services remain plugin-owned. Neutral
directory-to-workspace binding resolution belongs to the host; plugins receive its
workspace name through `WEFT_WORKSPACE`.

## Why it exists

An SDLC plugin ships with weft today: `weft-local` (in this repo at `plugins/weft-local/`). When more than one plugin implements the SDLC workflow, each would otherwise carry its own copy of the lifecycle YAMLs, and the copies can silently drift across:

- different state names (e.g. `verified`/`reviewing` in a task lifecycle)
- different gate names (`code-review` vs `code_review`)
- different gate sets (a single `design_review_clean` gate vs a two-gate `review_findings_closed` + `design_score_meets_threshold`)
- different prompt templates and operator hints

`sdlc-contract` provides one authoritative definition for consumers to import.
That does not prevent an out-of-tree plugin from keeping an older pin or its own
copy. Dependency updates, regeneration and consumer parity checks establish which
version actually ships; a shared source alone does not prove parity.

## Public API

```go
import sdlccontract "wefthq.dev/weft/sdlc-contract"

// Read raw YAML bytes for a named lifecycle.
data, err := sdlccontract.Read("software-engineering")

// Or panic at init time if absent.
var taskWorkflow = sdlccontract.MustRead("software-engineering")

// Walk the embedded filesystem.
fs.WalkDir(sdlccontract.FS(), ".", visitor)

// Enumerate canonical names.
for _, name := range sdlccontract.Names() {
    ...
}

// Read an SDLC-doc body for `weft docs get topic=<name>`.
body, err := sdlccontract.ReadDoc("release-planning")

// Enumerate SDLC doc topics (name + description).
for _, d := range sdlccontract.Docs() {
    ...
}
```

Stdlib-only — no yaml.v3, no third-party deps. Validation belongs to consumers (`core/process.ParseProcessYAML` is the canonical weft parser).

## Updating a YAML

1. Edit the YAML file under `sdlc-contract/workflows/`.
2. From the weft repo root: `make generate` regenerates Go status constants and OpenAPI enum fragments in every consumer.
3. `make check` runs the lint + test suite.
4. Commit the YAML edit and the regenerated files together — never independently.

`gen-lifecycle` (lives in `weft/tools/gen-lifecycle/`) is the codegen tool. Its `--in` flags point at `sdlc-contract/workflows/` so any YAML edit propagates everywhere.

## Updating an SDLC doc

1. Edit the canonical markdown under `sdlc-contract/docs/`, not a staged or vendored copy.
2. From the weft repo root: `make stage-bundled-package` restages the bundled weft-local package (which copies these docs into its staged tree); commit the staged tree + `inventory.json` diff.
3. An out-of-tree plugin that vendors this module picks up the edit when it bumps its vendored copy. weft-local's parity tests pin its manifest and bodies to `ReadDoc`/`Docs`, so a stale copy fails those checks when run. Rebuild after staging to verify the served result.

To add or remove an SDLC doc topic, update `sdlcDocs` in `docs.go`, `expectedDocNames` in `docs_test.go`, and `plugins/weft-local/plugin.yaml` in the same change. Any other plugin that ships these topics updates its own manifest.

## Module versioning

This module ships with weft. Future versioning uses subdir-aware Git tags of the form `sdlc-contract/vX.Y.Z`, matching the convention for other Go submodules. Consumers pin a published tag or a commit-derived Go pseudo-version. There is no
module version constant or changelog to bump for a Go API change. After the
contract change is committed and available from the module origin, consumers can
resolve its version with `go list -m wefthq.dev/weft/sdlc-contract@<commit>` and
update their requirement (and vendor tree, when used). Tagged releases use:

```
require wefthq.dev/weft/sdlc-contract vX.Y.Z
```

## OSS extraction

If/when the SDLC contract's release cadence needs to diverge from weft's, this directory can be lifted into its own repo via:

```bash
git filter-repo --subdirectory-filter sdlc-contract
```

Module path stays stable across the move. The minimal API surface and stdlib-only deps make extraction safe.

## What's NOT in this module

- **Go domain types** (Task, Design, Release, Escalation) — plugin-internal. Each plugin generates its own types from these YAMLs via `gen-lifecycle`.
- **A provider's wire format** — each provider owns its own.
- **Gates and services** — plugin-private.
- **`default.yaml` and `simple-pipeline.yaml`** — those are domain-neutral process fallbacks owned by core, not part of the SDLC contract.

## See also

- `weft/docs/architecture.md` — full weft architecture.
- `weft/docs/plugin-equivalence.md` — what plugin equivalence means and what it costs.
- `weft/tools/gen-lifecycle/README.md` — codegen tool documentation.

## Workspace scope contract

`workspacescope` exports the plugin-owned scope rule and conformance runner.
Like `authorship`, this package contains executable, standard-library-only rules.
The provider supplies workspace membership using the host-injected workspace name;
the shared package performs no filesystem or storage I/O. `RunConformance` owns the case
loop, while each plugin materializes real fixtures in its adapter. Public list/search handlers apply the rule before querying rows.

`RunReadConformance` checks exact row IDs and scope echoes across all six lists,
decisions search and knowledge search. Its adapter seeds real provider rows and
invokes real read handlers, translating physical IDs back to logical fixture IDs.
`ExpectedReadVerdicts` and `DiffReadVerdicts` support cross-provider comparison;
the runner rejects foreign rows, missing echoes and divergent absent/NULL handling.
Effective absent, NULL and empty ownership are unassigned; journey/design ownership
comes from the parent. A provider must document representations it cannot store
(such as NULL in local NOT NULL columns) and map those fixtures honestly. Worktree
identity remains covered by `RunConformance` and provider end-to-end tests.

## Release-plan conformance

`plangate` evaluates the scoped release roster, task text and dependency
edges. Providers supply graph availability explicitly and adapt the
findings to their review output. `RunConformance` owns the case loop, and
each provider supplies an evaluator to exercise its adapter against the
same expected findings.

## Byte-bounded list page conformance

`listpaging.Cases` covers public pageable entity reads. Run
`listpaging.RunConformance` with an adapter that seeds a real store and
invokes each public handler at the case budget. Supply the original
encoded response and declare the provider's existing row and pagination
keys. The runner verifies byte length, ordered row IDs, exact field
values, continuation by actual row count and typed oversize refusals.
Bare arrays complete on the first empty page.

## Workflow state conformance floor

`workflowstate` publishes source-derived cases for the plugin-owned start-state
mapping and guarded workflow-state entry rules. This is a **floor, not a ceiling**:
another provider may add behavior above the floor. The package contains no rule
implementation, host types, YAML parser, or production import of `testing`.
Its standard-library-only definition shapes preserve declaration and target order;
a provider translates and validates them with its normal loader. Canonical fixtures
select `software-engineering` from this module through the provider's normal
bundled-workflow path, rather than installing that YAML as a project override.

Implement `Adapter.Observe(ConformanceT, Scenario)` using the provider's real
implementation and store, and pass it to `RunConformance`. The runner owns the
entire case loop, rejects empty tables and nil adapters, checks every executed
case ID, and names the case and operation on mismatch. The adapter receives
inputs only. `ExpectedVerdicts` and `DiffVerdicts` compare all IDs, including
missing ones. `Cases` returns fresh nested data and includes the existing local
test citation for every case.

Observations are admission/refusal, structured wire codes and required diagnostic
fragments, mapped state/source/resolved process, entry acknowledgment, current
stored status/owner, and selected predicate evaluation counts. Start and entry
observations exclude worker engine calls, prompts, Fail counts, audit-row formats
and receipt counts; `complete` observations additionally report the completion
effects described under provider capabilities below. The suite does not certify
audit durability. Custom terminal entry is observed as an entry; completing a task
is the separate `complete` operation.

Every fixture definition must be valid under the core loader's rules
(`ParseAndValidate` and `ValidateStatusProjections`): a provider that validates
definitions in production refuses an invalid fixture before the operation under
test runs. weft-local's `TestWorkflowStateFixtureDefinitionsValidate` enforces this
for every case against the generated status vocabulary, so a new fixture is
checked as it lands.

The local adapter calls actual stdio handlers and the actual service against a
fresh SQLite database. Service scenarios count evaluator selection and real
predicate reads without replacing predicate verdicts. `Scenario.DesignHistory`
requires an actual transition into `needs_design` before claiming; a task merely
created with that status does not supply the same historical evidence.

`TestExternalModuleConformance` materializes a separate module in `t.TempDir()`
from the data files in `workflowstate/testdata/externalmodule`. The fake Go source
and module template use `.txt` suffixes so staged-file hooks never select a nested
module as a workspace package. The test computes the contract root's absolute path
at runtime and writes it into the temporary module's replace directive.

The literal observation replay proves API portability, not a plugin implementation.
With `GOWORK=off`, the parent runs passing and broken fake modes, requires actual
passing conformance subtests, and requires the broken mode to fail naming
`start-verified`. It also checks the temporary module's full test dependency list
on every run, rejecting any weft package except this contract and its workflowstate
package. Standard-library internal packages are permitted. The parent runs
`gofmt -l` on the materialized fake source and requires empty output.

Run the proof from `sdlc-contract/`:

```sh
go test -count=1 -run TestExternalModuleConformance -v ./workflowstate
```

### Workflow-state provider capabilities

`workflowstate.Adapter` and `RunConformance(t, adapter)` keep their signatures.
An adapter may implement the optional interface:

```go
WorkflowStateCapabilities() workflowstate.Capabilities
```

`Capabilities` has three booleans: `CanonicalOnlyStatus`, `WorkLog`, and
`AgentCounter`. An undeclared adapter gets `FullCapabilities()`:
literal process statuses, work log and agent counter. weft-local explicitly
returns that full declaration. A declared zero value disables the two optional
stores while retaining literal statuses. Declarations select expected values in
the suite; adapters never receive expectation masks or choose cases.

For canonical-only storage, completion expectations derive `Status` entirely
from the definition, in this order:

1. An explicit `State.StatusProjection` wins, followed by
   `State.StorageProjection`. The latter is neutral storage-only metadata:
   literal-status providers **must ignore it**, and canonical-only adapters receive
   it in the definition and can use it when materializing their real storage.
2. Exact canonical entry names (`claimed`, `needs_design`, `design_ready`,
   `ready_for_implementation`, `in_progress`) retain their status.
3. For nonterminal states, `ExecutorAction=design` maps to `needs_design`; another
   nonempty executor action maps to `in_progress`. A non-executor target of a
   claimable state's `ClaimTarget` maps to `claimed`. A `design_review` binding
   in `Definition.Gates` maps its `From` to `design_ready` and its `To` to
   `ready_for_implementation`. `Binding.Check` names the gate; the first matching
   binding in declaration order wins (From before To).
4. Terminals map by `TerminalKind`: `success` to `completed`, `failure` to
   `cancelled`. Terminal states do not inherit executor, claim-target, gate,
   initial or claimable-entry roles.
5. A remaining nonterminal initial or claimable entry state maps to `todo`.

A defined state without one of these roles must declare `StorageProjection`;
the suite rejects an unclassified fixture rather than guessing from its name.
The completion fixtures explicitly assign `reviewing` to the roleless checking
state and `waiting_for_human` to the roleless parked state. Renaming either state
preserves its declared projection, just as renaming a work state, claim target or
terminal preserves its structural projection. Unknown source sentinels that are
absent from the definition remain unchanged for refusal tests.

Canonical definitions and project copies already use canonical statuses. Fixture
inputs continue to name process states; an adapter materializes that position
using its real storage representation. Storage-only metadata does not alter
literal-provider execution routes or expected statuses.

Every completion observation also reports `Result.RecordedState`, on success,
refusal and retry. This is the persisted process position: read the literal stored
status for literal-status providers, or the separately persisted recorded state for
canonical-only providers. The suite checks it for every provider. This preserves
the exact process state even when two terminals share the same canonical status,
and agrees with the recorded-state precedence used by start mapping. Other
operations leave this field empty; start mapping still reports `StartState`.
The start, entry and dependency expectations remain unchanged because their
persisted statuses are already canonical.

A first successful completion requires `WorkDelta=1` and `CounterDelta=1` for the
respective supported stores, and exactly zero for each unsupported store. These
fields are always compared. History, completion timestamp, claim clearing,
refusal effects and retry idempotency remain universal. No cases are skipped.
`ExpectedVerdicts()` retains full expectations; declared providers comparing
verdict maps use `ExpectedVerdictsForCapabilities(caps)`. `DiffVerdicts` compares
selected observations without applying further masks.

These Go-only conformance changes do not change lifecycle YAML, embedded SDLC doc
bodies, doc regions or registered generated artifacts; they require no generation
or bundled-package staging.

### Task release membership conformance

`taskrelease.RunConformance` accepts an adapter that invokes a provider’s real
task create and update operations and reads back membership and public status
history. It pins per-addition approval for in-progress releases, including the
refusal remedy, durable approval event, and same-release editing boundary. The
provider supplies fixture IDs and observes results. The suite owns the expected
verdicts.
