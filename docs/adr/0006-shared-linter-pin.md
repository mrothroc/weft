# ADR 0006 — Retain and share the repository linter pin

- **Status:** Accepted; operator-ratified 2026-09-19
- **Date:** 2026-09-19
- **Decider:** implementing agent `codex-ab-1508`
- **Related:** [ADR 0005](0005-canonical-gofmt-toolchain.md)

## Context

The pre-commit hook and Makefile independently pinned the same linter release,
with three install hints using a module path that omitted the required `/v2`.
A newer shared installation fails the exact-version check. The checked-in
`.github/workflows/ci.yml` uses `go-version-file: go.mod` and automatic toolchain
selection for `make check`; it does not invoke golangci-lint.

The relevant compatibility constraint is loading packages with the Go toolchain
pinned by `go.mod` (aligned with `go.work`), not loading packages with whatever
newer Go happens to be on PATH. The linter's build toolchain is a separate role:
its own module requires a newer Go than the repository pin.

## Decision

Retain the release named by `GOLANGCI_LINT_VERSION` in `Makefile`. Its installation
with ambient Go succeeds, and its loader succeeds against `core/timefmt` using
the repository's pinned Go. A bump is unnecessary for the CI toolchain contract.
Existing whole-tree lint findings are separate work, not evidence that this
installation or loader combination is incompatible.

Makefile is the single authority, including the `v` prefix. A phony
`print-golangci-lint-version` target exposes it to pre-commit, reusing the
existing hook-to-Makefile invocation pattern. The hook fails closed on command
failure or output other than a release pin, then derives the unprefixed version
for comparison. All three install hints derive from that authority and use
`github.com/golangci/golangci-lint/v2/cmd/golangci-lint`.

This belongs to repository build tooling: it adds no host or plugin runtime
behavior. The newcomer recipe lives in `CONTRIBUTING.md`.

## Alternatives

- **Bump the linter:** could address newer ambient export data, but changes the
  lint baseline without a CI need. Assess that separately with the lint backlog.
- **Shared version file:** workable, but adds a configuration surface when the
  hooks already call Makefile targets and Makefile already owns the pin.
- **Divergence guard over two literals:** detects drift but retains duplicated
  authority and requires synchronized edits. A single source removes that risk.

## Consequences

The hook now requires a successful Makefile pin lookup even for non-Go commits.
Stable release pins use `vMAJOR.MINOR.PATCH`; prerelease pins require an explicit
validation-policy change. The existing lint scope and missing-binary behavior
remain intact. Developers install using automatic toolchain selection and run
with the repository's pinned Go on PATH; disabling upgrades breaks the newer-Go
verification fixtures. Formatter selection remains independently governed by
ADR 0005.
