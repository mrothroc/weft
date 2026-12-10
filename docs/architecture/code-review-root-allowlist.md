# Code-review root allowlist

`code action=review` reads caller-supplied files off disk and is reachable by an
LLM agent over MCP/stdio. To stop an out-of-root read (an absolute `/etc/passwd`
would otherwise be honored), every reviewed file is confined to an **effective
root**, and a caller-supplied `root` parameter is honored only after it clears an
allowlist. This document describes how that allowlist is resolved.

The logic lives in `plugins/weft-local/`:
`reviewRootResolvedIfAllowed` (`handlers_code.go`) decides admission;
`initReviewRootAllowlist` (`plugin.go`) freezes the trusted boundary at
construction.

`docs_current` shares this admission decision through
[`DaemonCapabilities.ResolveGateRoot`](../../plugins/weft-local/daemoncap.go).
This reuse avoids a second, drifting notion of a trusted repository. It also
means allowlist expansion authorizes documentation generator execution, not
only review reads. Its evidence contract and refusal guidance are maintained
in [`gatecatalog.Entries`](../../plugins/weft-local/internal/gatecatalog/catalog.go)
and generated into `weft gate run --help`.

Ordinary worker evidence is not an attestation of a lease. `docs_current` also
accepts a separately authenticated, host-registered exact root while its lease
is live; see [attested lease roots](attested-lease-roots.md). This does not widen
the review allowlist or the code-review read surface. Operators configuring
review roots should choose a dedicated parent deliberately rather than trust
the entire system temporary directory. Verification and
acceptance checking retain their existing root policy; this change does not
extend the allowlist to those gates.

## The allowlist roots

The trusted, operator-configured roots are:

- **the project root** — `WEFT_PROJECT_ROOT` / `WithProjectRoot`, the daemon's
  frozen-at-startup checkout; and
- **`review_roots`** — the additive `WithReviewRoots` allowlist.

Each is symlink-resolved **once** at construction and cached in its canonical
(absolute + `EvalSymlinks`) form. Freezing at startup is deliberate: a symlink
repointed at runtime cannot widen the admitted set. Resolution is fail-closed —
an unresolvable root is dropped (or recorded as an error for the project root),
never cached as an unverified path.

## Resolution rule for a caller-supplied `root`

A candidate `root` (which MUST be absolute) is admitted when **any** of these
hold; it is rejected otherwise:

1. **Lexical containment.** Its canonical form equals, or is nested under, the
   project root or a `review_roots` entry (component-wise via `pathutil.Within`,
   so `/tmp/foo` does not admit `/tmp/foobar`).

2. **Linked git worktree of an allowlisted repo.** A git worktree lives
   *outside* the primary checkout's tree (`…/weft-wt/<name>` for a checkout at
   `…/weft`), so it fails rule 1 — yet it is the **same repository**, and
   reviewing it is in scope. Worktree isolation is the required parallel-agent
   pattern, so this case must work without the operator widening the allowlist by
   hand for every worktree.

   Admission is decided by the **shared git-common-dir**: at construction the
   plugin records the canonical `git rev-parse --git-common-dir` of each
   allowlist root that is inside a git repository (`allowlistGitCommonDirs`). A
   candidate whose own git-common-dir matches one of those is admitted. A linked
   worktree and its primary checkout share one common `.git` directory, so this
   proves "same repo" exactly — an unrelated repository has a *different*
   common-dir, and a non-repo path has *none*, so both are still rejected. The
   check fails closed on any git error.

**Containment is preserved either way.** The confinement anchor for the reviewed
`code_files` is always the single canonical resolution of the candidate `root`
itself — for a worktree that is the worktree directory, never the whole shared
repository. A file under the primary checkout but outside the admitted worktree
is still rejected with `escapes the review root`. The untrusted candidate is
resolved fresh per request and that exact resolved value is used as the anchor,
closing the TOCTOU window where an approved symlink could be repointed before the
files are read.

## Why not just add each worktree path to `review_roots`?

That would require the operator to enumerate every ephemeral worktree by hand and
would relax the boundary to a set of prefixes. The git-common-dir rule keeps the
boundary tight ("a worktree of an allowed repo is the same repo") while admitting
the worktrees automatically. It does **not** relax the allowlist to a parent
prefix that could swallow unrelated directories.
