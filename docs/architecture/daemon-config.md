# Daemon configuration: selections and live defaults

`weft init` records which detected executors the operator accepts. The generated
`.weft/daemon.yaml` contains only selections, for example:

```yaml
enabled_executors:
  - codex
  - opencode
```

Declining all prompts, or running noninteractively, creates no daemon config.
`weft init add-executor <name>` writes the same selection format. Both commands
preserve existing explicit configuration, including unknown keys and comments;
they do not turn omitted settings into explicit values. Duplicate additions do
not rewrite the file. Whitespace may normalize when adding a selection.

The principle is that **an operator's choice belongs on disk; an unchosen host
default belongs in the running host**. Preset settings live in
`internal/daemon/config_file.go::ExecutorPreset`; general defaults live in
`internal/daemon/config.go::DefaultConfig`. Neither is copied into a project as
an incidental consequence of enabling an executor.

## Reading a file

`daemon.LoadConfig` and the scheduler's explicit `--config` path share parsing.
They begin with the current host defaults. Omitted scalar settings retain those
defaults. In particular, omitted `notifications.desktop`, including an empty
`notifications: {}` mapping, inherits the current host value. An explicit
`notifications: {desktop: false}` remains false. Initialization does not pin that
setting. Consumers decide when to reload; this format does not add a cache or a
notification refresh policy.

An omitted `executors` key retains the host's inherited executor definitions.
An explicit list **replaces** them, including an empty list. After that, `enabled_executors` adds
current built-in presets in selection order, skipping names already present.
Explicit definitions win wholesale by name: their omitted properties are not
filled from a preset. Duplicate selections add one executor; unknown or empty
preset names and incorrectly typed selections are errors.

For example, this intentionally excludes the default executor and supplies a
custom codex definition. The codex selection does not overwrite it:

```yaml
executors:
  - name: codex
    adapter: codex
    model: my-chosen-model
    max_concurrent: 1
    sandbox: workspace-write
enabled_executors: [codex, opencode]
```

To keep another executor when specifying an explicit list, include its complete
chosen definition in that list too. The numeric and sandbox values above are
explicit example choices, not another source of preset defaults.

The [Codex sandbox and approval contract](stage-execution-settings.md#codex-sandbox-and-approval)
describes how this setting applies on fresh and resumed turns.

A preset exists only for an adapter the shipped host registers (see
`internal/executor/adapters.go::BuiltinAdapterNames`); `ExecutorPreset` refuses
any other name, so a selection or `weft init add-executor` argument cannot name
an adapter the daemon would then silently drop at load.

Global `daemon.executors` in the user's `.weft/config.json` remains an
**absent-file fallback only**. Any project daemon.yaml, even an empty one or a
selection-only one, excludes those global definitions. This change does not
redesign global/project precedence.

### Executor binary paths

An executor definition may set `binary_path` to the full path of its executable,
including a wrapper or guarded launcher that accepts the selected adapter's CLI
arguments. Two named executors using the same adapter may select different
binaries. Omitting the path, or setting an empty string, preserves the adapter's
existing default executable and PATH lookup behavior.

A nonempty path must be absolute and already clean (no redundant separators,
trailing separator, `.` or `..` components). At config load and validation it must
point to a regular file with at least one executable permission bit. Invalid
paths refuse with `STAGE_ENGINE_UNAVAILABLE`, naming the executor, adapter and
`binary_path`. Symlinks are followed for these checks, but the declared path is
preserved rather than rewritten to its target. Filesystem changes after loading
can still cause a launch failure.

This property follows the executor definition's existing precedence: an explicit
project definition wins wholesale over a preset; omitted properties do not inherit
from it. The user `daemon.executors` fallback can also supply `binary_path`, but
only when the project daemon file is absent, and only for names not already in
the host default definitions. This is separate from the per-key project/user
layering of host `config.json` settings; executor properties are not merged across
tiers.

### Default executor selection

The optional `default_executor` key selects the baseline engine when local pool
enqueue or ad hoc dispatch omits its executor argument:

```yaml
executors:
  - name: pi
    adapter: pi
    model: <available-model-id>
default_executor: pi
```

The example sets `model` because a `pi` or `codex` executor runs workflow
stages in a native session and needs a resolved model (the executor's `model`,
`--model` on the dispatch, or the stage's `execution.model`), and without one
every such dispatch refuses with `STAGE_MODEL_REQUIRED`. The preset that
`enabled_executors: [pi]` adds carries no model, so choosing one takes an
explicit definition, which replaces the inherited list as described above.

The value must name an executor in the resolved `executors` list, after explicit
list replacement and `enabled_executors` expansion. `Config.Validate` and the
live dispatch config projection use the same membership check. An unknown name
is refused with `default_executor "X" does not name a configured executor`.
This key does not add or enable an executor, or change inherited definitions.
The global config.json fallback does not accept this key.

An explicit executor argument always wins. Otherwise the configured default is
checked against registered names and selected regardless of automatic inventory
size, including zero or one. If it is configured but not registered, dispatch
refuses with `STAGE_ENGINE_UNAVAILABLE` naming it; it never falls back to another
engine. A custom configured name can be selected even outside automatic inventory.
Without a default, the existing rule is unchanged: one automatic inventory
executor is selected, while zero or several refuse with `EXECUTOR_REQUIRED`
listing the available inventory names.

The preference is read with the per-dispatch snapshot and frozen for that
attempt. It does not change remote queue selection, redispatch's recorded-engine
default, scheduler routing, or per-stage execution settings.

## Existing projects and retired models

Upgrading does not migrate or prune existing daemon.yaml files. Previously
written defaults remain explicit overrides. Enabling another executor preserves
them instead of expanding the file further.

Every load warns on stderr with `DAEMON_RETIRED_MODEL` when an explicit claude
executor uses the known retired former default `claude-sonnet-4-20250514`.
The warning is independent of the CLI log level and includes the file, executor,
model and recovery advice. It leaves the model and file unchanged. It detects
that exact adapter/model combination, not arbitrary dated models or live provider
availability; it cannot establish whether the value was generated or deliberate.

Change that executor's model to the supported family alias `sonnet`, or review
all custom settings before replacing an entirely uncustomized old generated file
with selections. Merely removing `model` from an explicit executor does not
inherit the default executor's model, because explicit lists replace.

A deliberate retained pin can acknowledge this exact warning on its own entry:

```yaml
executors:
  - name: retained
    adapter: claude
    model: claude-sonnet-4-20250514
    max_concurrent: 1
    retired_model_acknowledged: claude-sonnet-4-20250514
```

Only an exact matching acknowledgment suppresses that entry's warning. It neither
changes the model nor suppresses other entries or future retired models.
Unacknowledged warnings repeat on each load; removing an acknowledgment restores
the warning. Automatic writers never add acknowledgments.

## Settings re-read per dispatch

Two safety-relevant settings are re-read from daemon.yaml at the start of every
enqueue/redispatch, not frozen at boot:

- `worker.allow_cross_directory` — a **permission**: whether a dispatch may
  target a worker bound to a different project root (`target_root`).
- `execution_timeout` — the per-attempt bound copied onto the dispatch contract
  and enforced by `core/executor`.

Each dispatch takes ONE immutable snapshot of both values (through
`daemon.LoadConfig`, the same reader the desktop notifier uses — there is no
second parser). The snapshot is taken before any task is created, workspace
uploaded, or contract built, so an in-flight dispatch never observes a mid-run
edit and concurrent dispatches never share mutable config. Reading once per
dispatch — not per request — is what makes an edited file take effect on the
NEXT dispatch without a restart.

If daemon.yaml cannot be read at dispatch time, the dispatch is **refused**:
inability to evaluate a permission is not a pass. This replaces an earlier
boot-time fallback that silently PERMITTED cross-directory when the read failed.

The scheduler submits through `dispatch.Service` with pool placement; a worker
runs the workflow and reports through the shared finalizer. `max_concurrent`
bounds outstanding scheduler runs, including queued and leased runs and unresolved
reservations, in the durable daemon admission journal. Restart does not reset the
count; only a provider-confirmed seal or disposition retires a slot.

The top-level daemon.yaml keys `gated_pipeline`, `gate_names`, `revision_budget`
and `project_root` are removed. Every reader rejects their presence with typed
`daemon_config_key_removed`, even for false, zero, empty or null values. Use
workflow gates (or the [ADR 0020 §6 roster](../adr/0020-run-identity-and-dispatch-placement.md)
for a run without a workflow), the run's single revision budget, and the admitted
command/runtime root with managed workspace provisioning. There is no compatibility
mapping or opt-in mode. Worker routing labels and wire/checkpoint fields with the
same names remain valid.

The selected executor's `execution_timeout` is copied to the run contract and
honored by the worker for each engine invocation. An accepted
`EXECUTION_TIMEOUT` terminal retires capacity using the existing pool behavior;
an unconfirmed process drain does not gain a new recovery contract here.

## Compatibility and limits

All scheduler and worker readers must run a host that supports
`enabled_executors` before using this format. Older hosts ignore the new key;
they will not enable the selected additions. Before downgrading, manually
materialize and review a complete explicit executor list with the settings wanted.

`scheduler start --generate-config` remains an explicitly requested **complete
snapshot**, generated from `DefaultConfig`. That command still pins the snapshot's
values; it is the exception to automatic choice-only initialization.

The sparse editor refuses symlink targets, malformed or multiple YAML documents,
root merge keys, and aliases or shared anchors in the selection being edited. It
preserves ordinary unrelated nested YAML nodes. Refusals leave the original file
unchanged. Successful writes preserve existing permission bits and use an adjacent
temporary file plus rename, preventing partial replacement. This is not a
transaction with simultaneous external editors: do not edit the file concurrently.

## Worker lease concurrency

Worker startup and fresh `weft worker register` use the same resolved configuration
and validate it with `Config.Validate`, as the scheduler already does. The worker
lease bound is the minimum of top-level `max_concurrent` and every available
executor's `max_concurrent`. Unavailable executors do not constrain the bound;
a worker with no available executors refuses startup. An executor cap above the
global cap is invalid, even if that executor is unavailable. This is a per-worker
bound, not a fleet quota or a sum of independently scheduled executor capacities.

Applied `enabled_executors` presets currently have cap 1. Raising only the global
key therefore leaves a worker with an available preset-defined executor at 1.
For parallel worker leases, set the global key to at least the desired count
and provide explicit definitions with each available executor's cap at least that
count. Explicit definitions replace wholesale: include the desired adapter,
model and other options. A selected name already present is retained, so selecting
`claude` with no explicit list retains its inherited default cap rather than
replacing it with the preset. Preset defaults are unchanged.

A file containing only `max_concurrent: 1` inherits the default claude cap of 2
and is refused, matching scheduler validation:

```text
invalid daemon config: executor[0] "claude": max_concurrent (2) exceeds global max_concurrent (1)
```

For serial operation, also supply a complete explicit executor list with each cap
set to 1. No config file is automatically rewritten. Restart after configuration
changes. The INFO record `worker concurrency configured` reports
`global_max_concurrent`, sorted `available_executor_limits`, `configured_capacity`,
`max_parallel` and `limiting_reason`. Equal global/executor bounds report
`global_limit`; a smaller executor bound reports `executor_limit:<name>` (the
first limiting name alphabetically on a tie).

### Worker workspace policy

`workspace_policy` accepts exactly `shared`, `worktree`, or `dedicated`. The
loader validates a supplied value before applying defaults: unknown values
(including `dedicate`), explicit empty strings, null and non-string values refuse.
An omitted field or absent config file retains the `shared` default. A typo's
error names the value and the closed set:

```text
workspace_policy "dedicate" is unsupported; expected "shared", "worktree" or "dedicated"
```

Worker startup and fresh registration apply this mapping:

| Policy | `persistent_project` (Git source) | `ephemeral_sandbox` |
|---|---|---|
| `shared` (default, including omission) | Managed per-lease Git worktrees, at any valid concurrency | Fresh tmpdir sandbox per lease |
| `worktree` | The same managed per-lease Git worktrees and admission checks | Refuse: `worktree_requires_persistent_git_root` |
| `dedicated` | Execute at the project root; configured `max_concurrent` must be 1 | Refuse: `dedicated_requires_persistent_root` |

**Shared and worktree coincide on persistent Git roots.** Both retain independently
scoped worktrees/branches under the runtime workspaces directory and preserve the
source checkout. Shared has no extra concurrency restriction: the default global
cap of 3 remains supported. No default config that runs today newly refuses.
Shared ephemeral execution keeps its existing tmpdir behavior and cleanup.

Dedicated uses the existing project-root provisioner and never removes that root
on cleanup. Its serial rule refers to the **configured top-level**
`max_concurrent`, not the **derived effective capacity** (the minimum of the global
and available-executor caps). For example, configured global cap 3 with an executor
cap 1 still refuses dedicated with `dedicated_requires_single_concurrency`, even
though effective capacity would be 1. Set both global and executor caps to 1 for
dedicated. This is serial execution within one worker, not a fleet-wide root lock;
coordinate other writers to that root separately.

Shape comes from the existing registration labels: a directory containing a
`.git` directory or linked-worktree file is persistent; an ordinary non-Git
directory is ephemeral. Worktree on that ordinary directory refuses as shown
above. A `.git` marker alone does not prove repository health: a persistent
source that Git cannot resolve refuses `persistent_source_not_git`, with no
sandbox or live-checkout fallback. Unknown shapes refuse `unknown_worker_shape`.

Managed modes additionally refuse unavailable lease-managed provisioning
(`lease_workspace_provisioner_required`), an invalid runtime location inside the
source or Git common directory (`managed_runtime_unavailable`), and a source
without a readable HEAD commit (`managed_source_head_unavailable`). An unborn
source needs at least one commit. Each lease resolves HEAD again before allocation;
a later allocation failure never selects another provisioner. Dedicated requires
a usable Git project root but does not require managed capability or a committed
HEAD. The existing project-root provider also checks the root on each lease.

Workspace startup refusals are typed `WorkerWorkspaceError`, code
`WORKER_WORKSPACE_REFUSED`, with policy, shape, reason, remedy and any wrapped
source/runtime cause. The CLI prints the refusal on stderr and exits nonzero,
even with silent logging. For example, `worktree` on an ephemeral worker names
`worktree_requires_persistent_git_root` and advises starting from a committed Git
root or choosing shared sandbox behavior. Config syntax/membership errors remain
configuration errors. Detached startup preflights before spawn; its child checks
again before readiness. No refusal prints a successful worker id or registers a
ready worker. Restart after policy/config changes; files are not rewritten.

Fresh operator registration accepts `--config` with the same meaning as worker
startup, and reports the effective bound and available engines for that machine,
root and configuration. Register and start with matching inputs. Credential-mode
startup enforces its current local bound but only heartbeats its existing remote
registration; it cannot refresh stored remote `max_parallel`. Changed inputs need
an authorized registration update; worker credentials do not grant operator access.

### Executor admission

Worker start, including detached startup, and scheduler start --dry-run validate
all resolved executor definitions before proceeding. An adapter must belong to
the host registered adapter inventory. An unregistered adapter is a configuration
error; the refusal names the executor, adapter and supported adapters. Executor
names may be custom names and do not have to match their adapters.

Every definition in the resolved executors list is selected. There is no
per-definition enabled flag. Explicit lists replace the default list;
enabled_executors presets append definitions. Remove an entry or its selected
preset to disable it.

Registration is distinct from binary availability. Validation does not probe
PATH. A registered adapter whose required binary is absent remains unavailable:
worker startup skips it, its cap does not constrain worker capacity, and startup
refuses only if no executors are available. Scheduler dry-run validates the
configuration without requiring executor binaries on PATH.

## Worker runtime pools

Headless worker capture uses a separate same-binary collector, ready before fd
redirection. Weft-owned streams are framed and engine stdout/stderr use dedicated
pipes. Streaming redaction precedes formatting, labels and disk writes; raw shared
descriptors mask contiguous fragments of registered credentials at least as
long as the admission floor. Ordinary
writes retain blocking backpressure. Runtime fatal output goes through a sanitized
crash pipe, with durable loss receipts and independent fatal-write release and
post-exit persistence deadlines. No raw crash file is written. See
[the harness contracts](e2e-harness.md#headless-capture-and-startup-contracts) for
residuals, shutdown and native-process verification.

Residuals: A single producer that inserts bytes inside a configured secret on an
exact stream can persist the separated pieces (for example, "ABC!DEFGH" for
"ABCDEFGH"). Reversible encodings (hex, base64 and similar) are not masked. Both
are tracked as a follow-up. Shared streams can retain pieces shorter than the
admission floor when interleaving breaks a secret into smaller runs. Unregistered or unknown secrets get no inventory guarantee. `--allow-legacy` uses
only the reader's current inventory, so unknown old secrets or fragments may
remain. Same-UID filesystem tampering is outside the boundary. Files that engines
or tools write outside worker log capture are not sanitized by it.

Secret-bearing values pass one shared typed admission validator before publication
or launch. Values below its supported minimum, colliding with fixed labels or
markers, or colliding with generated worker identities/metadata are refused with
`unsafe_secret`; the diagnostic explains unsetting an unused value or obtaining a
supported provider-issued credential. Non-secret identifiers are not treated as
credentials. Do not pad or rewrite a real credential to satisfy admission.

### Worker log migration

Restart workers to adopt the new capture descriptors and per-file generation
evidence. Existing files are never blessed or rewritten. Each new ordinary,
rotated and crash file has a `.generation-evidence` sibling bound to its generation,
role and immutable opened-file identity. A `.capture-receipt` sibling records
capture status. These sidecars deliberately avoid the `.json` suffix because the
worker registry shares the directory and older binaries treat every `.json` file
there as a worker entry. A payload marker alone proves nothing;
missing or mismatched evidence is legacy. This prevents payload-only marker
forgery; deliberate same-UID filesystem tampering is outside this boundary.
New readers refuse legacy files with an
actionable `--allow-legacy` remedy. This opt-in warns before output and uses only
the reader's current secrets; it cannot promise protection for unknown old secrets
or reconstruct all historic fragments. New files contain fixed source labels;
legacy unlabelled lines display under `all` or `unknown`.

To remove pre-upgrade material, first stop the affected worker using the normal
worker stop workflow and verify its producers have exited. In the selected runtime
pool's `workers` directory, delete that worker's `.log`, numbered `.log` backups,
`.log.crash`, and their `.generation-evidence`/`.capture-receipt` siblings (including
interrupted temporary siblings). Check the worker identity and selected runtime
root before deleting; do not delete the credential directory under
`$HOME/.weft/workers`. Delete exported copies or backups separately. Log deletion
is explicit; deploying or viewing logs does not scrub old files.

### Runtime root selection

`WEFT_RUNTIME_DIR` selects the non-secret worker runtime root. A nonempty value
wins over the default, which is exactly `$HOME/.weft/runtime` when the variable
is unset or empty. There is no daemon.yaml/config.json key or WEFT_HOME alias;
`--config` and the project directory do not change this precedence.

The override must be an absolute path. An existing override root must be 0700, owned by the invoking user. It must be a real directory, not a symlink. Missing
roots are created by writers with mode 0700; readers do not create them. Existing
workers, cache, workspaces and worktree-prune-reports children must not be symlinks
or resolve outside the physical root, including inward-pointing aliases. Invalid
roots fail closed without falling back to HOME. Explicit roots are resolved to
their physical location; the historical default retains its lexical HOME path.

For a sandboxed Codex lane, follow the
[manual and managed launch rules](../maintainer-guide.md#sandboxed-codex-lane-brief).
A temporary runtime requires excluding implicit temporary write grants so
that journal access cannot expose sibling state.

Use the same environment for every command that operates on a pool:

```sh
export WEFT_RUNTIME_DIR="$(mktemp -d /tmp/weft-runtime.XXXXXX)"
chmod 0700 "$WEFT_RUNTIME_DIR"
unset WEFT_BUNDLED_PLUGIN_CACHE
WORKER_ID="$(weft worker start -d)"
weft worker list
weft worker logs "$WORKER_ID"
weft worker stop "$WORKER_ID"
weft worker stop --all
```

Unsetting or changing WEFT_RUNTIME_DIR selects a different pool. Commands do not
search or migrate other pools; `stop --all` stops only the selected pool. Empty
list/stop results and missing-worker/log diagnostics name the selected root. The
new `EVIDENCE` column in the list table identifies the basis of each worker
state. Use `weft worker list --output-format json` for the stable
programmatic interface. See [worker roster evidence](worker-lease-lifecycle.md#worker-roster-evidence).

The root holds workers (registry and logs), workspaces (per-lease managed Git
worktrees), and worktree-prune-reports. A nonempty `WEFT_BUNDLED_PLUGIN_CACHE`
selects its `-v2` sibling. The other cache roots are
`<WEFT_RUNTIME_DIR>/cache/bundled-plugins-v2` when a runtime override is selected
and `$HOME/.weft/cache/bundled-plugins-v2` by default. Both path
settings reach the bundled plugin and repository documentation generators.

The no-HOME-write guarantee covers runtime/cache infrastructure on the **local
plugin backend (bundled weft-local, no remote worker credential)** with the physical
project root, project stores, and canonical Git common directory outside
`$HOME/.weft`. Linked checkouts can have a common directory elsewhere; verify
that destination too. Project databases remain
project-owned. Arbitrary executor/generator programs and explicit HOME-targeting
DB/cache settings are not sandboxed by this setting. **Secrets are NOT relocated**:
remote worker pins, derived/refreshed credentials and keychain file mirrors
under `$HOME/.weft/workers` remain in their existing credential stores and are
outside this guarantee.

The CLI refuses an explicit runtime root inside the current Git source checkout
or its canonical Git common directory before bootstrap/discovery can materialize
its runtime-derived cache, including on help commands. This read-only check also
covers linked checkouts, aliases and missing path suffixes. Non-Git directories
have no project containment rule. Worker admission and allocation revalidate the
location. Context-free resolver/cache callers outside the CLI do not perform this
early project check, and explicit cache paths remain independently selected.
Concurrent filesystem changes after validation remain outside this guarantee.
The sentinel proof observes ordinary owned plugin/executor descendants
concurrently through stop and reap at a 10 ms
poll interval. A descendant created and fully detached between two polls remains
unobservable; this proof does not cover adversarial double-fork/setsid daemons.

Directory validation is not a race-proof boundary against concurrent mutation
by the same UID. Registry/log leaf-file symlinks (.lock, .log, .log.crash) inside
an accepted root remain a same-user risk; derived cache preflight rejects
cache symlinks, including leaves. Do not let other processes mutate an active pool.
