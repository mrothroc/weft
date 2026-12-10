# Worker hardening

Restart workers after upgrading. Producer isolation and the shared streaming
sanitizer prevent configured-secret fragments from reaching disk on separable
streams, including chunks and structured values before formatting. Shared
unframed descriptors conservatively mask the configured-secret byte alphabet;
this can erase ordinary output. Reversible encodings and unknown secrets are
outside the literal guarantee.

Secret-bearing values below the shared admission minimum, conflicting with
rendering labels/markers, or colliding with generated worker metadata are refused
with typed `INVALID_PARAMS` / `unsafe_secret` diagnostics before publication.
The short-secret diagnostic tells operators to unset unused values or obtain a
supported provider-issued credential; do not pad credentials. Non-secret tenant
and worker identifiers do not receive secret-length checks.

Ordinary writes retain blocking backpressure. Crash output is sanitized in an
external collector, with durable lost receipts instead of raw crash files.
Separate fatal-write and persistence deadlines preserve bounded drainage after
crash observation; there is no bound before the first private crash-pipe byte is observed.

Worker logs now require capture-owned, identity-bound generation evidence. Old or
mismatched files are refused by default. `--allow-legacy` warns before printing
and redacts with the reader's current inventory; historic fragments or unknown
secrets may remain. Existing files are unchanged. Stop the affected worker and
delete its old logs, rotations, crash file and metadata siblings in the selected
runtime pool to remove pre-upgrade material. Never delete credential files as part
of log migration. See [migration instructions](../architecture/daemon-config.md#worker-log-migration).
