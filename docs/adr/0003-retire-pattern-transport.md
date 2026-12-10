# ADR 0003 — Retire the patterns transport

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

Status: Accepted; implementation design approved for an internal task.

Delete the host patterns transport adapter and handler rather than implement an
unused protocol. Process loading must not depend on a cloud transport being
available during startup; bundled workflow data avoids that dependency.

Preserve declaration-based ownership. Removing the cloud patterns declaration
would let the local plugin own both gates and patterns and enable unintended
host-side local gate initialization. A declaration therefore must not be treated
as proof of a callable handler. Retaining an unused server factory would preserve
the same misleading protocol surface without a consumer.
