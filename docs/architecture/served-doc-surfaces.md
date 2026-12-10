# Served documentation invocation surfaces

The operator decided on 2026-09-16 to render documentation per surface at
runtime. Each topic has one source body. Registration stores that source;
lookup selects the winning owner and current source before rendering. MCP
readers get `tasks action=create ...`; CLI readers get
`weft tasks create --project-id ...`.

The decision's rationale is:

showing BOTH invocations in every body was rejected because it doubles every example and degrades the MCP reader's text, which is currently correct for them. Leaving the prose MCP-only with the CLI error as the only bridge was rejected because a CLI user reading the docs is still instructed to type something that cannot work, and learns the correct form only by failing first.

## Source contract

Use Go-template invocation markup for shared tool invocations:

```
{{invoke "tasks" "create" "project_id" "\"<id>\"" "name" "\"X\""}}
```

The first two strings are the tool and action. Remaining strings are pairs of
parameter names and MCP value literals. Keeping the value literal retains MCP
string quoting, booleans, numbers, and JSON. CLI rendering maps underscores in
parameter names to hyphens, retains action names (including underscores),
quotes shell values, and emits boolean flags with `=true` or `=false`.
The renderer does not execute commands or infer provider-specific schema changes.

`docs.GetForSurface` wraps `GetExcluding` source resolution. Overrides, core
embeds, plugin embeds, content snapshots, and live plugin reads all go through
the same rendering step. Both app-boot registration and the manifest-only CLI
scan retain source markup, so neither can cache the wrong surface. The MCP
`DocsTool` resolves bare and namespaced topics from one registry catalog. Runtime parse/render
errors name the topic and return an error; they never serve raw markup as a
fallback. Topic names and descriptions contain no invocation bodies, so
`TopicsExcluding` remains shared surface-independent metadata.

Operations explicitly requiring a terminal or checkout remain CLI instructions
on either surface: the release deployment ceremony, worker/scheduler commands,
CLI dispatch/watch, plugin installation, and doc-region commands. These are not
converted into invented MCP equivalents. Historical CLI error quotations also
remain literal. Shared documentation locators and tool calls use markup.

## Guards and verification

`TestShippedTopicsRenderBothSurfaces` scans every Markdown body in
`sdlc-contract/docs`, `plugins/weft-local/docs`, `internal/mcp/docs`, and the
actual bundled staging directory. It rejects unmarked MCP invocations and
requires each body to render on both surfaces. It runs in `make check` through
`go test`; malformed invocation markup fails the test naming the topic.
`TestDocsToolSurfaceReads` and `TestDocsToolShippedSurfaceReads` exercise actual
MCP tool reads, including the namespaced plugin path and staged bytes.

`tools/audit-doc-invocations/main.py` reports MCP syntax, CLI syntax, and markup
counts across all three source locations. It reads entire files and uses
whitespace patterns that span newlines, including CLI backslash continuations;
its positive controls deliberately wrap invocations. Use `--ref` for a baseline
inventory. Counts measure invocation starts, not completeness or provider
schema validity. CLI-only examples are included in the inventory.

The CLI rejects MCP-style argv before app initialization and again on generated
help-only parents. The error names the CLI form and propagates to exit status 1.
It never dispatches the suggestion. `docs get` accepts either a single positional
topic or `--topic`; conflicting names and extra positionals fail.

For edits to `sdlc-contract/docs` or `plugins/weft-local/docs`, run
`make stage-bundled-package` and render the staged bodies on both surfaces with
`TestShippedTopicsRenderBothSurfaces`. Then rebuild the host and prove its bundled
arm under an isolated HOME **and isolated project**, with a scratch bundled cache.
Redirecting HOME alone leaves project-local plugins and `.weft/docs` overrides
eligible. From the repository root, this example captures one JSON result and
asserts its owner, source and expected staged-source digest before using it:

```bash
make build
repo_root=$(pwd)
doc_proof=$(mktemp -d)
mkdir -p "$doc_proof/home" "$doc_proof/project" "$doc_proof/cache"
expected_sha=$(shasum -a 256 internal/plugin/bundled/staged/weft-local/docs/design-documents.md | awk '{print $1}')
(
  cd "$doc_proof/project" &&
  HOME="$doc_proof/home" WEFT_BUNDLED_PLUGIN_CACHE="$doc_proof/cache" \
    "$repo_root/weft" docs get design-documents --provenance --output json > "$doc_proof/result.json"
) &&
jq -e --arg sha "$expected_sha" '
  .provenance.owner == "weft-local" and
  .provenance.source == "bundled" and
  .provenance.source_sha256 == $sha and
  .provenance.bundled_comparison == "same"
' "$doc_proof/result.json"
```

Retain the JSON as evidence; `.content` is the rendered CLI body. A failed owner
or source assertion requires diagnosing the selected provider, not concluding
that the host edit failed to land. Host-embedded documentation requires rebuild
and a `core` owner/source assertion instead. Architecture pages under `docs/**`
are neither staged plugin topics nor host-embedded topics. The generated core
transport topic also requires `make generate-served-docs`. Commit source and
any generated copies together. `verify-generated` compares to HEAD, so its final
successful run must follow that local commit.

## Provenance contract

[ADR 0013](../adr/0013-documentation-precedence-and-provenance.md) records ranked
plugin selection and its boundaries. `weft docs list` includes `OWNER` and
`SOURCE` (JSON: `owner`, `source`). Ordinary `weft docs get` still emits the body.
Text `weft docs get <topic> --provenance` emits only a provenance JSON block;
adding `--output json` returns one object with `content` and `provenance`.
Diagnostics never prepend a header to the unflagged document output.

| Provenance field | Contract |
|---|---|
| `topic` | Requested topic name |
| `owner` | Plugin name, `core`, `override`, or `unowned` for legacy ownerless entries |
| `source` | `project`, `user` (including installed), `embedded`, `bundled`, `core`, `override`, or `legacy` |
| `source_rank` | Plugin rank 4/3/2/1; null for core, override and unknown legacy rank |
| `resolved_path` | Selected disk path or `embed://` locator; omitted if unavailable |
| `read_mode` | `live`, `embedded`, or `snapshot` |
| `fallback_reason` | Read error when a registered snapshot supplies the body; otherwise omitted |
| `source_sha256` | SHA-256 of exact selected source bytes, before rendering |
| `rendered_sha256` | SHA-256 of the CLI-rendered body from those same selected bytes |
| `revision_status` | `unknown`; no revision value field is shipped |
| `revision_reason` | Explains the absence of an attestation binding body to revision |
| `bundled_comparison` | `same`, `different`, `unavailable`, or `ambiguous` against immutable host-packaged source bytes |
| `bundled_reference` | Unique reference's `owner`, `resolved_path`, `source_sha256`; omitted without a unique readable reference |
| `comparison_reason` | Explanation for unavailable/ambiguous comparison; otherwise omitted |

Content and digests derive from one selected-source read. Compare
`source_sha256` only to a source hash (including
`bundled_reference.source_sha256`); compare `rendered_sha256` only to a rendered
hash for the same surface. An installed provider's body without invocation markup can have equal
source/rendered hashes, while a bundled body containing markup has different
ones. Cross-comparing those hash types produces false evidence.

A bundled digest match proves byte equality to this host's packaged reference,
not a Git revision. An installed provider's dependency pin does not attest
separately installed Markdown. `bundled_comparison` diagnoses divergence without claiming
which body is newer. The reference is independent of discovery winners and the
writable materialized cache. CLI provenance does not identify the build or
registry used by another live MCP session.

## Shared documentation propagation and installed-provider lag

1. Edit `sdlc-contract/docs` in weft OSS, stage the affected bundled assets, and
   merge source and artifacts to weft main.
2. A rebuilt weft host carries the new packaged reference. Higher-precedence
   installed documentation still wins ordinary topic resolution.
3. An installed provider that vendors the contract separately must re-vendor it,
   release, and be reinstalled or updated (`weft plugin install`) before its
   copy changes.
4. `weft docs get` discovers the installed provider and serves its updated body.
   Existing MCP sessions refresh already-registered manifests on documentation
   requests; new plugin inventory requires a restart.

For such a provider the lag is **unbounded until it ships and then
operator-dependent until installation or update**. No process restart can repair
a stale installed pin. Shared source ownership prevents independent authorship
drift, but does not synchronize installed copies. The host makes that lag
observable; it does not control another provider's vendoring or release policy.

## Live MCP topic sets

MCP documentation refreshes the topic set from already-registered manifests on
`docs list` and `docs get`, without discovery, component reconciliation, subprocess
startup, or bundled-cache materialization. The measured manifest read/parse cost
was approximately 0.52 ms (about 1–1.5 ms for 1–3 plugins), versus 11.6 ms for
`DiscoverAll`, which also materializes cache assets. These measurements exclude
body admission and directory checks. There is no TTL or mtime/size guard:
same-size edits with preserved timestamps must work.

Refresh replaces declarations, descriptions and paths within exactly one
owner/tier/rank. Registration (`RegisterPluginTopicWithSource` in
`internal/mcp/docs/registry.go`) upserts on `(owner, topic)`, keeping exactly one
row; an older account described it as first-write-wins, which was the pre-fix
behaviour. Both bare and qualified forms use one captured registry catalog;
body reads remain live and fall back to the registered snapshot, including an
empty snapshot. Manifest read/parse or identity failures retain the last set.
A still-declared topic whose new body cannot be read retains its previous body;
a newly declared topic with no readable initial body is not admitted (ADR 0013).
The list reports incomplete admission and retries on subsequent requests.

Each registered owner has one compact status line, followed by one scope line.
Status vocabulary is separate from body provenance but uses the same read and
revision terms. Examples (timestamps and digests abbreviated here):

```text
CURRENT example [user] read_mode=live snapshot_at=<time> source_sha256=<digest> fallback_reason="" revision_status=unknown revision_reason="No revision attestation binds this manifest to a source revision."
SNAPSHOT example [user] read_mode=snapshot snapshot_at=<last-success> source_sha256=<digest> fallback_reason="manifest read failed" revision_status=unknown revision_reason="No revision attestation binds this manifest to a source revision."
INDETERMINATE example [user] read_mode=snapshot snapshot_at=unknown source_sha256=unknown fallback_reason="manifest path unavailable; restart required" revision_status=unknown revision_reason="No revision attestation binds this manifest to a source revision."
BUILD-BOUND example [embedded] read_mode=embedded snapshot_at=unknown source_sha256=unknown fallback_reason="host-embedded manifest" revision_status=unknown revision_reason="No revision attestation binds this manifest to a source revision."
Scope: SNAPSHOT plugin inventory snapshot_at=<baseline-time>; registered manifests only; plugin discovery is a boot snapshot; checks detect directory-entry changes only; restart to rediscover plugins.
Scope: INDETERMINATE plugin inventory snapshot_at=unknown; registered manifests only; plugin discovery is a boot snapshot; checks detect directory-entry changes only; restart to rediscover plugins.
```

`snapshot_at` records the last successful read and parse of the recorded manifest,
not the time of the latest refresh attempt. It is `unknown` until the first successful
observation; `source_sha256` is also `unknown` when no manifest digest is available. The manager's boot manifest has no recorded read time: failure before
that first observation is INDETERMINATE, never CURRENT. Later failures preserve
the last successful observation, not a newly synthesized timestamp. Partial body
admission is SNAPSHOT with `read_mode=snapshot` and an explicit incomplete-set
reason. `read_mode` describes the served BODY set; `snapshot_at` and
`source_sha256` describe the MANIFEST observation. A live manifest read can
therefore update both observation fields while the body set remains degraded. Embedded manifests are BUILD-BOUND and never
claim a disk refresh or indeterminate build binding.

The scope line's `snapshot_at` records successful baseline enumeration in
`RegisterManagedPluginDocs`, formatted through `core/timefmt.Format`; it stays fixed
across requests. If baseline enumeration fails, HOME is unavailable, or the project
root is unknown, the baseline age is `unknown` and the scope is INDETERMINATE.
The two scope examples above are alternatives, not two lines in one response.

The residual boundary is **plugin inventory discovery**. Manifest refresh closes
all three topic arms: changed descriptions, added topics, and removed topics within
a registered plugin. It does not discover a newly installed or uninstalled plugin. A directory-entry check
of the recorded project and user plugin roots names additions/removals and says
restart is required; enumeration errors are INDETERMINATE. It cannot detect every
inventory change: a manifest introduced into an existing directory, an
unregistered plugin identity change, or a same-name directory replacement can
escape enumeration. Registered identity changes require restart. Removing a
registered directory preserves fallback documentation until restart. Global
registry operations are synchronized, with all source I/O outside its lock;
process-global registration still does not provide multi-project isolation.

The CLI `weft docs list` runs in a fresh process and calls
`app.RegisterDiscoveredPluginDocs(projectRoot())` from
[`internal/cli/docs.go`](../../internal/cli/docs.go). The
`RegisterDiscoveredPluginDocs` function in
[`internal/app/app_bundles.go`](../../internal/app/app_bundles.go)
calls `DiscoverAll` once per invocation. Its topic-set
currency comes from that process lifetime, so it needs no MCP snapshot status
rendering and performs no second refresh scan.
