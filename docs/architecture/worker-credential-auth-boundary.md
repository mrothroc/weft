# Worker Credential Auth Boundary

This page is the host side of the worker-credential contract a **remote worker
provider** uses: an installed daemon plugin that declares `daemon:worker-operator`
at `cloud` trust and passes the host's trust gate
([daemon-owner-bindings.md](daemon-owner-bindings.md#worker-backend-and-the-credential-rule)).
Local workers on the bundled weft-local plugin use none of it: they need no
credential, and a set `WEFT_WORKER_CREDENTIAL` with a local daemon owner is refused.

## Decision

Daemon worker mode treats `WEFT_WORKER_CREDENTIAL` (or a credential issued by
`weft worker register`) as proof that the worker is already registered with the
remote provider. The host therefore does not register it again: the worker loop's
`Register` is a shim (`preRegisteredLifecycle` in `internal/cli/daemon_worker.go`)
that validates the credential with one real heartbeat and returns a synthetic
accepted response. Every other call goes through the provider over the daemon
protocol, carrying the per-worker credential.

## Rationale

Registration is a user-session operation; the worker credential is a
worker-owned token. Replaying a worker token through a user-session registration
path fails before the daemon can lease work. Keeping registration in
`weft worker register` preserves the identity boundary: user identity creates the
worker credential once, and worker identity uses that credential afterwards. The
upfront heartbeat makes an expired or revoked credential fail at startup instead
of surfacing later as lease refusals.

## Registration and root intent

`weft worker register` validates the effective project root against the worker's
existing pin **before local registration writes or credential-source probes**.
The root is discovered from cwd, including the nearest project marker for a
nested directory. A missing pin binds at registration; a matching pin remains
unchanged. A different pin refuses, names both roots, and requires the explicit
operator choice:

```sh
weft worker register --tenant=<TENANT_ID> --rebind-project-root
```

Run that command from the intended project. Successful rebind reports both roots.
Unreadable, malformed or unsafe pin/intent files refuse even with the flag; unknown
intent is never cleared or silently inherited. Registration retains startup's
textual root identity rather than introducing a different symlink or Git-common-dir
canonicalization. Stop/drain existing workers before intentionally rebinding.

The CLI still defaults `--tenant` from one unambiguous session claim. Supply it
when the session has no tenant claim or has multiple tenants. An explicit worker
credential environment override must be unset before registration; otherwise it
would mask the newly saved persistent credential.

### Pending registration and recovery

Registration previously saved a new credential without reconciling its sibling
pin. This could leave a newly issued credential paired with another repository's
old pin; starting from that old root would pass the textual drift check. Merely
writing the new pin first is also insufficient: an older usable credential could
then pass the new root's check.

The pin owner in `internal/cli/daemon_worker_pin.go` therefore publishes a private,
versioned intent record at
`~/.weft/workers/<id>.project_root.registration_pending.json` before changing the
pin or saving credentials. It contains the worker identity, previous/target root,
opaque scope and operation identity, never credential tokens. The record is a
bounded regular file of mode 0600 in a real directory of mode 0700, written by
complete temporary-file rename. Cooperating registration/retry writers serialize
on that directory's advisory lock; unsupported locking fails closed.

The order is pending intent, target pin, credential save, final pin/default-pointer
verification, then intent removal. Startup checks pending intent **before** either
pin comparison or root-scoped child selection. Presence, corruption or unreadability
produces a typed non-drift `registration incomplete` refusal; it cannot trigger
child derivation. A failed or unknown credential save, partial mirror write, or
pin/pointer failure retains the guard rather than rolling back a potentially
mixed pair. Success is reported only after finalisation.

A valid pending operation resumes only with the explicit flag from the **same
recorded target and scope**. It preserves the original intent and repeats save and
finalisation, so a successful retry converges. A different target/scope or corrupt
record refuses before writes. Do not delete pending intent to bypass startup.
`worker refresh` and `worker revoke` respect it and do not clear it; complete the
registration first. Stop remains available to drain an older worker. Pin inspection
reports incomplete registration instead of presenting the pin as a usable binding.

This is local process-crash protection, not a credential-store transaction or
remote revocation. It cannot fence a worker already running, a startup already
past its check, an older binary, manual filesystem changes, or independently
issued child credentials. Recover with the updated binary. Credential storage
and keychain/file fallback remain owned by `internal/worker`; this guard does not
change their formats or claim power-loss atomicity.

## Root-scoped (multi-repo) worker identity

One base credential can back one daemon worker per repository on the same host.
The first time a worker starts in a new project root, the host derives a
deterministic root-scoped child identity and asks the provider for its credential
over the daemon protocol (`worker_derive_root_credential`), so the operator needs no
second credential and no manual pin cleanup. This replaces the earlier behaviour,
where one base credential was pinned to one root and a second repository was a hard
error.

- **Single repository:** the base credential pins to that root and starts as before.
- **Same base credential, another repository:** the host notices the base pin
  disagrees with the resolved root, derives the child, and caches its credential
  under the derived worker id. Later starts in either repository reuse their cached
  credentials.

### Derived worker id format

The child worker id is `<base>.root-<fingerprint>`, where `<fingerprint>` is the
first 16 lowercase hex characters of `SHA-256("v1\x00" + base_worker_id + "\x00" +
project_root)` (`computeRootFingerprint` in
`internal/cli/daemon_worker_root_scoped.go`). The host can therefore predict the id
before any call (for the cache lookup), and a provider that computes the same value
never has to trust a client-supplied child id. The byte canonicalization is part of
the contract.

### What is cached where

- `~/.weft/workers/<derived-id>.json` (or the OS keychain): the child credential.
- `~/.weft/workers/<derived-id>.project_root`: the child's root pin, the same shape
  as the base pin, so the cross-repository leak guard applies per id
  (`internal/cli/daemon_worker_pin.go`).
- `~/.weft/workers/.default-worker-id` is **never** rewritten by derivation. The
  default pointer keeps naming the base credential, so any new root can derive
  again predictably.

### When derivation is unavailable

If the provider does not serve derivation, the host surfaces the original
project-root drift error with that cause and refuses to start in the new
repository. It never silently falls back to the base id on the wrong root. The
operator's explicit alternative is guarded registration with
`--rebind-project-root` from the intended root, which reports the base rebind.
Never remove a pending-registration record to bypass the guard. Revoking the base
credential does not revoke its derived children.

Related code:
- `internal/cli/daemon_worker_root_scoped.go`: fingerprint helpers and the
  effective-credential selector.
- `internal/cli/daemon_worker_pin.go`: the pin-file invariant the selector composes
  with.
- `internal/worker/credential_chain.go::NewDefaultLoadChainNoEnv`: derived children
  load through keychain and file only, so a base-worker `WEFT_WORKER_CREDENTIAL`
  override cannot mask a cached child.
