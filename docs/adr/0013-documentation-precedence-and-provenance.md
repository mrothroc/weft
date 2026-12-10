# ADR 0013 — Documentation precedence and provenance

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

- **Status:** Accepted; operator-ratified 2026-09-21
- **Date:** 2026-09-20
- **Decider:** implementing Codex agent for an internal weft task,
  supervised by reviewing agent `ah-docprov-2015`; operator ratified the record
  on 2026-09-21 after release AH's capstone verified the behaviour.
- **Related:** an internal release (AH); PR #1159 (`847c1937`), with the
  topic-set and inventory-age follow-ons in #1162 (`37ce23cf`) and #1163
  (`7bb162d3`); capstone #1166 (`5e904125`), arm
  `04_<task>_doc_rank_and_provenance`.
- **Related:** KB `d6d74de0-e11e-4fca-8dfd-ad9fad6b689c` (operator, 2026-08-18),
  which settles the cloud vendoring arrangement this ADR deliberately does not
  reopen.

## Context

A shared documentation edit in weft can be hidden by an installed hosted provider plugin's
older vendored body. Restarting the host cannot update that installed asset.
Three ordering defects made the selected provider harder to establish:

- Discovery enumeration: `DiscoverAll` puts bundled before embedded for
  same-name metadata-stub replacement. That is correct discovery deduplication,
  but reusing its enumeration for cross-name topic collisions inverted the
  canonical embedded-over-bundled rank.
- Manager map iteration: `loadPluginBundles` registered documentation while
  traversing `PluginManager.AllPlugins`, which ranges over a map. This was
  production-reachable, not latent: installed hosted provider plugin and bundled
  weft-local declare overlapping topics under different plugin names, so
  discovery retains both and registration order could select either body.
- Separate registry arms: embedded-FS registrations were searched before
  content-backed registrations, regardless of source rank. The production
  `cmd/weft` host does not import weft-local, so its init registrations did not
  run there; this third defect affected other importers and tests.

Embedded weft-local DOES declare `bundle.docs`. Same-name DISCOVERY deduplication
removes its metadata stub when the real bundled weft-local survives discovery.
Rank does not enforce that invariant: embedded rank 2 exceeds bundled rank 1.
A refactor must preserve discovery deduplication independently of topic ranking.

The initial ranked implementation also exposed a distinct read-failure defect:
an embedded candidate had no registered snapshot, but its zero-value content
was returned as found after a failed read. `content == ""` cannot distinguish an
intentionally empty snapshot from an absent snapshot. This was a silent-empty
regression, not a fourth discovery-order rule.

## Decision

Retain precedence and serve provenance: project (4) > user/installed (3) >
embedded (2) > bundled (1), with legacy registrations below declared tiers.
Preserve override-directory and core-topic priority. Rank both plugin registry
representations together, independently of enumeration order; resolve equal
ranks with stable lexical metadata ordering. Filter disabled owners before
selection, preserving ownerless legacy registrations. Replace content entries
by owner/topic/tier/rank; a changed path updates metadata rather than accumulating
obsolete entries.

Track snapshot presence explicitly. A selected candidate whose read fails and
has no snapshot returns not-found and logs an error naming topic, owner, tier,
path and cause; it never silently falls through to a lower-ranked provider.
A registered snapshot, including an empty one, remains a valid fallback with
`read_mode=snapshot` and `fallback_reason`. Admission is a separate boundary:
`registerBundleDocs` deliberately skips a failed INITIAL asset read before
registration. Failure reading an ALREADY-SELECTED candidate follows the snapshot
policy above. The resolver does not invent a candidate for an admission failure.

`weft docs list` exposes owner and source. Unflagged `weft docs get` retains its
body output. Text `--provenance` emits provenance only, so it cannot prepend a
header to bytes captured as document evidence. With `--output json`, it returns
one object containing `content` and `provenance`. Content, source digest and
rendered digest derive from one selected-source read.

Compare source bytes against the immutable host-packaged bundled reference,
independently of discovery winners and writable materialized cache. Report
`same`, `different`, `unavailable` or `ambiguous`; no shared-topic allowlist is
needed. Report `revision_status=unknown` with a reason and no revision value
field: no attestation binds the served body to a source revision. A bundled
digest match proves byte equality to THIS host's packaged reference, not a Git
revision. The cloud binary's dependency pin is not document provenance.

This decision is implementable entirely inside the weft OSS repository. KB
`d6d74de0-e11e-4fca-8dfd-ad9fad6b689c` settles the cloud vendoring arrangement
and its two-tier freshness gate; this ADR does not reopen it or change what
the hosted provider vendors.

## Alternatives

- Insertion-ordered precedence-only: rejected because ownership is unstable and
  stale installations remain indistinguishable from missing fixes.
- Host-prefers-bundled for the shared eight: rejected because it silently
  substitutes documentation beneath a higher-precedence provider, potentially
  contradicting that provider's behavior.
- Fall through after a selected source fails without a snapshot: rejected
  because a packaging failure would silently change the authoritative provider.

## Consequences

Operators can identify the served provider and compare it with this host's
packaged bytes without manual file comparison. Divergence does not establish
which body is newer. Compare source hashes with source hashes and rendered
hashes only with rendered hashes for the same surface; invocation markup can
make those hashes differ for one document.

Evidence about a host build must first assert the intended owner and source.
Bundled evidence requires isolated HOME, cache and project directories; HOME
alone cannot exclude a project plugin or documentation override. CLI provenance
describes that invocation, not an unrelated running MCP session.

Shared-source publication does not update an installed hosted provider plugin. Lag is
unbounded until the next cloud deployment and then operator-dependent until
installation/update. Snapshot fallback preserves availability but reports its
read failure. Missing sources without snapshots fail visibly instead of
claiming success with an invented empty body.

Rank-opposed MCP fixtures and rank-removal mutation pin enumeration independence.
The installed-provider mutation proof pins same/different/restored detection.
The process-global registry remains process-global; bounded path replacement
does not provide multi-project isolation.
