# ADR 0005 — Resolve the canonical gofmt from the pinned Go toolchain

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

- **Status:** Accepted; operator-ratified 2026-09-19
- **Date:** 2026-09-19
- **Decider:** implementing agent `codex-ab-6600` for an internal weft task
- **Related:** an internal release (AB); an internal developer-recipe task; KB decision `fd12fc07-01ab-4d99-ac1b-13b3ec786009`

## Context

The whole-tree formatting guard resolved standalone `gofmt` from PATH. That
binary ignores `GOTOOLCHAIN`, so a newer local formatter can reject unchanged
source that CI accepts. `.github/workflows/ci.yml` installs Go using
`go-version-file: go.mod` and runs `make check` with automatic toolchain selection.
CI's toolchain is the formatting constraint local enforcement must satisfy.

This decision belongs to repository build tooling: `internal/scripts/lint-gofmt`
and its Makefile targets enforce a shared development and CI contract across
modules. It introduces no host runtime or plugin-domain behavior.

## Decision

The canonical gofmt is the formatter shipped by the pinned Go toolchain.
In workspace mode, `go.work`'s `toolchain` directive governs selection; outside
workspace mode, `go.mod`'s `toolchain` directive governs it. Keep those directives
aligned so workspace checks and CI's module-based installation agree. The
version remains authoritative in those files, rather than copied into prose.

The guard asks `go env GOWORK` which file applies, reads its directive through
`go work edit -print` or `go mod edit -print`, and resolves the distribution with
`GOTOOLCHAIN=<pin> go env GOROOT`. Explicit selection is required because
`GOTOOLCHAIN=auto` switches up but never down from a newer ambient Go version.
Plain `go env GOROOT` therefore cannot establish the canonical formatter.
Use Go's parsed `-print` output because older `go work edit -json` omits the
`Toolchain` field even when the workspace has the directive.

The guard verifies `$GOROOT/bin/gofmt` is executable and inspects its build
version with `go version -m`, requiring an exact match to the pin. It prints
that version, binary path, and directive source before either formatting verdict.
It invokes that absolute formatter path with `GOTOOLCHAIN=<pin>` and refuses
with exit 2 if the directive, toolchain, binary identity, or formatting evaluation
cannot be established. Refusal names the requested pin, source, and reason;
an unavailable toolchain download is not a pass. Formatting drift exits 1;
a successful clean scan exits 0.

A newer local gofmt flagging a file the canonical formatter accepts is a
toolchain artefact, not repository formatting drift. It must never be fixed
with ambient `gofmt -w`; use the guard's pinned formatter command only for
actual canonical drift.

## Consequences

Developers and CI evaluate the same bytes with the same formatter even when
PATH contains a newer Go installation. No source reformatting is needed to
repair the guard. Updating the governing directive deliberately changes the
formatting contract and requires checking the resulting tree with that toolchain.

The pinned distribution must be available locally or downloadable by Go.
Offline resolution failures remain visible refusals. Existing file exclusions
and `LINT_GOFMT_EXTRA_FILES` remain the scanner's scope and mutation-test seam.
The broader developer setup recipe remains owned by the related task.
