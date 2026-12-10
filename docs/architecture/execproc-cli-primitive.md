# core/execproc and the shared CLI executor primitive

Status: shipped in R3 A1 (`r3/a1-execproc`). This is the foundation layer for
the R3 DRY consolidation of weft's subprocess-execution paths.

## Layering

```
internal/executor/{codex,opencode,claude}   engine adapters (arg shape, prompt build)
internal/cli/opencodeadapter                 |        [A2-A4: converge onto cliexec]
                  |                          |
                  v                          v
internal/executor/cliexec        shared CLI primitive (events, evidence, token)
                  |
                  v
core/execproc                    neutral subprocess runner (spawn, capture, classify)
```

- **`core/execproc`** — domain-neutral subprocess
  runner in the `core` module. It and its shared internal text helper depend
  only on the standard library. `Run(ctx, Spec) Result`. Spec carries binary,
  args, stdin reader, cwd, timeout, `WaitDelay`, env overlay entries
  (`KEY=VALUE` appended after `os.Environ()`), per-stream bounded capture
  (`MaxCaptureBytes`, prefix kept, overflow discarded and flagged), and
  optional live tee writers. Result classifies the outcome as
  `Success | ExitError | Timeout | Cancelled | StartError`, with captured
  streams and duration populated for every class where the process started.
- **`internal/executor/cliexec`** — the shared CLI primitive implementing
  `iexecutor.Executor`. Owns everything execproc must not know about:
  config→Spec mapping (stdin-JSON vs trailing-positional prompt),
  `WEFT_TASK_TOKEN` injection, evidence assembly
  (stdout→`EvidenceTypeOutput`, stderr→`EvidenceTypeLogs`), terminal events,
  and the 250 ms ring-buffer progress pump with verbosity-routed terminal
  mirrors. `internal/cli/cliexec` remains as a deprecated type-alias shim.

## Classification semantics (load-bearing)

For a positive `Spec.Timeout`, an unset `Spec.TimeoutSource` uses the real
`context.WithTimeout` deadline unless the context carries `WithTimeoutSource`.
An injected source receives that duration and returns a channel whose receive
expires the timeout. It replaces the clock, while keeping the same deadline
error, classification and process-group teardown. The source must return
promptly and owns any timer resources it allocates; a nil channel never
expires. A non-positive timeout ignores the source. Parent cancellation
retains precedence and its original cause.

`WithTimeoutSource` scopes deterministic execution timers to one context, including
`executor.ExecutionAttemptContext` and standalone adapter invocations. An explicit
`Spec.TimeoutSource` takes precedence. `TimeoutContext` shares the expiry/error
implementation between attempt and process scopes. `DeadlineContext` is its form
for an absolute deadline, which it keeps exactly when no source applies. Adapter
packages build every timeout or deadline through these two functions and never
call `context.WithTimeout` or `context.WithDeadline` directly.
`TestAdapterProcessTimeoutSources` enforces this. With an injected source,
`cliexec` keeps launch preparation on its independent metadata budget and does not
subtract launch wall time from the injected execution duration. Without injection,
the existing wall-clock budgets and deadline semantics are unchanged.

`execproc.Run` checks context state **before** `*exec.ExitError`: a
context-driven kill surfaces as an `ExitError` with code −1 (verified on
darwin), so exit-error-first classification would shadow `Timeout` and
`Cancelled`. Precedence on a wait error:

1. derived `Spec.Timeout` deadline fired while the parent ctx was still
   live → `Timeout`;
2. parent ctx done → `Cancelled`;
3. `exec.ErrWaitDelay` → `Success` with `Result.Err = exec.ErrWaitDelay`
   (per os/exec semantics this only replaces a *nil* wait error: the process
   itself exited 0, but `WaitDelay` cut off the post-exit I/O drain — e.g. a
   leaked grandchild holding the pipe open);
4. `*exec.ExitError` → `ExitError` with the real exit code;
5. any other wait error → `ExitError` with code −1.

`StartError` is the coarse class for a `StartObserved` error. With an observer
installed, a typed `ProcessObservationError` can mean `cmd.Start` succeeded and
Capture or Started then failed; inspect `Result.Err` before deciding whether a
retry is safe. `StartError` alone proves neither no child effects nor drain.

A failed `cmd.Start` produces `StartFailureError` only after launch registration
and the final NotStarted receipt have both been acknowledged. Its original cause
remains available through `errors.Is`/`errors.As`. `Proof` returns a copy of the
frozen positive absence evidence; constructing the diagnostic type or changing
its public evidence copy cannot manufacture that proof. A registration or receipt
failure remains outside this contract, as does a failure after the child starts.

The optional trusted `ProcessFailureCollector` carries this cause through the
same bounded, cancellation-independent completion route used for observation
failures. This matters when launch-local cancellation suppresses the CLI pump's
terminal event while the outer run and lease remain live. Ordinary parent
cancellation still suppresses events and retains its existing outcome. Adapters
also preserve the typed cause on failure events when event delivery is possible.

The executor matches proof to the invocation and registered launch nonce after
the drain barrier. A successful engine, earlier effects, output, ambiguous launch
targets or uncertain drain prevents the special first-launch disposition.
The domain-neutral [runtime classifier](../../core/runfailure/classify.go)
inspects the complete wrapped/joined cause tree and keeps classification separate
from settlement. Unknown causes do not become transient through diagnostic text.

`cliexec` maps Result to the executor event protocol: `Success` (including
the `ErrWaitDelay` case) → `CompleteEvent` with evidence; `ExitError` /
`StartError` / adapter `Timeout` → `FailedEvent`. Parent-context cancellation
closes the event channel with **no terminal event**; a `Cancelled` result with a
still-live parent emits `FailedEvent`. Timeout/cancellation evidence retains the
partial captured streams when a failure event is emitted.

## Capture completion

`Result.StderrComplete` is additive, default-false evidence that the stderr
copier observed actual EOF and successfully delivered bytes to its sinks before
the result returned. It is independent of exit status, cancellation, WaitDelay,
byte truncation and process drain. A normal nonzero exit can retain an incomplete
prefix without an `ErrWaitDelay`; neither that error's absence nor a below-limit
capture establishes EOF. A byte-overflowed stream can still reach EOF.

`Capture`, constructed by `NewCapture(maxBytes, tee)`, is the single bounded
stderr capture used by `Run` and available to callers owning plain commands.
It implements `io.Writer` and `io.ReaderFrom`; `Complete` requires the latter's
EOF witness and successful sink delivery. Manual writes, bypassed copies,
read/write failures and forced pipe closure leave completion unknown. It has no
command, process-group, cancellation, signal or WaitDelay policy. A fresh helper
belongs to one stream; read text/truncation after joining its copier. Its atomic
completion receipt can be inspected while copying.

Existing `Run` classification, partial-output fields, tee ordering and lifecycle
contracts remain unchanged. Diagnostic consumers requiring whole-input sanitation
withhold the entire excerpt when completion is false or byte capture overflowed;
they retain real exit status and their existing verdict/cacheability rules.
Positive EOF never proves descendant termination or grants execution authority.

## Security boundary

The `WEFT_TASK_TOKEN` name and value exist only in `internal/`:
`cliexec` translates `quest.Credentials.TaskToken` into a generic env
overlay entry. `core/execproc` never learns credential semantics, and the
token is never logged (invocation logging records binary/args/cwd/prompt
length/verbosity only). An empty token leaves the inherited environment
untouched, so dev workflows that export `WEFT_TASK_TOKEN` manually keep
working; a lease token overrides any inherited copy (append-after-environ,
last entry wins).

## Observed launches and the process census

`StartObserved` and `WaitObserved` add process-tree evidence to a run: the
leader's identity, residual descendants still requiring proof, and whether an
independent scoped drain was established after join. Evidence that claims a
drain must be true. The host-side probe lives in `internal/procidentity`, and it follows one rule
throughout: **it never presumes a process is dead from an error code.**

Automatic census-based reap release, like raw/unobserved waiting, emits no
`Finished` callback or `Joined` receipt, claims no drain and resolves no recovery
latch. Cancellation stops periodic polling; if a later bare wait reaps the leader,
an optional host single-PID absence capability reclaims an unclaimed entry at a
bounded rate. Absence is the POSIX no-such-process proof only: an unreaped zombie
still holds its PID and keeps the entry, a probe error is never absence, and a
joining command stays for `WaitObserved`'s fresh post-join proof.

### Final facts and retained proof

`ProcessObserver.Finished` receives immutable `ProcessFinishFacts` through its
callback context. The class is `none`, `snapshot_unavailable` or `sticky`, with
the accumulated outage count; consumers never classify eligibility by parsing
`ProcessEvidence.Reason`. NotStarted has no observation gap and carries none/zero.
Uncertain launch cleanup carries sticky history even when its group becomes empty.
The existing BeforeStart/Started/Finished boundaries remain the observation API;
periodic samples perform no persistence callback.

`RecoverProcessEvidence` interprets one supplied complete native census against
joined final evidence and typed history. It does not sample, signal, wait or
resume an engine. It applies the existing absence and parent-chain rules to a
copy: present mismatches stay sticky, a live original-group member obstructs proof,
and a retained zombie descendant remains an obligation until absence. The leader
anchor and outage provenance survive. Returned slices and diagnostic pointers
belong to the caller; changing them cannot alter the frozen input. This scoped
proof is not containment and grants no task, workspace or checkpoint effects.

Recovery is acquire-free with respect to execution leases: it grants no right
to run work. The provider's begin/finish census admission is nevertheless durable.
Without pre-sample intent, an observer could see a sticky anomaly, crash before
reporting it, and let a later clean census erase that observation. A pending begin
therefore survives interrupted sampling and cannot expire or admit a replacement
sample. This custody rule is separate from the pure core interpreter and from the
operator's explicit waiver of unproven capacity.

The native host identity binds machine identity and the actual process-table view,
then binds boot identity to that scope. Linux uses the boot ID and matches its PID
namespace link to PID 1's. If PID 1's link is permission-denied, Linux requires one
`NStgid` entry in `/proc/self/status` matching `Tgid` and the caller's PID, plus
mountinfo proof of an unrestricted proc mount with native evidence paths. Both
paths use the same self namespace link in the identity. Darwin binds its native
machine identity and kernel-wide view to the boot session UUID from
`kern.bootsessionuuid`. Host origins require exact agreement on the derivation
version, scope and boot digests. A retained Darwin origin from the boot-time
derivation is unverifiable with the new derivation. Missing or mixed evidence
refuses identity, incompatible derivation versions refuse recovery before the
table can supply absence proof, and successful identity supplies no proof about
individual process rows. A provider observing a remote engine must authenticate
that engine host for census recovery.

### Adaptive shared observation

The immediate census hotfix uses one native periodic sampler per host process,
started by the first observed command and stopped when the last subscription ends.
Each tick acquires one complete system table for all observers. Each observer's
scope is independently projected and checked from that same immutable snapshot;
a scoped result or absence verdict is never borrowed from another observer.

Sampling uses 5 ms for the first second after launch and for one second after an
accepted owned-set change: adding or retiring an exact PID/birth identity. Metadata
changes without membership changes do not reset this window. Sample failures and
identity anomalies also restart the fast window. Stable observation uses 100 ms;
the shared sampler uses the fastest cadence any active observer requires. There
is no gradual backoff ladder. Native birth values are validated and compared raw;
only in-scope identities are formatted, using the existing canonical birth strings.
Unscoped callers and single-PID capture retain their existing output contracts.

Cancellation fences queued and in-flight results, which cannot retire identities
after observation stops. Independent delivery prevents a slow observer from
blocking others. Each subscriber keeps only the newest pending frame, with
monotonic delivery sequences. A superseded pending frame is treated as never
sampled by that subscriber: it contributes no validation, ownership, failure
history or evidence. An in-flight projection is allowed to finish. A slow
subscriber therefore samples less often; an intermediate-only child can be missed
exactly as with slower sampling under the accepted adaptive-window decision.
Load can stretch that subscriber's effective interval beyond the nominal cadence.
Backlog alone neither fences a subscription nor records uncertainty. Censuses
actually sampled still fail closed on incomplete or unverifiable evidence.
Fence and stale-result events use bounded evidence without per-tick logging.
Late acquisitions returning after final evidence also receive a first-occurrence
log outside acquisition and subscriber shutdown.

Initial launch evidence and post-join cleanup still request their own **fresh**
complete censuses. A shared pre-join snapshot cannot prove post-join drain. The
existing two-second cleanup budget, 5 ms survivor/retry delays, outage recovery
rules and instance-bound signalling are unchanged. These explicit proof requests
are separate from the single periodic read per tick.

### Accepted detection window

The operator's adaptive-sampling decision accepts the wider discovery window on
both Darwin and Linux. Before the hotfix, requests were nominally 5 ms apart per
command. They are now 5 ms apart in the fast windows above and up to 100 ms apart
while stable; another fast observer can shorten that interval. Darwin samples the
full kernel process table; Linux enumerates `/proc` and then reads individual stat
rows, retaining its non-atomic enumeration/parent-chain races. Neither cadence is
a hard real-time bound: startup capture, scan overruns, scheduling and classified
whole-table outages can leave longer gaps.

A child can detach and lose its parent-chain link by reparenting entirely between
samples, including in a stable 100 ms gap, and remain undetected. A child born and
reaped entirely between samples was never guaranteed to be seen. A sudden unseen
burst cannot restart fast sampling until a sample observes an owned-set change.
Once captured, a child's identity remains owned until an accepted complete census
proves absence; its exit before leader join does not weaken final drain proof.

### Census correctness contracts

- **An unreadable row is omitted only when it is confirmed gone or provably
  foreign.** "Confirmed gone" means an independent `kill(pid, 0)` returns ESRCH.
  "Provably foreign" means the full process topology shows the row is not ours.
  Any other row makes the census fail with `ErrProcessUnverifiable`, and the
  evidence then makes no drain claim. On a Linux host with `/proc` mounted
  `hidepid=1`, other users' rows can't be read, so every census there fails
  closed. The earlier group-id-only shortcut was removed, because a process
  group id proves neither parentage nor birth, and that shortcut could hide an
  escaped descendant.
- **The narrow whole-table outage recovery rule does not recover identity
  errors.** Only EIO, EINTR or EAGAIN while acquiring the entire process list,
  before reading any rows, is marked `CensusSnapshotUnavailableError`. A later
  successful **post-join** census must cover every retained identity as gone or
  zombie, with no other anomaly and no live original-group obstruction, before
  that history ceases to veto drain. Intermediate success never clears the
  outage history or count. Row errors, different list errors, missing or
  conflicting births, invalid PIDs, restricted visibility, scope/boot failures
  and mixed errors remain sticky even after a later empty census. Cancellation
  because observation stopped remains a non-result, not a new failure latch.
  A final classified outage permits at most three acquisition attempts within
  the same two-second cleanup budget; a successful snapshot resumes the existing
  survivor-cleanup loop. No successful census means no drain claim.
- **Post-join drain reasons retain bounded provenance and recovery counts.** Initial,
  periodic and post-join sample sites are distinct from retained/candidate
  identity anomalies. Successful recovery records `process census recovered`
  and the total `outages` count, including recovered final-cleanup outages.
  First-cause detail is capped; the drain reason is single-line, valid UTF-8
  and at most 512 bytes. The recovery marker and total count precede optional
  detail and survive truncation. The structured `Owned` residual roster plus
  leader anchor remains complete for unresolved identity obligations;
  a long survivor summary may show the count and last sorted identity. There
  is no change to the ownership roster from that provenance. A historical generic
  uncertainty reason cannot identify its lost latch site; new evidence identifies recurrences.

  Failed initial sampling carries `initial_sample` on `ProcessEvidence` and
  `ProcessObservationError`. Optional `post_join_sample` retains the last failed
  post-join sample with the same trace shape, even if a classified outage later
  recovers. Successful-only post-join sampling omits it. Both traces are frozen
  when evidence is built, without waiting for abandoned calls, and copied into
  errors before observer callbacks. They never change proof or recovery policy.

  Darwin records acquisition, row decoding and scope projection, plus query/read
  sub-spans for the latest acquisition attempt. Initial and post-join requests
  remain independent direct acquisitions; the periodic sampler serializes only
  periodic reads. No proof request borrows an older snapshot or waits for a
  periodic generation to complete. The existing two-second budgets are unchanged.

  Darwin acquisition remains query-first with the existing full KERN_PROC_ALL
  MIB, allocation/slack rules, context checks and three-read ENOMEM cap.

  The nested probe schema remains version 2: acquisition/decode/projection and
  latest-attempt query/read sub-spans retain their existing JSON members and
  positions. The optional outer `post_join_sample` uses the same trace fields and
  null semantics as `initial_sample`; it does not require a nested probe version
  bump. Older receipts with unknown additive probe members remain readable,
  with those members ignored. Attempt counts/sub-spans
  share one bounded sequence check; a reset overlap reports them unknown rather
  than mixing attempts. `q=-` means no query bracket was observed, not zero time.

  The checkpoint precedes slot reads: `+` means exit unobserved at that checkpoint,
  not continuous kernel residency. Late returns cannot mutate frozen receipts.
  Full `initial_phase[...]` and `post_join_phase[...]` reason suffixes retain
  the phase timings; short forms retain q/rd/state. One 512-byte UTF-8 reason budget covers
  both: classification/counts first, then both full suffixes, both short, post-join
  short alone, initial short alone, or neither, according to available space.
  Optional first-cause detail uses only the remaining space. Structured traces
  remain complete. Runtime metrics are unavailable (`m=na`); `retry_count` is
  acquisition attempts started minus one, including a blocked attempt, or unknown.
  Other native probes retain ordinary Census unless they implement diagnostics.

- **A visible zombie-only owned group needs a complete Linux `/proc` view.**
  Linux can still report that group as existing until its leader is reaped.
  The census accepts its zombie rows only when `/proc/self/mountinfo` proves
  one full proc mount at `/proc` with `hidepid` absent, `0` or `off`. Restricted,
  unreadable, malformed or ambiguous mount evidence preserves the existing
  census error and prevents a drain claim. No capability bypass is used.
- **The error code alone doesn't tell you a process's state.** On macOS, a
  zombie's argument read has returned EPERM, not EIO. Capture rechecks the
  kernel's lifecycle state before treating an args failure as fatal.
  A live same-UID/no-SUGID argument EIO may resolve through a later readable
  argv only with coherent PID, birth, parent, group and credential evidence
  before/after the read and across retries. The existing eight-read and
  five-second bounds stay in force. Persistent live unreadability fails closed;
  argument EIO never becomes Gone merely because of its errno.
- **A leader that exits before capture is accepted only with proof.** The proof
  is an exact birth time, our pid as its parent, its own pid as its process
  group, and evidence that it ran its program: `P_EXEC` on darwin, and on Linux
  the stat flags showing an exec after fork. Its process group stays in every
  census, so anything it forked before exiting is still tracked. On Linux, a
  killed leader drops its `/proc/<pid>/exe` link while it is still exiting,
  before the kernel marks it Z. Capture accepts the missing link only when the
  stat flags show `PF_EXITING`. It then waits, within the capture bound, for the
  Z state with the same birth, parent and group, and applies the same proof. A
  live leader without the flag still fails on an unreadable link. On Linux,
  `procidentity.Probe` checks `/proc/<pid>/stat` when the exe link is missing.
  Z reports exited with the stat start time, and `PF_EXITING` reports exiting
  with that same evidence. A readable row with neither stays unverifiable.
  `procidentity.Capture` re-probes every 25 ms while the process is exiting, up
  to its capture bound; when the bound expires it returns the exiting error with
  the deadline, never gone.
- **Proving a started child ignores cancellation, within a bound.** Once
  `cmd.Start` succeeds, Capture and the Started record each run on a
  cancellation-independent context bounded by 5 s (`launchProofBudget`), so a
  cancel or deadline that lands right after the start cannot turn an owned child
  into an uncertain launch. A cancelled run can therefore return up to about 10 s
  late (Capture, then Started), plus the usual cleanup budgets. BeforeStart stays
  on the run's context, and the command is bound to that context
  (`exec.CommandContext`), so a run that is already cancelled starts no child.
  The bound only limits a probe or observer that honours its context.
- **Post-start Capture, identity-validation and Started failures return a typed
  `ProcessObservationError`.** It preserves the original, stop and Finished
  causes plus the cleanup reason through `errors.Is`/`errors.As`, and carries a
  copied local `Evidence` snapshot excluded from JSON. Cleanup owns the join;
  callers must not wait again or retry an uncertain execution. The historical
  `Result.Class=StartError` remains a coarse label, not evidence of no effects.
- **When capture fails, the whole owned group is signalled before the leader is
  reaped.** The unreaped leader pins the group id, so the signal can't reach a
  reused id. Signalling only the leader would leave its children running, and
  that is a no-op once the leader is a zombie. A group EPERM remains a typed
  refusal unless the first fresh complete post-signal census proves no live
  obstruction and no identity uncertainty; a live member or failed census keeps
  the refusal hard even if later samples are empty. This proof can discharge
  the signal error, but cannot verify the uncertain launch or grant drain.
- **The engine termination controller can discharge an owned-group SIGTERM
  refusal only with its grace-period quiescence proof.** The typed EPERM must
  name the command's own group. By the escalation decision after the grace
  interval, `WEXITED|WNOWAIT` must establish the pinned leader's exit readiness
  and a fresh complete census must find no live obstruction except that leader
  and no identity uncertainty. Without that proof the refusal remains hard.
  `WaitObserved` still needs its independent post-join census to prove drain.
- **A SIGKILL refused by the command's own group needs a proof taken after the
  KILL.** When the grace-period proof has not answered, the KILL can meet a
  group the TERM already left zombie-only, and Darwin answers `kill(-pgid)` with
  EPERM whenever no member can be signalled, even for signal 0. The controller
  then runs one fresh proof of the same shape, bounded by one more grace arm,
  while join admission stays fenced so the unreaped leader keeps pinning the
  group. Only that proof discharges the KILL refusal; a live member, identity
  uncertainty or an expired bound keeps it hard. A recorded census failure is
  sticky, so it also keeps it hard.
- **`ProcessEvidence.Owned` is a residual roster plus the captured leader anchor,
  not a lifetime genealogy.** This replaces the earlier lifetime-membership
  contract without changing the JSON shape. Only an accepted successful complete
  census proving a descendant PID absent retires that identity. A present PID
  with a different or missing birth remains an anomaly, never absence; later
  absence cannot clear that sticky uncertainty. Failed, partial, cancelled or
  abandoned censuses retire nothing. Exact-birth zombies remain until absence;
  the captured leader stays as a constant anchor even after join. Uncertain
  launches may lack a captured leader and still never claim drain. A captured
  live child remains tracked independently when its parent retires.
  Next census scopes and final evidence contain the residual obligations, with
  no second lifetime archive. Retained memory scales with unresolved descendants
  plus the leader, not total descendant churn; incomplete census history can
  necessarily keep obligations unresolved. `DrainKnown` and `Reason` carry the
  independent verdict: a short roster does not authorize drain or recovery.
  The host persists that roster and verdict; recovery checks drain phases and
  operation holds rather than inferring success from roster size. Old stored
  historical receipts retain their original data and verdict. External core
  consumers must adopt the narrowed roster semantics explicitly.
- **Ownership follows exact identity and the verified parent chain across group
  changes.** The verified leader and its descendants are owned by PID and birth;
  a descendant can call `setsid` or `setpgid`, and later be reparented, without
  losing ownership. A child first sampled in another group is owned if its
  parent chain reaches a currently matching owned PID/birth. Membership in or
  leadership of another group does not prove ownership. A conflicting birth
  retains uncertainty and never authorizes a signal to the replacement process.
- **The original group grants ownership only while its leader remains
  unreaped.** Spawn establishes that group and the unreaped child pins its ID.
  An initial bounded census records survivors even if the leader already exited.
  While `cmd.Wait` runs concurrently, group adoption additionally requires a
  matching leader birth in the census. After join, group membership cannot add
  identities to `Owned`; a live original-group row still prevents a drain claim.
  Uncertain-launch cleanup retains its pre-reap original-group ownership and
  signalling, and never reports a drain for an unverified launch.
- **Post-join teardown signals retained identities individually, then censuses
  them again.** The optional `ProcessIdentitySignaller` capability on the probe
  requests an instance-bound stop; it never kills a descendant's new group or
  checks birth and then signals a reusable PID. Linux opens a pidfd, verifies
  birth, and signals through that handle. Darwin arm64 reads a combined birth
  and PID-version row and uses audit-token signalling without cgo. Other
  platforms, including Darwin amd64, report survivors without signalling.
  Missing capability, unsupported native calls and denied operations have no
  PID/group-kill fallback. One cleanup budget covers all requests and censuses;
  unresolved survivors are reported with sorted PID/birth detail after the
  stable reason prefix. A successful signal, or ESRCH from that signal, is not
  proof of drain: a successful census must cover every retained identity as
  gone or zombie, with no unresolved identity/census failure. Existing
  unverifiable-row and `hidepid` rules still apply.

Known limit: detached and reparented descendants whose ownership link disappears
between accepted samples, including stable observation and recovered outage gaps,
can be missed. Such a run can report a scoped drain. Detachment alone does not hide
a child whose parent chain is still traceable. The accepted adaptive window above
is not containment; changing the discovery source remains separate follow-up work.

## Deliberate behavior changes shipped with the move

Characterization tests were committed **before** the refactor and two
anchors were deliberately flipped with it:

1. **Worker-path token injection.** The old `internal/cli/cliexec` never
   forwarded `WEFT_TASK_TOKEN`, despite the engine-adapter contract
   (`internal/daemon/scheduler/engine_adapter.go`) saying adapters export it
   and the app-path adapters doing so. Worker-mode claude/codex/opencode
   subprocesses now receive the delegated token.
2. **`WaitDelay` is now effective in cliexec.** The old implementation
   drained `StdoutPipe`/`StderrPipe` copy goroutines *before* `cmd.Wait`, so
   `WaitDelay` never engaged and a grandchild holding the pipe stalled the
   executor until the pipe closed. Writer-based capture lets `WaitDelay`
   (5 s) bound the drain; the run completes as `Success` + `ErrWaitDelay` →
   `CompleteEvent`, with whatever output was captured.

The move preserved prompt modes, workspace→cwd, verbosity routing, evidence shape,
exit-error reason format and timeout/cancel silence, locked by the moved tests.
Later changes to timeout terminal emission are reflected in `cliexec.emitTerminal`.

Host-generated event reasons, evidence `Source` and engine-identifying log attributes
now use a non-path adapter/engine identity instead of the configured absolute
executable path. Shared diagnostic rendering also replaces that path when embedded
in OS error text, while preserving the original error chain for classification.
The identity is the adapter kind, or the executable basename for generic callers.
Evidence types, contents and event shapes remain unchanged. Arbitrary child-produced
stdout, stderr and protocol content are preserved evidence and are outside this
identity policy; a child can still print a path.

## Engine termination and census proof

All shipped engine adapters are process-backed. CLI adapters use cliexec; native
sessions and the separate stdio protocol driver also enter execproc's shared
termination controller. Adapter registration guards prevent a future adapter from
silently opting out of that launch path. The local evidence collector is separate
from the durable ProcessObserver.BeforeStart contract; adding it never bypasses
or relaxes durable launch admission.

Cancellation starts one group SIGTERM, a bounded grace and then group SIGKILL.
The existing killpg identity checks and Darwin EPERM handling are retained; the
CLI wait-delay backstop is not a second competing termination owner. Killing is
an attempted intervention, not evidence of death. An Owned roster is residual
coverage plus the leader anchor, not lifetime genealogy. Only a complete absence
census retires a descendant. A whole-table census outage retains the roster and
unknown drain; it never converts missing observations into absence.

Because the wait-delay backstop and the per-PID cleanup of owned descendants also
remove a process that ignores SIGTERM, a test that only observes the engine's
disappearance cannot tell whether the helper's KILL phase ran. The TERM, grace,
KILL ordering is therefore proved by this package's termination unit tests, not
by end-to-end runs ([mutation-proof-method.md](mutation-proof-method.md#ways-a-green-lies)).

Unknown evidence survives execution-timeout classification and terminal delivery.
Declared providers retain capacity and material obligations; holds have no expiry
or automatic recovery. An explicit audited operator capacity waiver is the only
unproven override. The registered `weft worker recover-hold` command can instead
commit complete positive proof through the durable begin/finish protocol. It
cannot resample after an interrupted admission or replace sticky uncertainty.
The host refuses lease and saved-grant resolution before sending when the selected
provider lacks `execution:process-drain-recovery-v1`; old workers are refused by
the declaring provider before acquisition. Local runtime markers remain
diagnostic, not census proof.

An audited capacity waiver is not a process census or proof of death. The hold's
unknown material anchor survives release and restart. Persistent workspace
admission refuses canonical overlapping retained roots before a grant and again
through the real provisioner's bound Ack callback. Only the existing explicitly
selected isolated provisioners can supply a fresh workspace while that material
is unproven. No elapsed age, clean directory or operator capacity receipt supplies
drain proof. Hold listing displays the retained evidence and age as diagnostics;
an unavailable execution correlation is never filled with an invented identity.
