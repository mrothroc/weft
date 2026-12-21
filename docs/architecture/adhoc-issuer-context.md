# Provisioning an ad hoc issuer

Export public trust for an existing host issuer with:

```sh
weft adhoc issuer-context --plugin <provider-id> --root <absolute-source-root> --json
```

The root is resolved physically. The plugin must be the enabled preferred daemon
provider for that root, with ad hoc v2 and verification-only inspection support.
The command starts only its daemon inspection session, without an App, storage
owner requirement, unrelated component activation or bundled installation. A
bundled provider needs its matching runtime already cached; export never installs
or repairs it. A separately installed provider can inspect on a cold HOME.

## Preferred enrollment path

Host-only enrollment is the preferred path for a fresh root:

```sh
weft adhoc enroll --root <absolute-source-root> --json
weft adhoc issuer-context --plugin <provider-id> --root <absolute-source-root> --json
```

The root may be any absolute existing directory and is resolved physically.
Enrollment initializes only the host journal and issuer authority; it constructs
no App, loads no plugin or credentials, starts no provider or engine, and runs no
task. The export remains the provider-scoped provisioning step. Enroll the
retained physical source first, then export the complete public context for each
authorized provider scope. On the provider side, the provider keeps the allowlisted issuer records in a
write-restricted store that the provider's runtime reads but cannot write, and
provisions them from the exported issuer context.
The four-field enrollment result alone cannot provision provider trust.

With `--json`, enrollment returns exactly
`{"version":1,"source_root":"/physical/source","issuer_id":"journal-identity","issuer_epoch":"opaque-current-epoch"}`.
Human output labels the same root, issuer and epoch. Epochs are opaque, not
numerically ordered. Success exits 0; failures exit 1 with one safe JSON error
envelope on stderr. The host-only kinds are `adhoc_enrollment_invalid_argument`,
`adhoc_enrollment_missing`, `adhoc_enrollment_authority_root_mismatch`,
`adhoc_enrollment_recovery_required` and
`adhoc_enrollment_unavailable`. Existing authority scope, rollback, bootstrap and
recovery kinds remain distinct. `--db`, `WEFT_DB`, positional arguments and
provider/engine selectors are unsupported.

For enrollment and issuer-context, flag parsing and argument validation use the
corresponding `invalid_argument` kind with `INVALID_PARAMS`; unexpected runtime
failures use the existing `unavailable` kind with `INTERNAL`. Public descriptions
remain allowlisted so runtime causes do not expose private paths or provider
diagnostics.

A healthy plain re-enrollment is a verified no-op: it retains issuer ID, epoch,
keys, provenance, witness and journal. Classification and snapshot reads use
read-only SQLite connections through teardown, with no writable renewal,
fallback, checkpoint or journal-mode operation. Main `daemon.db` bytes and
mutation metadata remain unchanged; only the exact SQLite-managed
`daemon.db-wal` and `daemon.db-shm` companions may change. Missing or inconsistent
state refuses without repair.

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

Keep persistent authority independent of source and disposable runtime. Set
`WEFT_ADHOC_AUTHORITY_ROOT` to an independent private persistent directory if its
default overlaps either. Overlap refuses with
`adhoc_reference_bootstrap_required`; explicit overrides do not bypass it.
Keys and witness remain private owned files (0600) under an owned directory
(0700). Do not copy a journal to enroll another physical root.

By default the host stores issuer directories under
`$HOME/.weft/adhoc-authorities`. An absolute `WEFT_ADHOC_AUTHORITY_ROOT`
override also reaches stdio plugins that re-execute the host. If the source
journal records a different physical authority root, enrollment and rotation
refuse with `adhoc_enrollment_authority_root_mismatch` before preparing a new
issuer. Set the override to the original private parent directory and retry.
The host never follows a path from the journal or moves an existing issuer.

Explicit rotation uses `weft adhoc enroll --root <absolute-source-root> --rotate`.
It durably requests drain, then advances epoch with a new key only after every
old grant is released, every binding has confirmed guard absence, and every
single-use reference has an exact outcome. A live run or unresolved obligation
returns `adhoc_reference_recovery_required`, retains the old signing epoch and
durable drain, and blocks new acquisitions. Plain enrollment does not clear
that drain. Finish existing work through its normal recovery path and request
rotation again. Old keys remain history-only after a successful rotation.

Two successful `--rotate` calls are **two rotations**. Re-export after an
uncertain result before deciding whether to request another rotation; failed
output does not undo a committed transition. There is no CAS/replay flag.
Re-export and re-provision provider allowlists after rotation, retaining old
history for recovery. Restoring an older journal against the newer independently
retained witness refuses rollback.

If a writable issuer open reports `adhoc_issuer_journal_mode` and names a mode
other than `wal`, stop the daemons and workers using that source project and
back up its existing journal. Then run:

```sh
weft adhoc enable-wal --root <absolute-source-root>
```

The command opens the source project’s existing `.weft/daemon.db`, checks the store
maintenance fence under a SQLite reservation, and reports the observed mode as
`wal`. An already-WAL journal keeps its main file unchanged. If the store is held,
the command refuses after a bounded wait with `adhoc_enrollment_filesystem_busy`.
If its deadline expires with no other holder, it refuses with
`adhoc_enrollment_timeout` (code `TIMEOUT`). Both exit 1. Once it reports `wal`,
retry the original writable operation.

## Optional activation with intentional taskless work

Intentional taskless ad hoc dispatch also lazily enrolls the same authority
through the shared host bootstrap. Use it when real work is intended; it retains
the ordinary startup, Git, credentials and engine prerequisites. Enrollment alone
does not require such execution. Repeating work runs it again; it is idempotent
only for healthy issuer trust. Recreating a journal establishes a different
issuer identity.

The provider must serve the read-only v2 `task_adhoc_contract`, including the full
bound audience, namespace, store, partition and physical root, **before** its
allowlist is provisioned. It may refuse `task_adhoc_inspect`, attach and effects
until trust exists. Export obtains scope from the contract alone and never needs
those refused methods. A provider lacking or refusing the v2 inspection contract
still receives the typed unsupported/unavailable refusal; host enrollment
does not bypass that prerequisite.

## Public JSON and the allowlist

Success is one object on stdout followed by a newline. Its closed version 1 shape
is:

```json
{
  "version": 1,
  "audience": "provider-id",
  "provider_namespace": "provider-namespace",
  "store_id": "provider-store",
  "provider_partition": "provider-partition",
  "source_root": "/physical/source",
  "issuer_context": {
    "version": 1,
    "audience": "provider-id",
    "clock_skew_ns": 1000000,
    "keys": {
      "verifier-key-id": {
        "issuer_id": "issuer-id",
        "issuer_epoch": "opaque-epoch",
        "audience": "provider-id",
        "public_key": "base64-public-key",
        "history_only": false
      }
    }
  }
}
```

Every field shown is required. `keys` contains exactly one current key; its
property name is the verifier key ID. `public_key` is standard padded base64 of
32 Ed25519 public bytes. Epochs and key IDs are opaque strings. The clock bound
comes from the authority, not an operator default. No private key, seed, lease
token, attachment signature or ephemeral launch root is exported. Host-owned
output has no `_meta.serving_plugin`. Without `--json`, the same snapshot is
rendered as labeled fields. Explicit `--db` and `WEFT_DB` selectors are refused.

Use the sole key's `issuer_id`, `issuer_epoch`, `public_key` and property name as
the issuer/epoch/verifier entry in the provider's independently managed allowlist.
Bind that entry to **every** scope coordinate: audience, provider namespace,
store ID, provider partition and physical source root. Retain the public clock
and key-role semantics when mapping to the provider's provisioning format.

Before committing the allowlist input, verify provider identity and all scope
coordinates against infrastructure configuration using an independent operator
view. A provider contract is a declaration, not infrastructure attestation. The
operator's provisioning tool or Terraform workflow applies this input using its
own provisioning identity; export performs no apply or remote trust write. The
provider runtime must not learn issuer trust from an ordinary RPC attachment.
Its inspection contract must work before issuer allowlisting.

The persistent issuer context is the same public context the host later sends in
`task_adhoc_attach`, assembled by one shared host builder. The spawn environment
contains a fresh, memory-local launch public root instead; that root is not the
persistent issuer allowlist input. Inspection and ordinary provider contracts use
the same provider-owned scope constructor.

## Verification, concurrency and refusals

Export verifies an existing COMMITTED witness and one consistent issuer snapshot.
PREPARED or ENROLLING witness states refuse with
`adhoc_issuer_context_recovery_required`, even when a separate recovery operation
could finalize them. Witness, keys, enrollment, logical rows and schema are never
changed. Missing/corrupt halves are not reconstructed. A missing issuer
directory reports `adhoc_issuer_authority_absent`; a missing selected journal
reports `adhoc_issuer_context_missing` (not enrolled yet). A present path that
is not a private owner-only directory, or not a regular file, reports
`adhoc_issuer_authority_unsafe`. None of these is a continuity rollback; only a
witness that genuinely diverges from the source journal reports
`adhoc_reference_journal_rollback`.

Native SQLite may create, update or remove its `-wal` and `-shm` companions beside
the selected existing host journal and local provider store. These exact native
companions are the only permitted source/HOME file-creation exception; export
does not create a database, directory, cache or workflow. WAL can contain committed
authority data: never manually remove or restore sidecars. Readers use normal
SQLite WAL locking and deferred read transactions, with no immutable live reads,
writable retry, explicit checkpoint or journal-mode switch. Authority locking is
brief and ends before provider RPC or output; a concurrent writer retains its
acknowledged commits. Temporary contention can refuse inspection; export never
cancels or fences the writer to obtain a result.

After argument and physical-root validation, the inspection deadline is the
earlier of 10 seconds from that point and the parent command context's deadline.
The budget covers the provider handshake, the scope request and host issuer
verification. Cleanup can finish after expiry under the transport's own shutdown
budget. A deadline refuses with `TIMEOUT` and the kind below. Explicit caller
cancellation and other unclassified failures use `adhoc_issuer_context_unavailable`.

With `--json`, refusal is one safe error object on stderr, empty success stdout
and nonzero exit status. Provider startup stderr, progress and DEBUG logs remain
private through teardown. `error.details.error_kind` distinguishes:

| Kind | Remedy |
|---|---|
| `adhoc_issuer_context_invalid_argument` | Supply plugin and absolute root; remove DB selectors. |
| `adhoc_issuer_context_plugin_unknown` | Check the installed manifest ID. |
| `adhoc_issuer_context_plugin_inactive` | Select the enabled preferred daemon owner for this root. |
| `adhoc_issuer_context_unsupported` | Install a provider serving the complete ad hoc v2 contract. |
| `adhoc_issuer_context_inspection_unavailable` | Use a compatible inspection provider and an already installed runtime; do not force ordinary startup. |
| `adhoc_issuer_context_missing` | Enroll the root with `weft adhoc enroll --root <absolute-source-root>`. |
| `adhoc_issuer_context_recovery_required` | Resolve recovery separately; export never finalizes the witness. |
| `adhoc_issuer_authority_absent` | Set `WEFT_ADHOC_AUTHORITY_ROOT` to the independent private authority root that holds this source's issuer, then enroll or re-export. |
| `adhoc_issuer_authority_unsafe` | Repair ownership and permissions (directories 0700, files 0600), or point `WEFT_ADHOC_AUTHORITY_ROOT` at a private authority root. |
| `adhoc_reference_bootstrap_required` | Configure independently retained authority outside source/runtime. |
| `adhoc_reference_scope_mismatch` | Reconcile selected root/provider scope with configuration. |
| `adhoc_reference_journal_rollback` | Recover authentic authority/provenance; do not recreate keys to obtain output. |
| `daemon_restart_required` | Retry with a stable provider/config selection. |
| `adhoc_issuer_context_deadline_exceeded` | Check provider startup and store access, then retry. |
| `adhoc_issuer_context_unavailable` | Check permissions, credentials, transient locking and provider availability. |

## Rotation

Use [binding recovery](runner-contract.md#retained-ad-hoc-task-bindings)
when a retired ad hoc task binding still pins the original epoch. Once the
binding and all other drain requirements have settled, request rotation again
and record the old and new epochs. If output was lost, read the current epoch
before issuing another rotation.

Export is a point-in-time snapshot, not permission to issue effects or a promise
that an epoch stays current until provisioning finishes. After completed issuer
rotation, re-export for each authorized plugin/root/scope and re-provision the new
issuer epoch, verifier key ID and public key with the complete scope. Journal
issuer identity normally stays unchanged; a recreated journal needs a new issuer
authorization. A host-process restart alone changes launch trust, not issuer trust.

Keep old verification material for exact historical recovery for the authority's
lifetime, with old epochs assigned the provider's history-only role. Do not delete
old trust because current-only export omits it, or leave it enabled for new
issuance indefinitely. Export neither rotates keys nor updates those provider
records. A current key reported during pending drain does not imply new issuance
is enabled; export is not a drain-status API.

## Provider inspection contract

A compatible daemon declares
`config.adhoc_issuer_inspection: verification-only-v1` and honors the host-injected
`WEFT_ADHOC_ISSUER_INSPECTION=verification-only-v1` before initialization. It serves
only the inspection contract, using existing compatible scope data without
migration, registration, refresh, trust mutation or unrelated component startup.
It may need installed metadata dependencies, but inspection does not activate
their components. A required activation or migration refuses. This is a tested
provider behavior contract, not operating-system confinement of arbitrary code.
A provider whose daemon component does not declare that version, does not use
stdio transport, or is embedded is refused with
`adhoc_issuer_context_inspection_unavailable` before any session starts.

The restricted session also serves the separately declared
[workspace recovery hold inspection](worker-lease-lifecycle.md#managed-external-effect-evidence).
