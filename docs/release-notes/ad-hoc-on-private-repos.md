# Ad hoc on private repos

Weft no longer treats a directory as a project just because it holds a `.weft`
directory with user state in it. Project discovery accepts Git, a `.weft`
directory that looks like a project, or the explicit `.weft/project-root` marker
that `weft init` writes. A `.weft` that holds only the user's own Weft state, such
as authentication, caches, runtime data or installed plugins, is skipped, and the
search continues upward. When no project is found, commands that read or write
project storage refuse with `NO_PROJECT_STORE` and name the fix instead of
creating a store. Account, configuration, documentation and help commands keep
working outside a project.

Three setups that previously worked without a project marker now refuse, and
each refusal names its remedy. If HOME intentionally serves as your project, run
`weft init` there once; existing configuration and data are preserved. If a
directory holds only project configuration and plugins, run `weft init` in it
before using its project-local commands or starting MCP there. If a claim or
credential command depends on a provider installed only under an unmarked
directory, run `weft init` in that directory, or configure an eligible
user-installed provider for account-level use.

If you reach a project through a path that crosses a symlink, finish or cancel
its queued and running work, and answer its pending escalations, before you
upgrade. Weft now records the physical project path, while work recorded
before the upgrade carries the old path: queued tasks will not be picked up,
running tasks cannot be renewed or finished by a worker started after the
upgrade, and the old worker liveness record is left behind, stale. Whether an
unanswered escalation is still delivered under the old path is not yet
confirmed, so answer them first.

`weft install` no longer writes `WEFT_DB` into MCP client entries. Reinstall an
existing entry, or remove `WEFT_DB` from the client's weft MCP environment, and
restart the client; the existing database is preserved. An intentional store
selection is carried as `--db` on the entry's command line.

Gates run only under a fresh per-run HOME. `tools/check-runtime-isolation`
refuses to run against the invoking account's real home with
`real_home_unsupported`; launch gates through
`tools/check-runtime-isolation/run-isolated`.
