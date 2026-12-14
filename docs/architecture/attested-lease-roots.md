# Attested lease roots

`docs_current` can execute registered documentation generators in an ephemeral
workspace outside the review-root allowlist when its workspace-owning host
attests that exact directory for a live acquisition. This is an additional
admission route, not an automatic addition of TMPDIR to `review_roots`.
Only ephemeral worker profiles start the verifier; persistent/worktree profiles
retain their existing startup resources and allowlist admission.

The design for task 81744214c4323545 was independently approved by the runner
before implementation (stored revision
`6b87e13126659dcfc17c638453b31ef59b27d615787fa9ab3f2533f1a56f9c5a`).

## Provenance and ownership

The built-in tmpdir, gitclone and tarball provisioners carry a private allocation
witness on the returned Workspace. Both WorkflowRunner and RunnerRuntime observe
successful provisioning through `executor.ObserveProvisionedRoot`. The observer
requires an acquisition-local authority installed by the worker, and registers
the actual directory after clone/extraction finishes. Failed allocations do not
register. Evidence JSON, task specifications and workspace metadata cannot supply
the private witness, install the observer, or register a directory.

`internal/plugin.LeaseRootRegistry` holds an open directory identity, canonical
root, immutable run/execution/task correlation and a random reference in host
memory. Its Unix socket offers only `workspace_root.verify`; registration is an
in-process capability. It has no wire registration or renewal operation.

Core defines neutral observation and lease-authority contracts. The host carries
their facts through the selected provider boundary. The bundled plugin alone
uses those facts for `docs_current` and bound `script_runner` evaluations. Gate routing, unavailable policies,
workflow validation and status/state ownership remain as specified by ADR 0010
and ADR 0015. No gate names or SDLC policy enter core or host composition.

## Provider contract

The verifier is out-of-band because an engine-populated root and the stdio
request carrying it cannot vouch for their own provenance. Its separate,
authenticated connection lets the workspace-owning host attest live authority;
it uses the shared `core/plugin/transport` framing, not a second framing protocol.

A local stdio gates provider declares capability
`workspace-root-attestation-v1` with local trust and answers callable
`gates.workspace_root_contract` with `{"version":1,"supported":true}`.
Declaration alone does not establish a handler. Unsupported providers refuse
requests requiring attestation; the host does not retry without context or route
to a different owner. Remote/non-shared-filesystem verification is not covered.

The owning host explicitly injects `WEFT_LEASE_ROOT_VERIFIER`,
`WEFT_LEASE_ROOT_INCARNATION`, `WEFT_LEASE_ROOT_AUDIENCE` and
`WEFT_LEASE_ROOT_AUTH` into supporting providers before spawn. Ambient values
are stripped in enforce and observe modes. Non-owning attachment supplies empty
values. Recovery reuses the same live host bootstrap; a new host starts empty
with a new incarnation and secret. Engine processes receive no host bootstrap;
documentation generators use their existing bounded environment.

The shared gates client adds `lease_root_context` beside `evidence_json`, using
only the acquisition's host-populated context cell. Its fields are `version`,
`reference`, `host_incarnation`, `audience`, `run_id`, `execution_id`, `task_id`.
It contains no lease bearer token. The reference is sensitive, excluded from
evidence/checkpoints, and redacted from provider diagnostics. Direct CLI/MCP
evidence cannot mint it. Supplying a fabricated outer context still requires
successful authenticated online verification.

The verifier uses existing `core/plugin/transport` framing with a 16 KiB limit.
Independent 32-byte base64url secrets/references/nonces and HMAC-SHA256 authenticate
both directions. Responses echo the query and strictly advance stream sequence,
preventing response substitution/replay. Socket address substitution cannot
produce an authenticated success. Control directories are private 0700, sockets
0600, and descriptors are close-on-exec. This protects the evidence boundary;
it is not an OS security boundary against same-user access to process memory.

## Admission and lifetime

The plugin checks that evidence task and root match the separately supplied
context, then opens a fresh verifier permit. Canonical root and directory identity
must match exactly: neither parent, sibling, descendant nor a replacement inode
inherits permission. The canonical admitted root is the generator cwd. For a bound script,
weft-local exports that root in `WEFT_GATE_WORKSPACE` and retains the script
directory as cwd. It replaces the child environment to exclude verifier
bootstrap material and holds the permit across execution. The plugin
rechecks before execution and after verification, before returning a result.

The permit stream mirrors `LeaseHandle`'s existing ordinary-effect admission and
confirmed monotonic authority deadline. Its elapsed and remaining durations are
anchored conservatively at the client's earlier request time. Only accepted finite
renewal acknowledgments can extend that deadline; broker traffic cannot renew.
Deadline equality is expired even if a watchdog callback has not executed.

BeginSettling, prepared terminal delivery, loss, abort and retirement close the
ordinary-effect subscription. Registry release closes permits and removes the
reference even when filesystem cleanup fails. New verification checks state
synchronously; existing streams cancel gate work on revocation, expiry, timeout
or EOF. Successful replies are not cached between evaluations.

SIGKILL needs no cleanup callback: the owning host's listener and connections
disappear. A surviving plugin refuses replay, including after lease expiry while
workspace bytes remain. A restarted host cannot honor old references. Checkpoint
text cannot resurrect an ephemeral attestation; only new admitted provisioning
can obtain one. Managed-worktree recovery retains its separate contract.

Each new host sweeps `/tmp/weft-root-v1-*` before creating its own control
directory. The host holds an exclusive kernel lock on the directory inode for
its entire lifetime, including initialization and normal removal. SIGKILL releases
that lock; the next startup can reclaim the abandoned socket and directory.
The sweep opens directories without following symlinks, verifies this uid and
private permissions from the opened inode, requires a nonblocking exclusive lock,
and rechecks pathname identity. It removes only an empty directory or its sole
`verify.sock` socket, never recursively; unknown contents, inaccessible ownership,
live locks and legacy unversioned directories are retained. An initializer that
loses its directory to a concurrent sweep fails before serving. Normal `Close`
removes the directory before releasing its lock. Without another startup, dead
control paths persist until OS temporary-directory cleanup; they convey no trust.
Legacy registries did not hold directory locks, so an unlocked legacy path cannot
prove that its host is dead; sweeping those paths would be unsafe. The versioned
namespace bounds new crash leftovers without disrupting a live older host.

Requests without context retain the project/configured-root/linked-worktree
allowlist. A supplied invalid context never downgrades to that allowlist.
Failures retain the malformed-evidence refusal envelope and a redacted reason
such as `lease_root_expired` or `lease_root_revoked`, never a passing verdict.

Attestation proves provenance and live permission for root selection, not a change
relative to run start. Non-managed acquisitions retain `standalone_check_verdict`;
managed acquisitions still require their existing pinned snapshot. Bare non-Git
roots can be admitted and still receive ordinary doc-discovery findings. The
attestation does not change generator command security or documentation coverage.

## Verification

Task-focused tests cover actual allocation in all three provisioners, forged
allocation metadata, exact directory identity, authenticated protocol failures,
renewal/expiry without a watchdog, terminal admission closure, revocation during
verification, a completed worker with retained bytes, and SIGKILL of a real
RunOnce worker with replay before and after TTL. Plugin gate tests pair a real
generator with refused-root absence observations. The existing worker e2e now
uses TMPDIR outside the project allowlist and still observes real gate audit rows.
Existing direct project, configured-root and managed-worktree tests remain controls.
Boundary tests keep the initial permit notification stream open and revoke at
fresh probes before generators, during a real generator, and after verification,
so both explicit re-checks have independent compiling mutation controls. Directory
tests cover normal Close, killed-host startup reclamation, live locks, uid
isolation, symlinks, private permissions and unknown-content retention.
