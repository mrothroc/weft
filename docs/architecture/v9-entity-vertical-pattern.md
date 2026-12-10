# Entity-Vertical Extraction Pattern

The reusable technique weft used to move each SDLC entity vertical (Task,
Release, Design, Journey, Epic, Project, Decision) out of host paths and into
its canonical plugin home — leaving the host a generic workflow runner with no
SDLC vocabulary of its own. That extraction is complete; this document keeps the
transferable pattern for any future host→plugin type migration in a Go monorepo.

For *why* the resulting host/plugin near-duplication is deliberate, see
[architecture.md § The entity-vertical pattern](../architecture.md#the-entity-vertical-pattern-why-the-near-duplication-is-deliberate).
This doc complements [`domain-extraction-final-state.md`](./domain-extraction-final-state.md):
host-purity work made the host *behavior* neutral; this pattern moves the SDLC
*entities themselves* into their plugin home.

## 1. Bridge pattern overview

The host's entity model is replaced with a **thin type-alias bridge** to the
plugin's canonical declaration:

```
  host declares  ──►  host bridge (type alias)  ──►  bridge deleted;
  the entity          to the plugin model            consumers point at
                                                      the plugin proxy directly
```

Consumers keep compiling unchanged because Go type aliases preserve identity.
Consumers are then migrated off the bridge in batched PRs that can land in any
order, and the bridge is deleted in a single small PR once a pre-merge gate
(§5) confirms zero remaining consumers.

Why this shape:

1. **Main stays green at every step.** No big-bang PR locks the tree red (a red
   main blocks every other stream of work in the repo).
2. **Each PR is reviewable in isolation.** The bridge add/delete are ~3 files
   each; consumer batches are uniform (swap one import path + one alias), so
   reviewers can sample.
3. **Clean revert axis.** The batched-PR set reverts to the prior state via a
   single `git reset --hard` (§9).
4. **Plugin-internal callers are not churned.** Only host-side consumers move,
   and only to the public proxy — never into the plugin's `internal/` tree.
5. **Type identity preserved across every layer.** Type aliases are not
   wrappers: `internal/model.Task` ≡ `plugins/weft-local/model.Task` ≡
   `plugins/weft-local/internal/model.Task` at the type-system level, so
   struct literals, type assertions, and reflect-based code keep working
   through every step.

## 2. Public proxy + canonical internal split

Each migrated entity has **two import paths**:

| Path | Purpose | Who imports it |
|------|---------|----------------|
| `plugins/<plugin>/model/` (public) | Re-export proxy — type aliases only | Host code; other plugins; external (OSS) callers |
| `plugins/<plugin>/internal/model/` (canonical) | Real declaration — structs, methods, generator output | Plugin-internal callers only |

**Why two paths (Go's `internal/` visibility rule).** A Go `internal/`
directory is only importable by packages rooted at the same parent.
`.../plugins/weft-local/internal/model` is rooted at `.../plugins/weft-local/`,
so any package under the plugin can import it — but host code (rooted at the
module root) **cannot** (`use of internal package not allowed`). The fix is a
**public proxy package** at `plugins/<plugin>/model/` (top-level under the
plugin root, so it *can* import its sibling `internal/model`). The proxy is the
smallest possible re-export surface — type aliases, const re-exports, one-line
function trampolines:

```go
// plugins/weft-local/model/task.go (public proxy)
package model

import internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"

type Task = internalmodel.Task
type TaskStatus = internalmodel.TaskStatus
const StatusTodo = internalmodel.StatusTodo
// ... one alias / const / var per exported symbol
```

```go
// internal/model/task.go (host bridge — added mid-migration, deleted at the end)
package model

import weftlocalmodel "wefthq.dev/weft/plugins/weft-local/model"

type Task = weftlocalmodel.Task
// ... mirror of every symbol the public proxy exposes
```

After the host bridge is deleted, **the public proxy stays** — it is the
permanent public import path for non-plugin callers (external callers, other
plugins, host CLI/MCP). Plugin-internal callers stay on the
canonical path so the proxy stays minimal and no dependency cycle can form.

## 3. Extraction phases

Each entity vertical runs the same shape; only the entity name and the
per-field reconciliation differ.

- **Phase 0 — Audit + design.** Per-field drift audit (§4); a consolidated
  design that becomes the primer for every later step; a cross-repo
  write-access pre-flight before any cross-repo PR pair lands.
- **Phase 1 — Shared-infrastructure relocation.** Relocate any handler library
  that belongs at the plugin home; extract anything that architecturally
  belongs in another repo, paired with the cross-repo import update.
- **Phase 2 — Plugin model becomes canonical.** Reshape the plugin's canonical
  model to the union of every field either side needs (per the audit); then
  replace the host's model files with the type-alias bridge and create the
  public proxy.
- **Phase 3 — Storage migration.** Add the per-plugin migration runner and
  ledger (§6) non-destructively; only after that, delete host storage code that
  is **confirmed** redundant (§7).
- **Phase 4 — Service migration.** For a small surface, move the service in one
  shot. For a large surface with many callers, use the same
  **bridge → consumer-migrate → alias-delete → impl-delete → adapter-cleanup**
  sequence as the model migration — collapsing those steps produces giant,
  unreviewable PRs.
- **Phase 5 — Consumer migration + bridge delete.** Migrate consumers off the
  bridge in parallel, isolated-worktree batches. The storage-side consumers
  must land before the bridge is deleted, or host storage stops compiling. A
  final sweep catches consumers importing under a non-default alias (§5). Then
  delete the bridge, gated on §5 returning zero.
- **Phase 6 — Parity, allowlist cleanup, revert rehearsal.** Extend the
  cross-mode parity suite (§8); prune now-dead purity-allowlist entries
  (monotonic — the allowlist only shrinks); measure revert RTO (§9).
- **Phase 7 — Document + sign-off.** Update this pattern doc if the pattern
  itself evolved; get explicit architecture-owner sign-off before the next
  vertical.

## 4. Drift-audit methodology

For every top-level type, constant, and field in the entity's host and plugin
declarations, classify and act:

| Class | Meaning | Action |
|-------|---------|--------|
| **same** | Identical signature, JSON tag, semantics | None |
| **plugin-only** | In plugin, absent in host | Keep — additive when the bridge picks it up |
| **host-only** | In host, absent in plugin | Port forward into the plugin before the bridge lands |
| **diverged** | Both have it but type/tag/semantics differ | Per-field decision, documented in the audit |

The default recommendation is **plugin-wins** unless evidence forces otherwise:
the plugin home is where the entity lives long-term. Record the entity's exported
**symbol set** (types + status constants + helpers) in the audit — the pre-merge
gate (§5) reuses it, and it rarely changes after the bridge lands.

## 5. Consumer-graph gating (alias-aware)

The pre-merge gate that guards the bridge delete must be **alias-aware**. A
naive `rg -l '.../internal/model' | xargs grep -l 'Task'` misses any file that
imports the host model under a non-default alias
(`import coremodel "wefthq.dev/weft/internal/model"`). Deleting the bridge with
such callers still live breaks the build.

Iterate every plausible import alias × the entity's exported symbol set: list
the importers of the host model package, extract each file's actual import alias,
and check for any reference to a bridged symbol via that alias. After the final
sweep, the gate must return zero hits outside the bridge files themselves. Run it
during sweep planning, as a pre-merge check on the bridge delete, and as cheap
post-deploy insurance.

**Word-boundary refinement.** A shell `grep -q "\b${a}\.${sym}\b"` false-positives
on substrings: the literal `model.Release` is a substring of
`weftlocalmodel.Release`, so a file already migrated to the `weftlocalmodel`
alias is wrongly reported as an unmigrated bridge consumer. Use a PCRE2
negative-lookbehind instead so the plugin alias prefix is excluded:

```bash
# Instead of:  grep -q "\b${a}\.${sym}\b" "$f"
# Use:         rg -q "(?<![a-zA-Z0-9_])(?<!weftlocal)${a}\.${sym}\b" "$f"
```

Lock the corrected gate snippet into the entity's audit doc so every step runs
the same gate.

## 6. Storage migration cohabitation

When host and plugin both run migrations against the **same** SQLite file, they
must not collide on migration numbers, mutate each other's bookkeeping, or run
twice.

**Per-plugin ledger table.** Each plugin owns its own ledger, its name folded in
at build time (a Go `const`, so the SQL is injection-safe):

```sql
CREATE TABLE IF NOT EXISTS _weft_plugin_<plugin_name>_migrations (
  name        TEXT PRIMARY KEY,
  applied_at  TEXT NOT NULL
);
```

**Go-coded runner with idempotent steps**, not a file-scanning "apply-in-order-
and-bump-version" runner:

```go
type CohabitationStep struct {
    Name   string
    Verify func(db *sql.DB) error // idempotent
}

func Run(db *sql.DB) error {
    ensureLedger(db)
    for _, step := range Steps {
        if applied, _ := isStepApplied(db, step.Name); applied { continue }
        if err := step.Verify(db); err != nil { return err }
        recordStep(db, step.Name)
    }
    return nil
}
```

- Plugin steps are **named**, host steps are **numbered** — disjoint namespaces
  by construction, so no collision.
- Idempotency is enforced in code via the ledger, not a brittle version bump.
- The Go `migrateVxxToVyy` steps and the schema constants are the only DDL;
  there are no `.sql` copies to keep in sync, and the runner scans none.
- A `Verify` step can do read-only invariant assertions (e.g. "the tasks table
  has the lifecycle CHECK constraints the migration steps establish") — the
  canary for drift between the host's applied schema and the plugin's
  expectations.
- The plugin runner is a **read-only neighbor** on the host's tables and writes
  **only** its own ledger — it never touches the host's `_weft_meta.schema_version`.

**Wire the runner into *every* production entry point** that opens the embedded
store (not just one), each with its own test, so a new unwired entry point fails
CI.

**Audit *all* processes that open the backing file.** When flipping the
canonical storage authority, migrate every opener together — both the direct
storage-package importers and every `sql.Open` caller:

```bash
rg -l '"wefthq.dev/weft/internal/storage/sqlite"' . --type go   # package importers
rg -l 'sql\.Open\("sqlite' . --type go                          # direct openers
```

A missed opener (e.g. a daemon/scheduler/sync path under `internal/cli/` still
constructing the old store pinned at the prior schema version, while the plugin
migrator has already stamped the DB forward) passes `make test` but hangs the
e2e suite at startup.

**Schema-version slot renumbering (load-bearing).** If the plugin migrator was
developed in parallel with the host and the two assigned **different operations
to the same version-slot numbers**, the plugin's slots must be renumbered to
absorb the host's history before the plugin becomes canonical. Otherwise a DB
the host stamped at version N is seen as "already ≥ N" and the plugin **skips**
migrations the host never actually ran, leaving the schema broken. Renumber so
each slot's operation matches what a DB at that version truly contains, shift the
post-transaction repair gate accordingly, and make **every** renumbered step
idempotent (`CREATE TABLE IF NOT EXISTS`; probe columns before `ALTER TABLE ADD`;
probe CHECKs before re-asserting; table rebuilds short-circuit when the target
shape is already present). Only renumber when the slot *operations* diverged; if
the slots match from day one, no renumber is needed.

## 7. Conservative deletion judgment

Before deleting a host file in any step:

1. **Confirm zero production callers** of its exported symbols.
2. **Confirm its tests have substitute coverage at the same boundary** in the
   plugin — same `*Store` type, same private-function coverage. Plugin tests
   over a *different* type do not cover the host package boundary.
3. **Confirm it is not imported for side effects** (init funcs, register-on-import).
4. If any of these is uncertain, **defer** — and document the deferral in the PR
   with concrete unblock criteria.

Conservative deletion is not "skip the work"; it is "do what is safe now and
document the unblocker for the rest."

## 8. Cross-mode parity assertions

The cross-mode parity test (`internal/app/cross_mode_parity_test.go`) is the
canonical "who owns this surface in each mode?" checker. Extend it per entity,
one top-level `TestCrossModeParity_<Entity>_*` function per invariant so a single
failure points at the exact regression:

1. **`<Entity>_HostModelAbsent`** — the host model files do **not** exist (a new
   one would silently shadow the plugin's canonical home).
2. **`<Entity>_PluginProxyExists`** — the public proxy IS present (deleting it
   forces consumers back into the plugin `internal/` tree).
3. **`<Entity>_CanonicalImplExists`** — the canonical implementation IS present.
4. **`<Entity>_TypeIdentityPreserved`** — reflect-based field-shape/type/count
   check over the proxy type.
5. **`<Entity>_MigrationRunnerInvoked`** — a side-effect probe that opening the
   store recorded steps in the per-plugin ledger (SQL count, no internal import).
6. **`<Entity>_BundleToolOwnership`** — the entity's `bundle.tools[]` owner per
   mode matches the expected-ownership table.

Where the host service or storage for an entity must not exist, add
`<Entity>_ServiceLivesInPluginOnly` / `<Entity>_HostSqliteAbsent` assertions in
the same file.

## 9. Revert rehearsal protocol

Prove the whole release set can be reverted to the prior deploy commit in under
30 minutes wall-clock — "decision to revert" to "build + lint + full test suite
green on the reverted tree" — so the rollback path is known to work if
production fires.

**Prefer a single atomic `git reset --hard <prior-deploy-commit>`** over a
per-PR `git revert` loop:

1. **Atomicity** — one command, far less surface for mid-revert failure.
2. **Faithful to the deploy artifact** — produces the literal prior-deploy tree,
   not a "HEAD minus N PRs" tree that can drift if PRs re-touched shared files.
3. **Audit observability** — `git reflog` shows the two moves cleanly.

For a real rollback (not rehearsal), do the same reset on a `revert/<release>`
branch, push with `--force-with-lease`, and land an operator-approved merge PR —
**never force-push `main`**.

```bash
# Run in an isolated worktree, NEVER the main checkout; non-destructive.
date -u                                  # START
git reset --hard <prior-deploy-commit>
make lint-core-purity                    # must be clean
go build ./...                           # must build
go test -count=1 ./...                   # must pass on the reverted tree
date -u                                  # END
git reset --hard <current-main-head>     # restore the worktree
```

The dominant cost is `go test -count=1` — the **test-suite wall clock sets the
RTO floor**; revert-window size (PR count / file count) is structurally
irrelevant because `git reset` is index-only. Every measured rehearsal has
landed well inside the 30-minute envelope. The rehearsal also doubles as a drift
check: after the reset the worktree should be byte-identical to the prior-deploy
commit (modulo `.git/`) — any phantom artifact (a leftover migration runner, an
orphaned import path, an applied schema migration the prior version wouldn't
know about) means the batched-PR structure did not compose cleanly, and warrants
a follow-up to find which step introduced non-reverting state.

## Related

- [architecture.md § The entity-vertical pattern](../architecture.md#the-entity-vertical-pattern-why-the-near-duplication-is-deliberate)
  — why the host/plugin near-duplication is deliberate.
- [`domain-extraction-final-state.md`](./domain-extraction-final-state.md) — the
  host-purity outcome this pattern builds on.
- [`CONTRIBUTING.md § Core domain neutrality`](../../CONTRIBUTING.md#core-domain-neutrality)
  — the purity guard that keeps SDLC vocabulary out of the host.
