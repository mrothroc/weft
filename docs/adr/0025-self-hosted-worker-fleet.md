# ADR 0025 — Self-hosted worker fleet over SSH

- **Status:** Accepted 2026-12-05 by operator decision KB `e740dff9-5aa6-4894-a5e4-90b16882ccf7`. KB `d7fe8974-bed1-4d3c-b719-50f575f07d9b` rules
  that core launches fleet workers over SSH, addressing the inbound
  Gatekeeper blocker recorded in KB `41c5e0a7-1ef4-4486-8bb2-f7bd90deb9f7`.
  The fleet result-ref push exception (KB `d84d0e5e-43e8-4fe3-b2b0-82d10db73cb6`)
  and Linux host-identity fallback (KB `8d1dcf9c-8261-4621-95c3-20a715aaeb01`)
  are ratified. KB `62c16ebe-8e74-495b-a034-9fe445361479` decides the pilot's
  account, Git topology and macOS installation.
- **Date:** 2026-12-04
- **Decider:** operator rulings cited below. Drafted by the documentation lane.
- **Related:** [ADR 0019, Amendment 1](0019-execution-model-and-placement.md#amendment-1--a-self-hosted-fleet-placement-and-a-new-order),
  [ADR 0020](0020-run-identity-and-dispatch-placement.md),
  [ADR 0021](0021-run-event-log-and-resume.md)
- **Source snapshot:** `a262edcde`, based on `554390d0f`. Context describes this checkout.

## Context

ADR 0019 delegates the OSS fleet design to this record. KB
`c291c274-d807-4668-8a17-04455a600275` establishes operator-owned fleet
placement. KBs `ed9d85ee`, `fbdf46d7` and `41c5e0a7` put the hosted pilot
first after the operator observed Gatekeeper blocking inbound connections to
unsigned weft binaries. KB `d7fe8974` replaces weft-hosted HTTPS with sshd on
the worker. First-exec checks still need a separate startup budget (KB `1ac00c59`).

KB `d02a9ca3-257c-4756-983d-6f72838e582b` assigns workers, dispatch and
lease authority to core. KB `82b8622c-7857-45ed-9fee-7620e16382eb` requires
one guarded workflow path. KB `3cb60c28-f994-466f-8eeb-7e93cdd3767b` puts
daemon persistence in one bounded context. KB
`246e9e3b-abb3-43cf-a813-e56d97809a62` makes a worker credential explicit
remote intent for the existing provider path.

- **Queue and authority.** `tools/lint-table-ownership/main.go:contexts`
  assigns `task_queue` to weft-local's `.weft/sdlc.db`.
  `plugins/weft-local/internal/storage/sqlite/schema.go:schema` defines it,
  and `plugins/weft-local/internal/storage/sqlite/queue_acquisition.go:SQLiteTaskLeaser.admissionCandidateSQL`
  excludes unresolved process holds. Ad hoc uses host authority in
  `.weft/daemon.db` through `internal/daemon/dispatch/dispatch.go:PreparedDispatch.Submit`.
- **Worker composition.** `internal/cli/daemon_worker.go:runWorkerMode`
  composes the shared loop after plugin loading and backend selection.
  `internal/cli/daemon_worker.go:buildWorkerBackend` routes through a
  daemon plugin and enforces the trusted-provider credential rule.
- **Local subprocesses.** `core/execproc/execproc_unix.go:configureCommandContext`
  configures local process groups and cancellation.
  `internal/plugin/transport_stdio.go:StdioTransport.startAdmittedLocked`
  uses local stdio pipes and
  `internal/plugin/transport_stdio_process_unix.go:prepareStdioProcess`
  adds a process group and a host-local lifetime FD.
- **Process evidence.** `core/execproc/process_observer.go:startObserved`
  records launch intent before starting the child.
  `internal/procidentity/execution_probe.go:ExecutionProbe.Census` samples
  the calling host's native process view.
  `internal/procidentity/process_host.go:processHostIdentityFromSources`
  derives origin from machine, boot and census view.

## Decision

### 1. Core owns the default pool in `.weft/daemon.db`

Local and SSH workers use the same core pool and guarded runner. Freeze
the local, fleet or hosted target at admission. Select the fleet with
`--pool-target fleet` on CLI dispatch or `pool_target: fleet` on MCP.
An explicit project default can select it for ordinary and scheduler
dispatch. Keep omitted-placement behavior, pinned provider selection
and foreground ad hoc authority. An explicit taskless pool prompt can
run with core-only admission and reporting.

Use the canonical project's `.weft/daemon.db` independently of `WEFT_DB`.
Register proposed `internal/daemon/poolstore` tables in
`tools/lint-table-ownership/main.go:contexts`.

| Core tables | Authority |
| --- | --- |
| `pool_runs`, `pool_grants`, `pool_operations` | Queue, frozen admission, exact grant, effect intents and receipts. |
| `pool_workers`, `_pool_meta` | Worker binding, session instance, liveness, capacity, schema and cutover/authority epochs. |
| `pool_fleet_enrollments` | Committed SSH enrollment, revision and state. |
| `pool_process_holds`, `pool_process_launches`, `pool_process_recovery_operations`, `pool_external_effect_pre_entry_decisions` | Process and entry evidence, capacity debt and audited recovery. |

Enrollment lives in the pool store so every acquire, renew and effect admission
can check its revision and state atomically with the grant in one pool-writer
transaction. A separate store would break that single-writer fence.

Reuse dispatch occurrence keys. Require plugin reservation before core
acceptance and exact plugin adoption before eligibility. Version the
transfer contract and reconcile by admission key and receipt.

**Drain before cutover.** The proposed offline
`weft worker migrate-pool --root <absolute-project-root>` refuses pending
or leased rows, including expired leases, and unresolved ownership, effects
or recovery debt. Report the selected store and safe row references. Drain on
the compatible release or use audited disposition for demonstrably unowned
obsolete rows. Archive identity-less rows with identity fields unfilled.
Running that work requires a new dispatch (KB `dacfa35f`).

Pin and back up both stores, prove writers and workers drained, and apply
maintenance intent and owner fences. Block admission under durable cutover
intent until both stores agree. Retire the plugin queue and lease tables
while preserving task data, retained work and historical receipt lookup.
Resume or restore both backups before new admissions. After that, recover
forward. Older schemas first reach the compatible baseline.

### 2. Workers connect over coordinator-launched SSH

The proposed foreground `weft worker fleet --config <file>` coordinator
dials enrolled workers via macOS Remote Login or Linux sshd. The coordinator
uses outbound SSH, with inbound SSH needed only if it also serves Git over SSH.
Core supplies no fleet network listener. An operator may supervise the
foreground coordinator with launchd or systemd.

sshd runs the enrolled key's fixed command. It launches the installed weft
binary by pinned absolute path with a local profile and the proposed internal
`weft worker ssh-peer` entry point. Start headless without a PTY. Use a
bounded startup phase for first-exec checks before lease timing begins.

Split worker composition at `runWorkerMode`'s backend selection. The
supervisor runs the shared loop and directly owns engine, gate and Git
children. The poller alone reads and writes SSH frames. Private local pipes
carry lifecycle, lease and reporting calls and bind poller lifetime to the
supervisor. SSH carries stdin, stdout and stderr. The extra lifetime FD
does not cross SSH.

The remote poller sends stdio init and the coordinator replies. At
`worker_register`, check the expected build and negotiated contract, worker
profile, native origin, capacity and engines before granting work. The version
check establishes compatibility. Trust comes from the installation and SSH pin.

Use `core/plugin/transport/frame.go:Reader.ReadFrame` and
`core/plugin/transport/frame.go:Writer.WriteFrame` for bounded newline
JSON. The remote peer sends correlated requests on its stdout and reads
replies from its stdin. The coordinator dispatches only the fleet worker
method set. The existing
`internal/plugin/transport_stdio.go:StdioTransport.readLoop` consumes
plugin replies and progress, so this direction requires a request-side
adapter. Diagnostics use redacted stderr.

Reuse strict-json-v1 daemonproto decoding at both ends (KB `ee306352`). Carry
registration, lease, renewal, decline, progress, terminal reports and
the runner's scoped effects and evidence. Require the authenticated
session and exact acquisition for every effect. Exact retries can retrieve
receipts without repeating effects or extending a grant again. Keep renewal
and launch evidence independent of long gate or artifact calls. Fleet leases
omit provider task tokens. Refuse missing required contracts before leasing.
Hosted transport stays provider-specific.

### 3. Enroll hosts and restrict SSH keys

Use coordinator-owned configuration outside worktrees. Map worker ID to
project, endpoint, login account, build/profile, host-key pin and dedicated
client key. Enroll native scope before granting. Tasks cannot select endpoints
or supply commands.

Invoke system OpenSSH with controlled argv and config. Use
`StrictHostKeyChecking=yes` and out-of-band verified `known_hosts`.
Refuse unknown or changed keys. Disable inherited proxies, connection
sharing, PTY, interactive auth and forwarding. Restrict the worker's
authorized key to the fixed command without PTY, forwarding or user SSH
startup hooks. Use a private coordinator key or explicit local agent.
Keep secrets out of fleet frames, argv, logs and SSH environment forwarding.
Use worker-local headless engine and Git auth (KB `6cd2cb58`). Keep dev's
Keychain locked and its Linux gate's runtime separate (KB `d4c40123`).

Rotate by verifying the successor key on a preflight channel without
leasing, switching future launches and retiring the old key. Existing work
can drain on its channel. To revoke, fence the core worker binding, close
active channels and remove the SSH key. Key removal alone does not fence an
established channel.

KB `246e9e3b` still applies to the provider-backed path. The explicit SSH
peer neither loads nor receives `WEFT_WORKER_CREDENTIAL`. If it finds the
variable locally it refuses with a wrong-mode error. Failed SSH trust,
revocation or an incorrect binding never falls back to local polling.
The trusted hosted-provider check remains in the provider path.

### 4. Fetch a Git base and return a result branch

Freeze repository, source remote/ref, base object ID and result remote at
admission. The worker fetches into its own cache with worker-local Git auth
and verifies base reachability before provisioning the lease worktree. Use
a shared Git remote or an independently served coordinator-hosted bare repo.
SSH Git hosting on the coordinator needs its own sshd access and Git
principal. Publish a missing base through the normal source path before
dispatch. Dispatch itself never pushes the base.

Under KB `d84d0e5e`, the worker pushes one create-only
`refs/heads/weft/results/<run>/attempt-<N>-g<G>` ref after required workflow
and gate acknowledgments. Forbid main and all other source refs, force and
deletion. Require base ancestry and remote enforcement of create-only
result refs. The coordinator uses read-only Git access to verify the ref,
head and base, then rechecks the grant before accepting Complete. Reconcile
an ambiguous push by exact ref and head. Integration requires the accepted
terminal receipt and remains the coordinator's action.

Bound fetch, push and verification by configured timeouts and retries within
the lease, with independent renewal. A definite transfer failure while
authority holds selects one typed infrastructure failure. Partial
provisioning admits no engine. Use the same core disposition and prune path
on the worker for disposable, settled worktrees with required clearance and
drain. Retain pushed results independently and keep unconfirmed or held
workspace/checkpoint evidence.

### 5. Session loss, lease expiry and drain

On the coordinator's suspend-inclusive monotonic clock, sample remaining
validity after committing a grant or renewal. The worker sets its deadline
from its own pre-request elapsed sample, plus that duration minus the safety
margin. This includes time in the local relay. Default TTL is 90 seconds
with 30-second renewal cadence. Require bootstrap renewal and task
ownership before execution. Use `core/timefmt/timefmt.go:Format` for
compared SQLite wall timestamps.

Keepalives detect failure without extending the lease. EOF, poller death,
refusal, signal or expiry closes the local effect gate and starts native
group cancellation and drain. Use a local watchdog, and check expiry on wake
before using acknowledgments or starting effects. A partition can delay EOF.
SIGHUP and SSH exit supply no drain proof. Avoid `nohup` and `setsid`.

On disconnect fence new renewals and writes from the old session. A drop is
never drain proof. A new
connection uses the same enrolled worker, a new session instance and bounded
jittered backoff. It cannot revive the disconnected grant. Already committed
terminal receipts remain subject to exact reconciliation. Regrant requires
expiry or verified early release plus process and effect settlement.
Reacquisition advances generation and attempt. Intentional redispatch
creates a new run. Coordinator restart takes an exclusive authority lock,
rotates the persisted epoch and fences old sessions. Before regrant, wait
at least the persisted maximum old TTL from restart unless early release
and drain are proved. Unresolved holds survive the wait.

#### Native process evidence

Before launch, record intent on the coordinator and a worker-local witness
for the exact run, attempt, generation and launch nonce. The supervisor
survives a failed poller, joins its direct children and can seal evidence
locally. Recover through the same pinned host in authenticated recovery-only
mode. Reconcile origin, boot and PID view, verified PID/birth/group,
retained launch facts and hold revision.
`core/execproc/process_recovery.go:RecoverProcessEvidence` requires
eligible durable joined or not-started facts and complete native evidence
for a census recovery. A local SSH wait, remote PID alone, reboot or
incomplete ledger supplies no such proof.

Keep unknown process debt in the core pool without expiry. It holds
capacity and prevents unsafe regrant or workspace reuse. Route core holds
through the audited, reasoned and revision-fenced `weft worker release-hold`
contract. The existing entry and store operation are
`internal/cli/worker_release_hold.go:runWorkerReleaseHold` and
`plugins/weft-local/internal/storage/sqlite/queue_process_hold_release.go:txStore.ReleaseProcessHold`.
An audited release waives capacity debt and leaves death and cleanup
unproven.

KB `1c2a575d` addresses an SSH login's fork-without-exec `sshd-session`
ancestor in the independent M0 project census. Preserve its verified
exec'd ancestry requirement and descendant checks. The current
`internal/daemon/maintenance/internal/projectcensus/project_census.go:classifyProjectTableContext`
refuses incoherent same-user rows. Do not exempt a row by sshd name, UID or
channel membership. This maintenance check does not replace per-execution
drain evidence.

#### Execution platforms

Fleet coordination and execution are Linux and macOS only (KB `b16ee104`,
[ADR 0024](0024-stage-artifacts-unix-only.md)). Refuse Windows with an
actionable platform error. Windows OpenSSH does not supply the native
execution and drain guarantees this release requires.

On Linux use the first valid stable source in the order
`/etc/machine-id`, `/var/lib/dbus/machine-id`, then an operator-provisioned
file (KB `8d1dcf9c`). Name all three in the refusal if none is valid.
Keep separate boot and PID-view checks. Scope changes require re-enrollment
and leave existing holds intact.
See [Linux host identity provisioning](../architecture/worker-lease-lifecycle.md#linux-host-identity-provisioning).

### 6. Preserve plugin policy and the shared runner

The task owner retains state, completion locks, prerequisites, workflow
and start-state policy, gate implementations and domain artifacts. Preserve
active workflow selection under [ADR 0009](0009-active-project-workflow-dispatch.md)
and plugin mapping under [ADR 0015](0015-plugin-owns-status-to-state-mapping.md).
Use the same runner, finalizer, required acknowledgments and gate refusal
rules as local placement.

The task owner takes or reclaims the exact task lock before a core grant
becomes executable. Core records the effect intent. The task owner checks
its lock and the authority witness and commits its effect with an exact
receipt. Core settles against that receipt and holds a successor while an
admitted effect is uncertain. Confirm terminal outcome after both task and
core settlement. Core-only effects can commit wholly in the daemon store.

Run workspace-dependent gates with compatible worker-local providers and
the live root verifier where required. The coordinator keeps access to
task storage. Cross-host evidence uses bounded declared contracts. SSH
authentication grants no plugin ownership or gate credentials.

### Conflicts with Accepted records

**ADR 0019, Amendment 1.**

> The queue and lease authority move into core, out of the SDLC plugin.
>
> A worker's remote intent is refused only when no OSS control plane is configured.

For the OSS fleet, explicit enrollment and SSH authentication supply remote
intent. Credential-driven intent still requires the trusted provider path.
The amendment's order table describes "an OSS control plane that workers
reach over the network". Under KB `d7fe8974` the direction reverses: the
coordinator reaches enrolled workers over SSH, and no weft process listens.

**ADR 0020, Decision 2.** The original pool row says:

> Submit to the selected provider's local queue or remote registered-worker control plane. The provider owns routing and capacity. Remote transport is plugin-supplied; core has no remote fleet client.

The narrow amendment under KB `d7fe8974` is:

> Submit local and self-hosted SSH runs to the core-owned default pool.
> Core owns the queue, lease authority and capacity for those placements.
> For SSH only, core launches an enrolled worker through OpenSSH and
> exchanges the existing framed stdio protocol on that channel. Hosted
> queue routing, capacity and remote transport remain provider-supplied.
> Core exposes no fleet network listener.

**ADR 0020 result delivery and ADR 0021 result retention (ratified, KB `d84d0e5e`).**

> The run never pushes it or integrates it into the source checkout; integration/PR/merge remains with the coordinator/operator.
>
> The result branch survives worktree cleanup and remains the named local delivery; the run never pushes it to a remote.

Both ADRs carry the fleet-only push exception. Fleet runs push the single
create-only result ref in § 4. Local and ad hoc delivery retain local
branches and the coordinator integrates in all placements.

**[Plugin-equivalence matrix](../plugin-equivalence.md#capability-ownership-boundaries).**
The core daemon store takes the default pool and worker authority. The
core fleet-client entry gains only the SSH launcher and framed worker
exchange. Service-backed placement and its client remain plugin-supplied.

### Decided pilot choices

The operator decided both pilot choices in KB `62c16ebe`. They take effect
with this record.

- **Dev account, with Git served from the coordinator.** Worker hosts run
  weft under the existing dev account rather than a dedicated restricted
  login. Engines therefore run with everything that account can reach:
  its files, its Git and engine credentials, and the Docker resources of
  the Linux gate on dev (KB `995f26fe`). The operator accepts that access.
  The design's restrictions still apply. The coordinator's key for each
  worker is restricted to the fixed command, with no PTY, forwarding or
  user SSH startup hooks. Host keys are pinned with strict checking. No
  secrets travel in fleet frames, argv, environment or logs. Dev's
  Keychain stays locked and the worker keeps its own runtime directory,
  apart from the Linux gate's run directories (KB `d4c40123`). Because Git
  is served from the coordinator, the coordinator host also needs inbound
  SSH for Git, with its own pinned host key and a Git-only principal for the
  worker (§ 4). That principal is separate from the fleet launch key.
- **Preinstalled local build, gated by a first-exec preflight.** The macOS
  pilot uses a locally built weft binary installed on the worker host
  without a quarantine attribute, instead of waiting for signed or
  notarized artifacts. The worker refuses to start unless the first-exec
  preflight passes under normal OS policy within its startup budget
  (§ 2, KB `1ac00c59`). No trust check is bypassed.

## Consequences

An operator can add workers without a hosted service or shared filesystem.
The coordinator owns launch and reconnect, while worker hosts own native
process proof and workspace cleanup. A lost host can leave a hold after
lease expiry. Hosted and OSS execution can use the same worker binary with
different explicitly selected backends.

### Effect on release tasks

- **Control plane:** Replace the listener with the SSH launcher and stdio adapter.
- **Registration:** Replace application credential enrollment with SSH host and key enrollment.
- **Git workspace delivery:** Retain the transfer, result and cleanup contract with independent Git authentication.
- **Fleet integration:** Use real SSH sessions and retain the supervisor-backed regrant and host-loss cases.
- **Core pool:** Retain the drained cutover and move holds, audited release and shared pruning with pool authority.
- **Linux host identity:** Keep the ratified fallback and verify origin on the native SSH worker.
- **Integrate then verify:** Keep the plugin workflow and the shared core pool and prune path (KB `942be790`).

## Alternatives

- **Worker dials the coordinator.** This puts sshd and worker-held access
  keys on the coordinator side and requires a separate worker launch
  schedule or service.
- **Core HTTPS, bundled-plugin HTTPS or a plugin-owned network wire.** All
  require a weft process to accept connections and encounter the blocker
  in KB `41c5e0a7`.
- **SSH port forwarding to a weft service.** This retains a weft listener
  and adds another network lifecycle.
- **Go SSH library.** System OpenSSH supplies the host-key, key and agent
  integration already administered by the operator.
- **TOFU, a shared fleet key or an application bearer.** TOFU lets the
  first peer choose trust. A shared key enlarges the revocation scope.
  An application bearer duplicates SSH authentication.
- **Live queue import or transport loss as drain.** The former transfers
  unsettled authority across stores. The latter can regrant while remote
  work or effects survive.
