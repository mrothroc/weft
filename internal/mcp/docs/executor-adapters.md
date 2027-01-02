# Executor Adapters

This topic is served by the weft host. Start with **Foreground dispatch** to run
one prompt with an installed, authenticated engine CLI. Issuer provisioning,
later in this topic, enrolls a host ad hoc issuer and exports its trust to a
provider plugin that verifies it; the foreground recipe does not need it.

## Foreground dispatch

Start with `weft tasks dispatch --help` for the flags and exit table, and
`weft run --help` for retained failure evidence. Prefer foreground ad hoc to run
a task: it runs the selected workflow once on a provisioned checkout, needs no
worker registration or running daemon, and retains the result on a local branch.
Choose `--placement pool` instead when many queued tasks should be drained by
long-lived workers, or for push-based remote execution. Use a manual lane — you
or another agent does the work directly and records completion — for work no
engine should run, or an operator-only step. A local worker queue and cloud
dispatch have their own setup. Ad hoc dispatch has no detached mode: it always
runs in the foreground.

Enroll authority once for the checkout, then dispatch a stored task:

```sh
weft adhoc enroll --root <checkout>
weft tasks dispatch <task-id> --placement adhoc --root <checkout> --executor <engine> --model <model>
```

`--root` for enrollment must be an absolute existing directory; `--json` emits
the public enrollment snapshot and `--rotate` explicitly rotates the enrolled
issuer after its durable drain checks. Add `--workflow <name>` when the task has
no resolved workflow, and note that an executor may require `--model` (the `pi`
adapter, for example). A storage provider may require its own issuer enrollment
before dispatch; see that provider's documentation.

Install and authenticate the engine CLI before dispatch. In a Git checkout with
a committed baseline, run one prompt:

```sh
weft tasks dispatch --placement adhoc --prompt "Write a short repository layout summary in layout-notes.md" --executor codex --root "$PWD"
```

Add `--model "$model"` after setting `model` to an ID your engine and account
support. Pass the prompt as one quoted argument to `--prompt`, read it from a
path with `--prompt-file PATH`, or read it from stdin with `--prompt-file -`
(ad hoc only, mutually exclusive with `--prompt`). The
selected executor's `execution_timeout` in `daemon.yaml` applies, falling back
to the top-level `execution_timeout` when the executor has no override. A
workflow stage can set its own timeout. For ad hoc dispatch, `--timeout` sets a wall-clock
deadline across all stages, attempts and gates. The configured attempt limits
still apply. Expiry reports `run_timeout` after confirmed failure. Process
drain and terminal reporting may take additional time.

Before any admission effect, foreground dispatch runs an optional, bounded
engine readiness preflight. An adapter that implements
`internal/executor.ReadinessProbe` performs a local credential check under
`DefaultReadinessProbeTimeout`; it never starts a model turn. A probe that
reports `Unavailable` refuses before the admission row, lease, workspace, branch
or task status changes. An adapter without a probe, or a probe reporting
`Unknown`, erroring, or exceeding its bound, proceeds unchanged. The codex and
claude adapters implement the probe: codex runs `codex login status` (exit 0 is
Ready, exit 1 is Unavailable) and claude runs `claude auth status` (exit 0 with
`"loggedIn": true` is Ready, exit 1 with `"loggedIn": false` is Unavailable).
Every other result is Unknown. For an explicit provider/model, the pi adapter
uses `pig auth check --model MODEL --json --no-refresh` with a PiG binary named
`pig` that supports this command. A matching `credentials_not_configured`
response with exit 1 refuses the affected stage. With stock `pi`, only
explicit OpenRouter models are checked. A missing `OPENROUTER_API_KEY`
refuses when the standard agent directory is confirmed absent and no custom
profile is selected. Existing native state without a key is inconclusive.
Use native login or include the provider key in the named executor's
`env_allowlist` along with required runtime names. Pi defaults pass no
provider keys. Bare model patterns and other wrappers remain Unknown.
OpenCode proceeds unprobed.

To run a stored task in the foreground, set `task_id` to its ID and pass it in
place of the prompt:

```sh
weft tasks dispatch "$task_id" --placement adhoc --executor codex --root "$PWD"
```

A taskless prompt creates no task and needs no SDLC plugin or `--project-id`.

### Writing a prompt for a managed run

A managed run ends `completed` only when its gates pass on a committed result.
These follow from that, and each one has cost a real run:

- **Ask for the change and its tests in one green commit.** The run's verification
  gate rejects a commit whose tests fail, and each rejection spends one revision
  from the run's bounded budget (`RevisionBudget` in the lease contract). A prompt
  that asks for a failing-test commit first cannot complete; it runs until the
  budget is exhausted. Keep red-first work inside the engine's turn, not in the
  retained history.
- **Say "commit locally" for deliverable changes.** Leave artifact-only outputs
  on disk without a commit. Use the provider's evidence procedure for a
  validated no-change result. See [Local-only managed execution](#local-only-managed-execution).
- **Install the repository's Git hooks in the source root first.** The run's
  workspace derives from that root, and a clone has no hooks until they are
  installed. Without them the engine's commits skip every pre-commit check, and
  what the hooks would have caught reaches whoever integrates the branch.
- **Choose the author and committer before dispatch.** Set
  `managed.commit_identity` to `Name <email>` in the source project or user
  configuration. The project wins. Managed engines default to
  `Weft Engine <engine@weft.invalid>`. Override both tiers for one ad hoc run
  with `--commit-identity 'Build Team <build@example.org>'` or MCP enqueue
  `commit_identity`. Pool workers load their settings at startup.
- **The declared verification command runs in the gate's environment, not a login
  shell.** The gate owner decides which variables pass through. With the bundled
  weft-local plugin that is a fixed allowlist which includes `PATH`
  (`plugins/weft-local/internal/gates/verification/command_policy.go::declaredCommandEnvironment`),
  so the first matching tool on the launching `PATH` is the one that runs. A
  repository that pins a tool version should select it inside its own declared
  command, as this repository's `tools/verification-go-test` does for Go.
- **A taskless run cannot park for a decision.** Escalation capture needs a task
  (`CapturePark` in `internal/daemon/dispatch/dispatch.go`). A taskless run that
  escalates leaves a retained workspace and its local branch for inspection, with
  no pending decision to answer. Inspect it with `weft workspace recovery-list`;
  [runner-contract.md](../../../docs/architecture/runner-contract.md) covers
  disposal.
`--root` selects the source repository. The engine works in a separate
provisioned checkout, outside the live source checkout. The CLI composes
the same dispatch service as MCP in process. Foreground dispatch needs no
running daemon, worker registration or worker credentials. Both
placements require a workflow for a stored task. If resolution fails, dispatch
refuses with `dispatch_workflow_required` before invoking prerequisite policy,
including when `--force` is supplied.

The result lands on a local branch `weft/lease/<id>` in the source repository.
Runs never push. Inspect the branch, run the gates, then merge or cherry-pick it
through the normal review path. When a run escalates,
`weft workspace recovery-list --root <checkout>` lists retained workspaces and
read-only recovery guidance; `weft adhoc recover-binding` audits and settles one
retained task binding. Never edit runtime authority files by hand.

**The private ad hoc store.** Ad hoc dispatch always provisions a private Git
store for the lease, so users no longer need a separate clone whose origin is a local mirror
refreshed before dispatch. Enrollment (`weft adhoc enroll`) is still required. The store isolates configured remote
destinations under cooperative execution; it provides no network confinement.
Runs never push, and the result still lands on a local branch `weft/lease/<id>`
in the source repository. See
[ad hoc private-store behavior](../../../docs/architecture/adhoc-private-store.md).
Hosts older than the first weft release containing the private store still need
the historical quiet-mirror setup: an enrolled clone whose origin is a local
mirror nobody else pushes to, refreshed before dispatch and never during a run.

A Claude live run starts the operator's configured MCP servers, including an
installed Weft if configured, under the operator's real `HOME`.

Acknowledged state entries, gate evaluations and typed findings stream while the
workflow runs. An unavailable/error evaluation remains unanswered even when its
binding policy permits continuation. Audit confirmation and error class are
printed separately. Final output discloses the run mode and gate roster. A
taskless prompt in an initialized project runs the project's active workflow,
so it reports `mode="workflow"`. `mode="no-workflow"` appears only when no
workflow is selected (no active workflow, or `--force` skipping automatic
selection); its `gates=` lists the contract's roster, and `gates=[]` means no
gates were selected. `gates=unresolved gate_roster_source=unobserved` means the
run reported no gate evaluation, for example because it failed before any gate
ran.

Save the run ID from `run=` on the final text line. When a result line is present,
save its `repository=`, `ref=` (the retained local branch), `base=` and `head=`.
Weft leaves pushing and integration to the operator. A result labelled
`partial` can name the engine's committed head even when the worktree is dirty
or native drain evidence is uncertain. This observed head does not certify
completion or grant cleanup authority. A bounded lookup failure preserves the
terminal cause and records a result-observation diagnostic. The ref may
move after observation through external Git or a surviving process.

After integrating a completed ad hoc result, use `weft workspace result-branch`
to preview removal and then pass `--remove` with the displayed tip and target
OIDs. A `retention="cleanup-ready"` line reports the disposition recorded before
workspace cleanup and can still appear after the worktree has already been removed.
`ack=confirmed` acknowledges that disposition. Check the reported `workspace=`
path and Git worktree registration if you need to establish current presence.
The result branch survives checked workspace cleanup.

Use the original source checkout and runtime, including any `WEFT_RUNTIME_DIR`
override, and a durable local target that contains the exact result history:

```sh
weft workspace result-branch --root "$source" --run-id "$run_id" --integration-target "$target"
weft workspace result-branch --root "$source" --run-id "$run_id" --integration-target "$target" \
  --remove --expected-tip "$lease_tip" --expected-target "$target_oid"
```

Set `target` to a full ref such as `refs/heads/main` for a merge that preserves
the lease tip. A squash or cherry-pick alone usually leaves the exact tip
outside the integration branch. After verifying the integration, keep the
lease branch or create a durable pin in the source repository with
`git tag "weft-integrated/$workspace_id" "$lease_tip"` and use
`refs/tags/weft-integrated/$workspace_id` as the target. For an annotated tag,
copy `target_oid` from preview. Keep a `range_completed` result branch for its
handoff. Run removal while other Git processes are idle on the lease ref.

Only a typed native resume refusal uses `SESSION_RESUME_UNAVAILABLE`. Native
model, identity, output and process-drain failures retain their own reason code
and bounded explanation in escalations and aborted run-state visits. Explicit
native turn failures retain the ordinary Fail policy. These diagnostic changes
do not change the exit table below: an independent cleanup/authority error can
still make an otherwise confirmed escalation report `infrastructure_error`.
SIGINT cancels the engine and joins its process tree. Interrupted dirty material
may remain under the `retain-interrupted-recovery` policy for inspection.

The final `outcome=<typed-name>` token is the primary script contract. Exit codes
are secondary. Exactly one terminal outcome line follows the run and cleanup;
a broken output stream may prevent that line from being received. Presentation
failure cannot turn a confirmed provider report into another provider report.

| Outcome | Exit code |
| --- | ---: |
| `completed`, `range_completed` | 0 |
| `gate_refused` | 1 |
| `refused`, `infrastructure_error` | 2 |
| `refused` with `error_kind="ENGINE_AUTH_UNAVAILABLE"` (readiness preflight) | 2 |
| `escalated` | 3 |
| Unassigned (unused by dispatch) | 4 |
| `failed`, `execution_timeout`, `run_timeout`, `engine_rate_limited`, `engine_unauthenticated` | 5 |
| `lease_lost` | 6 |
| `recovery_required` | 7 |
| `delivery_unconfirmed` | 8 |
| `interrupted` | 130 |

An engine readiness preflight refusal reports `outcome=refused` with exit 2 and
`error_kind="ENGINE_AUTH_UNAVAILABLE"`, alongside the login remedy. It happens
before any admission row, lease, workspace, branch or task status change.

A successful full run reports `outcome=completed` and exits 0. A recorded engine
failure can report `outcome=failed` and exit 5. Read the name because several
outcomes share exit 5. To retrieve a retained engine failure, set `run_id` to the
saved ID and run this from the source checkout used for dispatch:

```sh
weft run inspect --run-id "$run_id" --root "$PWD"
```

Inspection returns the retained diagnostic as JSON when one exists.
For `ENGINE_CRASH`, the `engine_failure` line shows the engine's exit status
and recent redacted stderr lines in `stderr_tail`. If stderr is blank or
every nonblank line begins with `Warning:` or `Warn:` (case insensitive,
ignoring leading whitespace), the message also includes recent captured
stdout when available. The truncation flag applies to the combined message.
A nonzero
engine exit whose adapter classifies it retains an engine-exit diagnostic: pi's
provider `401`/`403`/`429` stream errors and claude's classified stream failures
are the built-in examples. Runs that
end before the engine exits nonzero — a start failure, a timeout or a
cancellation — retain no engine-exit diagnostic; so do gate refusals and
workspace failures. For structured dispatch
output, add `--output-format json` to the foreground command. It emits one final
object without live text events. Read `outcome`, `exit_code`, `run_id` and, when
present, `result_reference` with `repository_locator`, `ref_name`,
`base_commit` and `head_commit`.

### Engine and gate provenance

Both dispatch formats name the run-default engine and model. Text prints one
line and JSON carries the same object at the top level under
`engine_provenance`:

```text
engine_provenance run="<id>" executor="pig" adapter="pi" provider="openrouter" model="<m>"
```

`engine_provenance` keeps that run-default meaning: `executor` is the dispatch
executor, `adapter` is the adapter it loaded, and `model` is the model resolved
for the run: the explicit `--model` when set, otherwise the executor's configured
default. `provider` here is the MODEL provider that served the model (for example
`openrouter`, or `openai` for codex); an adapter with no single provider notion
reports the empty string. It is not a plugin id.

A stage can override the engine or model through its workflow `execution`
block or a checkout-local `.weft/execution.local.yaml` override. The ad hoc
result records each executed stage visit's effective selection separately, in
the top-level JSON array `stage_provenance` (objects with `stage`, `engine`,
`model` and `source`) and as one text line per executed stage:

```text
stage_provenance stage="<state>" engine="pig" model="<m>" source="stage"
```

`source` names where the model came from: `stage` for a workflow state's
`execution` block, `.weft/execution.local.yaml` for a local override, `--model`
for the dispatch model inherited by a stage with no stage model, or
`executor-default` when the executor's configured model is used. The
`engine_provenance` object is not rewritten per stage.

Each gate-evaluation line instead names the PLUGIN that served the gate:
`gate="code_review" provider="weft-local"`. The provider is the routed
component owner for a plugin gate and the bundled plugin that registered a
local gate; an unavailable or errored evaluation with no serving plugin prints
`provider=""` explicitly. The JSON outcome projects the same records in a
top-level `gate_evaluations` array. Each entry includes the effective stage
`effort` when set. Unset and historical missing values omit the key. `weft run inspect` reports the same
`gate_evaluations` with `provider` for each host-recorded (ad hoc) evaluation;
a task-backed run keeps its gate records in the plugin's SDLC store, so those
are not visible to the host `run inspect`. When a `code_review` gate was
unavailable and passed by policy with no verdict, the completed outcome line
says `completed without code review` and both the JSON outcome and `run inspect`
report `code_review_status="not_performed"`; a run with a code-review verdict
omits that notice and field. For a task-backed run, `run inspect` takes the
status from the run's published outcome on the host that dispatched it.

Stdout carries only Weft's own output in both formats. The engine's live
stream is mirrored on stderr, so redirect stderr to keep or hide it. Through
MCP, the same stream goes to the server's stderr and never into the protocol
channel.

Treat a successful run as execution evidence. Consult the task record for
completion and the recorded gate evaluations for verdicts. Review the diff
from the recorded base to the recorded head and rerun the relevant acceptance
checks independently before using the result or recording task completion.

Unconfirmed terminal delivery takes precedence over recovery and cancellation.
Recovery errors preserve their category even when they wrap cancellation. A
confirmed terminal report wins over later ordinary cancellation; independent
cleanup or output failures remain visible. Before terminal preparation, an
interruption submits no provider terminal report. After preparation, the shared
finalizer owns the sole frozen terminal operation.

## Provisioning an ad hoc issuer

You do not need this section to run the foreground recipe above.

The preferred host-only enrollment and provisioning flow is:

```sh
weft adhoc enroll --root <absolute-source-root> --json
weft adhoc issuer-context --plugin <provider-id> --root <absolute-source-root> --json
```

Enrollment accepts any absolute existing directory. It returns the closed object
`{version, source_root, issuer_id, issuer_epoch}` (version 1); epochs are opaque.
It initializes only the host journal and private issuer authority, without App,
plugin, credentials, provider, engine or task execution. This snapshot does not
provision trust; export supplies exact provider scope for the operator allowlist.
On the provider side, the provider keeps the allowlisted issuer records in a
write-restricted store that the provider's runtime reads but cannot write, and
provisions them from the exported issuer context. The provider must support verification-only
inspection and its full-scope read-only v2 contract before allowlisting. A bundled
runtime must already be installed in its matching cache. Export needs no inspect,
attach or effects call.

Healthy plain enrollment is a verified read-only no-op through teardown: no
writable fallback, renewal, checkpoint or journal-mode operation; unchanged main
journal/key/witness state, with only exact native WAL/SHM companion activity.
Keep persistent authority outside source and disposable runtime, using
`WEFT_ADHOC_AUTHORITY_ROOT` when needed. Overlap returns
`adhoc_reference_bootstrap_required`. Partial/inconsistent state refuses without
auto-repair.

If a writable issuer open reports `adhoc_issuer_journal_mode` and names a mode
other than `wal`, stop the daemons and workers using that source project and
back up its existing journal. Then run:

```sh
weft adhoc enable-wal --root <absolute-source-root>
```

The command opens the source project’s existing `.weft/daemon.db`, checks the store
maintenance fence under a SQLite reservation, and reports the observed mode as
`wal`. An already-WAL journal keeps its main file unchanged. If the store is held,
the command refuses after a bounded wait. Once it reports `wal`, retry the
original writable operation.

Partial/inconsistent enrollment returns `adhoc_enrollment_recovery_required` with
ENROLLING, PREPARED, or inconsistent witness and this taskless recovery command:

```sh
weft tasks dispatch --placement adhoc --root <absolute-source-root> --executor <engine> --prompt 'Recover ad hoc issuer enrollment'
```

Select an installed engine and intentional work for the prompt. Dispatch selects
the root's configured provider; there is no `--plugin` flag on this command. It
uses normal plugin, Git, credentials and engine prerequisites and runs real
work. Then rerun `weft adhoc enroll --root <absolute-source-root> --json` to verify
the recovered issuer and epoch without writes. No engine-free finalize is provided or planned as a follow-up. Enrollment never repairs unfinished state.
Authentic recoverable state follows the existing lazy activation rules; a
mismatched or damaged witness still fails closed and may require authentic
state recovery before dispatch can proceed.

`weft adhoc enroll --root <absolute-source-root> --rotate` durably requests drain.
Live grants, unconfirmed guards or unresolved single-use references return
`adhoc_reference_recovery_required`; the old epoch remains usable for existing
work and drain blocks new grants. Plain enrollment does not clear drain. After
normal recovery finishes, an explicit rotation generates a new epoch/key and
retains old history. Two successful `--rotate` calls are two rotations; re-export
after an uncertain result before requesting another. Output failure does not
undo a committed rotation. Re-export and re-provision each authorized provider
scope after rotation, retaining history for recovery.

The closed version 1 object contains `audience`, `provider_namespace`, `store_id`,
`provider_partition`, `source_root` and `issuer_context`. The inner context retains
its public wire `version`, `audience`, `clock_skew_ns` and exactly one `keys` entry.
That property name is the verifier key ID; its fields are `issuer_id`,
`issuer_epoch`, `audience`, `public_key` (base64 Ed25519 public bytes) and
`history_only`. It contains no signing key, seed, lease token or launch material.

Map the issuer, epoch, verifier key ID and public key to the provider's independently
provisioned trust record, bound to every scope coordinate. BEFORE committing the
input, compare provider identity and all returned scope coordinates with
infrastructure configuration using an independent operator view. The provider's
scope declaration is not infrastructure attestation. Terraform or another operator
provisioning workflow applies that input separately; export writes no provider trust.

Export changes no logical database, enrollment, key or witness state. Unfinished
PREPARED/ENROLLING witnesses refuse separate-recovery-required. Native SQLite may
manage only its own `-wal`/`-shm` companions beside the selected existing journal
and local store; never remove these manually. Reads use normal live WAL locking,
not immutable snapshots, checkpoints or a writable fallback. Other source files,
HOME runtime/auth/cache state and unrelated plugin components remain untouched.
JSON refusals are one safe error object on stderr with nonzero exit status and no
success stdout, including startup/teardown failures. Provider progress and private
startup diagnostics are suppressed.

After completed issuer rotation, re-export for each plugin/root/scope and
re-provision the new epoch, verifier key ID and public key with the complete scope.
Keep old verification material for authority-lifetime exact historical recovery,
using the provider's history-only role. Process restart alone changes launch trust,
not persistent issuer trust. The export is a point-in-time snapshot, not an admission
right or a promise that an epoch stays current until provisioning completes.

Full schema, refusal kinds and provider compatibility contract:
[ad hoc issuer provisioning](../../../docs/architecture/adhoc-issuer-context.md).

Executors are external processes that do work dispatched by Weft. A task-backed
executor receives the task context, description and acceptance criteria.

Skills (see `{{invoke "docs" "get" "topic" "plugin-authoring"}}`) are markdown
instructions synced into AI-client skill directories by `weft install`.

## Built-in Adapters

Live foreground ad hoc verification covers `claude` and `codex`. `pi` and
`opencode` have built-in adapters but are **not verified live**.

`internal/executor/adapters.go::BuiltinAdapterNames` lists the adapter names the
shipped host accepts. For the default executable on each surface, follow the
corresponding factory in `internal/executor/builtins/builtins.go::Register`.

Use `weft init add-executor <name>` to select an `enabled_executors` preset.
`internal/daemon/config_file.go::ExecutorPreset` defines which names are eligible
and which settings each preset supplies.

Only the foreground `claude` adapter can turn an engine's own request for a human
into an escalation: its stream parser is the one producer of an engine-requested
escalate event (`internal/executor/claude/parser.go`). The worker-surface adapters
run the engine through `internal/executor/cliexec`, whose terminal event for a
successful process is always `complete`. On the pool, therefore, a run reaches
`escalated` through a gate's rejection policy or a runner failure, never because
the engine asked. Read both factories in `builtins.go::Register` before relying on
engine-requested escalation for a placement.

Any other adapter name cannot run: the worker skips that executor when it loads
`daemon.yaml` (logged as `skipping executor: adapter not registered`) and carries
on without it, and `weft init add-executor` refuses the name.

## Custom adapters are not currently pluggable

The `internal/executor/stdio` package implements the protocol below over a
configured binary, but **the shipped host does not register it**: `adapter:
stdio` in `daemon.yaml` is skipped at load as an unregistered adapter. Go code can use `internal/executor/stdio/executor.go::NewFactory` with
`internal/executor/registry.go::ExecutorRegistry.RegisterAdapter` on its own
registry. For `daemon.yaml`, choose an adapter from
`internal/executor/adapters.go::BuiltinAdapterNames`.

## Executor JSON Protocol

Communication uses line-delimited JSON over stdin and stdout.

### Input (stdin)

The daemon writes a single execute request as one JSON line. The `quest`
field carries the hydrated execution context: a neutral `task` identity,
process state, context (knowledge plus a provider-owned `extra` map), neutral
`verification` commands, and `rendered_sections` — pre-rendered, provider-owned
prompt blocks that executors splice verbatim and never parse:

```json
{
  "action": "execute",
  "task_id": "12345",
  "quest": {
    "task": {
      "id": "12345",
      "title": "Train model with new hyperparameters",
      "description": "Run training script with lr=0.001, epochs=50",
      "status": "claimed",
      "priority": "high"
    },
    "context": {
      "extra": {
        "script": "train.py",
        "gpu_tier": "A100"
      }
    },
    "verification": [
      {"command": "python eval.py", "expected_exit_code": 0, "description": "validation loss below threshold"}
    ],
    "rendered_sections": ["## Acceptance Criteria\nLoss < 0.5 on validation set"]
  }
}
```

### Output (stdout)

The executor writes events as JSON lines. Each event has an `action` field:

#### Progress

Report incremental progress:

```json
{"action":"progress","task_id":"12345","percentage":25,"message":"Dataset loaded, beginning training"}
{"action":"progress","task_id":"12345","percentage":75,"message":"Epoch 40/50, loss=0.42"}
```

#### Complete

Signal successful completion:

```json
{"action":"complete","task_id":"12345","evidence":[{"type":"output","content":"Training complete. Final loss: 0.38. Model saved to s3://models/v2.0","source":"stdout"}]}
```

#### Failed

Signal failure:

```json
{"action":"failed","task_id":"12345","reason":"CUDA out of memory. Reduce batch size or use a larger GPU.","attempt_count":1}
```

#### Escalate

Request human intervention or a different executor:

```json
{"action":"escalate","task_id":"12345","question":"Ambiguous acceptance criteria — cannot determine target metric","options":["Proceed with F1","Block and ask"]}
```

### Protocol Rules

1. Each line must be a complete JSON object (no multi-line JSON)
2. The executor must eventually emit either `complete`, `failed`, or `escalate`
3. Multiple `progress` events are optional but recommended for long-running tasks
4. Stderr is captured for logging but not parsed as protocol events
5. Non-zero exit code without a `failed` event is treated as an unexpected crash
6. Every event carries `task_id`; the field names are fixed by the event structs in
   `internal/executor/protocol.go` (`percentage`/`message` for progress, `evidence`
   for complete, `reason` for failed, `question` for escalate) — an undeclared
   field is silently dropped by the host's decoder, so a misspelled field reads as
   a missing one

## Executor Profiles

Built-in profiles supply capability metadata for escalation routing. See
`internal/executor/builtins/builtins.go::DefaultRequiredExecutorConfigs` and
`internal/executor/builtins/builtins.go::DefaultOptionalExecutorConfigs` for
the profile data, including `strengths` and `cost_tier`.
`internal/executor/profile.go::ExecutorProfile` defines the supported metadata.
See the escalation policies in `{{invoke "docs" "get" "topic" "custom-workflows"}}`
for how to request a capability.

## daemon.yaml Configuration

In `.weft/daemon.yaml`, `dispatch_interval` sets the time between dispatch checks
and the top-level `max_concurrent` sets the global concurrency cap. Each explicit
`executors` entry can set its own `max_concurrent` cap. See
`internal/daemon/config.go::Config` and
`internal/daemon/config.go::ExecutorDefinition` for the configuration keys.

`internal/daemon/config.go::DefaultConfig` defines the daemon defaults, including
the default executor list. `internal/daemon/config_file.go::ExecutorPreset`
defines the settings for entries selected via `enabled_executors`.

This example explicitly sets a dispatch interval and global cap for one deployment.

```yaml
dispatch_interval: 45s
max_concurrent: 8
```

## Writing a Custom Executor

Custom executors are not currently pluggable: the daemon loads an executor only
when an adapter factory for it is compiled into the host (see "Custom adapters
are not currently pluggable" above). The protocol below is the one
`internal/executor/stdio` implements, and it is what an adapter built on that
package must speak. The built-in adapters do not use it: the adapters the host
registers in `internal/executor/builtins/builtins.go::Register` each drive their
engine through an engine-specific recipe, so do not model a custom executor on
their command lines or output.

To wrap a CLI tool with your own adapter:

1. Create a script or binary that reads JSON from stdin
2. Parse the task context (title, description, acceptance criteria)
3. Do the work (submit a job, run a pipeline, execute tests)
4. Write progress events to stdout as JSON lines
5. Write a final `complete` or `failed` event
6. Register an adapter factory for it with `RegisterAdapter` and wire it into
   the host registry (see `internal/executor/stdio` for a reference shape)

### Example: Shell Script Executor

```bash
#!/bin/bash
# Read task context from stdin
TASK=$(cat)
TASK_ID=$(echo "$TASK" | jq -r '.task_id')
SCRIPT=$(echo "$TASK" | jq -r '.quest.context.extra.script')

printf '{"action":"progress","task_id":"%s","percentage":10,"message":"Starting script"}\n' "$TASK_ID"

# Run the actual work
if python3 "$SCRIPT" 2>/dev/null; then
  printf '{"action":"complete","task_id":"%s","evidence":[{"type":"output","content":"Script completed successfully","source":"stdout"}]}\n' "$TASK_ID"
else
  printf '{"action":"failed","task_id":"%s","reason":"Script exited with non-zero status","attempt_count":1}\n' "$TASK_ID"
fi
```

## Troubleshooting

| Issue | Fix |
|-------|-----|
| "executor not found" | Verify the binary is on PATH or set `binary_path` to its absolute path in the executor definition |
| Executor hangs | Check the binary emits a terminal event (complete/failed/escalate) |
| Events not parsed | Ensure JSON is written as single lines to stdout, not stderr |
| Permission denied | Check binary is executable (`chmod +x`) |
| `unknown adapter "..."` | The config names an adapter the host does not register; select a name from `internal/executor/adapters.go::BuiltinAdapterNames` |

## Dispatch retry recovery

An uncertain pool submission retains its frozen admission key, Run, session,
timestamp and payload. Resend requires the provider's
`same-key-same-digest-retained-v1` attestation and the same durable dedup namespace.
Absent or false attestation, missing identity and a changed namespace hold without
resending. weft-local checks the expected namespace atomically before queue
acceptance. A later adapter validation rejection cannot erase earlier uncertainty.

A sealed enqueue rejection is terminal. A definite redispatch rejection restores
the same pending escalation and abandons its old session; after durable cleanup,
the same occurrence key admits a fresh run/session. Unknown outcomes retain both.
Pre-journal rows refuse automatic replay.

Receipt-capable providers retain atomic lifecycle/acceptance receipts. A fresh
host fence reads those receipts after a lost acknowledgement and settles the same
run without repeating the effect. Preparation uses exclusive provider ownership
and conditional release; published rejection cleanup abandons only its exact
session, while acceptance transfers it to the queued run. A missing/partial
receipt contract refuses before creating work; no legacy fallback is negotiated.

For legacy uncertainty, inconsistent/unavailable evidence or explicit operator
recovery, use `weft dispatch-recovery inspect|begin|complete` with the frozen
admission key and run ID. Each command records the operator actor and evidence in the journal.
Inspect appends audit only. Begin fences a recovery generation; complete requires
matching plan/effect identifiers and independently verified stopped clients,
drained provider requests and actual effect state. A local lock cannot establish
remote drain. Never revive an abandoned session or compensate accepted work.
Provider receipts recover automatically, including after task terminalization or
queue pruning. First acceptance validates current task policy in its writer;
matching historical acceptance is returned before today's policy checks. Receipts,
reservation tombstones and host intents are retained for the authority's lifetime;
no TTL or automatic compaction is implied. Coordinate compatible host/provider
rollout before enabling affected pool submissions.

## Local-only managed execution

Managed pool and ad hoc invocations tell the executor to commit locally and leave
integration to the coordinator/operator. The runner observes configured Git refs
before/after each turn under `configured_git_refs_v1`; it never pushes or supplies
remote write credentials. This is bounded detection, not process confinement. It
cannot detect metadata-only external APIs, hidden/unconfigured refs, or transient
changes restored before the postcheck. See
`core/executor/external_effect.go::DefaultExternalEffectCheckTimeout` and
`core/executor/external_effect.go::DefaultExternalEffectEndpointTimeout` for the
read-only check budgets per phase and per endpoint. For headless and daemon runs,
configure a noninteractive or pre-authenticated Git credential helper in system
or global Git configuration. The host uses that helper for private HTTPS reads.

`remote_baseline_authentication_failed` names the affected remote. Configure a
credential helper for that remote and verify noninteractive read access. For SSH,
configure an authorized key. `remote_baseline_unreadable` names other unreadable
remote advertisements and directs the operator to check access, reachability or
the observation budget as applicable.
When classified, the cause appears in the evidence as `ErrorClass`, in escalation
metadata as `external_effect_error_class`, and in the diagnostic and ad hoc CLI
output as `error_class=` with one of `deadline`, `invalid_advertisement`,
`authentication`, `network`, `redirect_refused`, `redirect_policy_unavailable`,
or `output_limit`.

Successful reads still allow the helper to store credentials. For proven
chains of named or absolute-path helpers with ordinary arguments, the
observer blocks erase on rejection. A selected inline `!` helper or an
argument that can depend on shell launcher state, such as `$0`, keeps the
entire read on stock Git to preserve its behavior. Stock Git may request
erase on rejection. The same fallback applies when the credential context
cannot be proven. Prefer a named or absolute-path helper with ordinary
arguments for erase prevention.

Apple Git may load a bundled Xcode or Command Line Tools configuration before
system and global files. When the observer can identify that layer from the
Git installation in use, it preserves the bundled helper order ahead of the
operator's helpers, including any later empty helper resets. An unrecognized
configuration origin or unproven bundled credential setting uses stock Git.

`EXTERNAL_EFFECT_VIOLATION` and `EXTERNAL_EFFECT_CHECK_UNAVAILABLE` select an
inspection escalation before dependent work. `EXTERNAL_EFFECT_RECOVERY_REQUIRED`
submits no fallback report and retains uncertain evidence. Ad hoc output names
`retained_branch` and `retained_worktree` even without a validated result. Inspect
those locations and the external destination before authorizing recovery; pending
evidence cannot be automatically resumed or pruned. Normal passing delivery still
returns a retained local branch after worktree cleanup.

Foreground dispatch supports `--output-format json` for one final stdout
object. Ad hoc refusal diagnostics include a reason, cause, and next step.
Plugin refusals carry the public provider fields the host received. If dispatch
retains a task binding, its outcome includes the binding ID and audited recovery
command.
