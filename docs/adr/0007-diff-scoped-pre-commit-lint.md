# ADR 0007 — Keep pre-commit lint diff-scoped and expose workspace lint

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

- **Status:** Accepted; operator-ratified 2026-09-19
- **Date:** 2026-09-19
- **Decider:** implementing agent `codex-ab-6622`
- **Related:** [ADR 0005](0005-canonical-gofmt-toolchain.md),
  [ADR 0006](0006-shared-linter-pin.md); an internal task

## Context

The pre-commit hook selects packages from staged Go files but invokes
`golangci-lint run --new-from-rev=HEAD~1`. Its "changed packages" label obscured
that it filters findings by the diff. Pre-existing findings in `core/process`
and `test/e2e` therefore passed this local guard.

Root `golangci-lint run ./...` only covers the root Go module. The workspace
also contains `core` and `sdlc-contract`; `check-modules` already establishes
the loop pattern for visiting those modules. `check-impl` and the GitHub Actions
workflow run `make check`, which does not include golangci-lint.

## Decision

Keep the hook **diff-scoped**: report new issues since the parent commit in
packages selected by staged Go files. Print the actual revision argument and
point to `make lint`. With no parent it falls back to `HEAD`; with no commits
it uses Git's empty tree. The comparison includes the current HEAD commit as
well as working-tree edits, not only the staged lines.

The hook does **not** cover pre-existing findings, untouched packages, or
pre-existing issues in untouched files of touched packages. A green hook is
not evidence of package-wide or workspace-wide lint cleanliness. The existing
missing-linter skip behavior is unchanged.

Make `make lint` the full-workspace surface by looping over the root module,
`core`, and `sdlc-contract`, matching the existing module-loop pattern. Run all
modules and fail at the end if any failed, so root findings do not conceal
nested-module debt. Keep the shared version check and config validation.

`make lint` is currently red on main. Remaining findings from `dupl`, `errcheck`,
`gosec`, `ineffassign`, `staticcheck`, and `unused` are known debt tracked as an internal task. This task fixes the findings it identified in `core/process`
and `test/e2e` without suppressions or linter-configuration changes.

This decision belongs to repository build tooling. The shared MCP assertions
belong to the e2e test package and preserve each existing top-level test name;
they do not introduce generic entity abstractions into production code.

## Alternatives

- **Package-scoped hook:** would catch old findings whenever a package is
  touched, but makes unrelated commits inherit the existing lint backlog.
  Reconsider after the workspace debt is burned down; that burndown exceeds
  this fast-feedback repair.
- **Add golangci-lint to `check-impl`/CI:** provides broad continuous enforcement,
  but immediately blocks on the same backlog. It is a scope change requiring
  escalation and a coordinated burndown, not part of this task.
- **Leave behavior and wording as-is:** avoids changes but preserves a misleading
  success message and a full-lint target that silently excludes nested modules.

## Consequences

The hook stays fast and its coverage is explicit. `make lint` exposes all three
modules and remains a separate, currently failing debt measurement; `make check`
and CI do not imply golangci-lint cleanliness. Adding a workspace module requires
updating both module loops. Mutation evidence must demonstrate both rejection
of a newly introduced unused declaration and acceptance of an unchanged old
one that full lint still rejects.
