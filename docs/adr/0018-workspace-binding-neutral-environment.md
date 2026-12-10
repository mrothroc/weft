# ADR 0018 — Workspace bindings are neutral host environment context

- **Status:** Accepted; operator-ratified 2026-09-29 (KB c4d310d3)
- **Date:** 2026-09-29
- **Decider:** operator ruling, recorded by the release executor
- **Related:** ADR 0015 (plugin-owned domain rules), ADR 0017 (honest guard reach)

## Context

The host already owns directory-to-workspace name bindings. Plugins need that
context without duplicating filesystem resolution or teaching the host their
project model. Linked and detached-HEAD worktrees must resolve the same name as
other checkouts of their repository.

The previous environment contract contained three neutral keys. Adding a key
requires an admission rule that cannot be read as permission to transport arbitrary
domain configuration through the host.

## Decision

Amend the neutral environment contract with `WEFT_WORKSPACE`, an opaque host-owned
binding name. Admit this key because all of the following hold:

1. The host already owns the binding, independently of any plugin's entity model.
2. Resolution requires only filesystem/repository identity and an opaque name.
3. The value is useful as neutral context, analogous to a kubectl context; it
   does not identify a domain project or prescribe domain behavior.
4. Every plugin receives the same context, including an explicit empty value when
   unbound. Only a plugin may map that context to its own entities or policy.

A project key fails this admission test: interpreting project identity, membership,
scope, or refusal requires domain knowledge. This amendment is **not precedent for
domain keys**. Core is unchanged. Host code never reads a project identifier to
select scope or implement refusal.

Resolve the name once when the environment is attached, before plugin loading.
Git repositories are keyed by their common Git directory; linked and detached-HEAD
worktrees therefore agree. Non-Git directories use the nearest bound ancestor.
Ordinary CLI attachment uses cwd. Persistent MCP/app, scheduler and worker attachment
uses the host's project root. One-shot CLI attachment uses cwd.

Explicit injection wins over any ambient value in both enforce and observe modes.
Do not add the key to the ambient allowlist. Plugins do not read the bindings file.
An unreadable or unparseable bindings file produces a boot/attachment error;
conflicting names for the same repository produce an
`ambiguous workspace binding for repository` boot/attachment error. An error
resolving the current directory's own identity also prevents boot/attachment and
names the directory, cause and repair. Invalid or unresolvable other records are
skipped with a warning naming their path and workspace name. A skipped record that
could have matched leaves the directory unbound, which scoped reads refuse;
resolution never widens to another workspace. Use
`weft workspace unbind --path <stored-path>` to repair from a healthy directory.

Crash recovery and reload retain the attached name without another lookup. A
per-spawn lookup would add a new way for recovery to fail: a corrupt or unreadable
bindings file could prevent a crashed plugin from coming back. Recovery should get
simpler; refreshing a rebind on respawn has marginal benefit and expands the most
delicate host layer. No transport recovery or manager loading changes are needed.

## Consequences

MCP calls carry no caller cwd. One daemon serves the workspace of its
`WEFT_PROJECT_ROOT`; a rebind takes effect at the next CLI invocation or daemon
restart. There is no per-call context override. Worktree identity does not imply
shared plugin storage: the local plugin retains its per-checkout store model.

Executable child-process tests check main, linked, detached, unbound, ambient spoof,
recovery snapshot, app, scheduler, worker, one-shot and workspace command paths.
Binding errors are tested at app boot and CLI/daemon attachment. The plugin scope
contract remains filesystem-independent; its local adapter test drives host
resolution through the actual child environment into plugin-owned resolution.

These tests verify the selected paths and cases, not every possible future caller.
The release's separate host-purity work will guard recognizable domain-key reads,
branches and imports; neither this ADR nor a literal scan proves arbitrary semantic
neutrality. Review must still reject domain interpretation through aliases or other
forms outside the guard's measured reach.
