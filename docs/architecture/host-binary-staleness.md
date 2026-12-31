# Host binary freshness: provenance and converged installation

The former disjoint `make build` and `make install` targets hid a corrected
host-embedded document for 18 days in September 2026: CLI served the fix while
MCP served the pre-fix body. The guard then compared only executable mtime
against watcher startup. A binary already stale at boot had a negative delta
and passed. Both mechanisms are now addressed.

## One install artifact, two paths

```
make build   -> <repo>/weft
make install -> make build -> copy <repo>/weft to $(INSTALL_DIR)/weft
                             INSTALL_DIR defaults to ~/.local/bin
```

`make install` converges onto `make build`'s artifact and no longer writes a
GOPATH binary. `make build` alone still leaves `$(INSTALL_DIR)/weft` untouched.
That residual direction is covered by source-revision detection: a daemon
executing the installed binary refuses once its recorded revision falls behind
HEAD in its build checkout (any revision difference refuses, including rollback).
After linked worktree removal the surviving repository can supply that comparison.
Neither command restarts an existing daemon. The MCP client's configuration
selects its executable; the CLI's PATH may select another.

Attribute the binary, never the checkout:

```sh
<binary> --version        # linker stamp (cli.Version / developmentBuildRevision)
go version -m <binary>    # automatic VCS evidence; linked development make builds omit it
command -v weft
# For a Claude Code registration:
jq -r '.mcpServers.weft.command' ~/.claude.json
```

Binary provenance and documentation-provider provenance are separate axes.
The guard below classifies the running host; `docs get --provenance` identifies
the source selected for one documentation read. A `current` host can serve a
stale installed plugin body. CLI provenance does not certify another live MCP
session's executable or registry.

Before interpreting a documentation hash as evidence about a host build, assert
the expected owner and source. For example, run this with each identified binary
to inspect a host-embedded topic, retaining each result separately:

```sh
binary=/absolute/path/to/weft
doc_evidence=$(mktemp -d)
mkdir -p "$doc_evidence/home" "$doc_evidence/project" "$doc_evidence/cache"
(
  cd "$doc_evidence/project" &&
  HOME="$doc_evidence/home" WEFT_BUNDLED_PLUGIN_CACHE="$doc_evidence/cache" \
    "$binary" docs get platform-overview --provenance --output json > "$doc_evidence/result.json"
) &&
jq -e '.provenance.owner == "core" and .provenance.source == "core"' "$doc_evidence/result.json" &&
jq '.provenance | {source_sha256, rendered_sha256}' "$doc_evidence/result.json"
```

If attribution fails, diagnose the selected provider before interpreting its
digest as host-build evidence. Compare `source_sha256` only with source hashes;
compare `rendered_sha256` only with rendered hashes for the same surface.
Never compare a rendered digest with a source digest: invocation markup can
legitimately make them differ. Equal topic hashes do not establish identical
binaries or revisions. For bundled topics, assert the expected plugin owner and
`source=bundled` using the
[isolated bundled proof](served-doc-surfaces.md#guards-and-verification).

## Ordered, three-state guard

`internal/mcp/stale_binary.go` and `stale_binary_provenance.go` classify enabled
watchers as `current`, `stale`, or `unverifiable`. Both refusal states return
`error: "daemon_stale"`, `IsError: true`, and prevent the inner handler running.

1. Explicit `WEFT_MCP_DISABLE_STALENESS_CHECK=1` opts out with a stderr warning; no other value disables.
   This is `disabled`, never `current`.
2. A disk mtime more than two seconds after startup means
   `stale/binary_rebuilt_after_start`, in **every** mode. This check comes first:
   running build information describes the old image after replacement and can
   still match HEAD. The timestamp predicate intentionally remains, so an
   “expect zero occurrences” scan would be wrong.
3. Failed executable lookup or stat means `unverifiable/executable_unavailable`.
   This deliberately reverses the previous fail-open behavior.
4. When either development linker field is present, require a valid revision
   and an explicit `true` or `false` dirtiness flag. Incomplete or malformed
   evidence yields `unverifiable/build_provenance_invalid`; invalid is not absent.
5. In that path, supplied VCS identity must also be valid. Valid revision
   authorities must agree, or return `unverifiable/build_provenance_conflict`.
   Matching VCS identity also requires explicit valid dirtiness evidence;
   differing dirtiness flags return `unverifiable/build_provenance_conflict`.
   Contradictory duplicate settings are invalid. These checks precede
   distribution admission: no authority silently wins.
6. Resolve the agreed revision, or the sole valid authority. Without development
   stamps, preserve the existing policy: source-bound builds lacking build
   information, Git identity or a valid revision return
   `unverifiable/build_provenance_missing`. Legacy modified-field parsing is
   unchanged.
7. Agreed dirty authorities, or a sole accepted dirty authority, yield
   `unverifiable/dirty_build`, including distributions. Dirtiness disagreement
   is a provenance conflict, not an agreed dirty build.
8. An affirmatively identified distribution is now current: local-source
   comparison is inapplicable, not an unanswered check resolved to pass.
9. Source-bound builds recover their root from the absolute compiler-recorded
   filename via `runtime.Caller`. Unknown roots yield
   `unverifiable/source_root_unknown`. Missing roots without a usable linked origin
   yield `source_missing`. A wrong Git toplevel yields `source_repository_invalid`.
   Only confirmed linked removal permits the repository comparison below.
   Git failure, timeout or
   malformed output yields `unverifiable/source_probe_failed`.
10. Any required source tip differing from the resolved build revision yields
    `stale/source_revision_mismatch`, even when binary mtime predates startup.
    Otherwise the build is `current`. Current-tree dirtiness is not probed.

`TestStaleBinaryWatcher_ReleaseLinkerStamp` enforces the Makefile-to-symbol coupling by extracting the release recipe’s stamp and testing it in a linked subprocess on every normal test run.

Affirmative distribution provenance is either the package string
`distributionBuild=release`, stamped only by `stage-and-build-host` (used by
release CI and `release-snapshot`), or a released `debug.BuildInfo.Main.Version`
with a nonempty `Main.Sum` and without a local replacement. A clean local build
at a Git tag under Go 1.24.4 measured `Main.Version=v1.2.3` but an empty
`Main.Sum`; the proxy-installed linter measured `v2.11.4` with an `h1:` checksum.
Version alone is therefore insufficient: it would exempt local tagged builds
from source comparison and recreate the blind spot. Neither `-trimpath` nor absent source selects this
mode. Versioned module installations need no VCS settings; released artifacts
need no source checkout or Git on the receiving machine. This is not an
attestation of official origin or newest upstream release. `go run` and `go test`
receive the same policy: absent required provenance refuses unless explicitly
opted out. Production has no test-filename exemption.

### Removing a linked build worktree

Development host builds can record an additional linker string,
`developmentBuildLinkedSource`. A file marker alone cannot identify a linked
worktree. The build checks its physical root and private Git directory under
the common directory's `worktrees`, and records those paths, common directory
device and inode, and both the linked and primary branch names (or detached
markers). This record locates the source. Revision and dirtiness still come
from the existing build authorities. Malformed records refuse as
`build_provenance_invalid`. A build without a record still requires its checkout.

While the build checkout exists its own HEAD governs, even if the primary
checkout differs. After `git worktree remove`, a clean install can remain
current even on cold start. Git must report the checkout missing, both
compiler and physical paths and the private registration must be absent,
and the original common Git directory must retain its identity. A moved
worktree or a registration left by incomplete cleanup fails verification.

The guard compares the full build revision with the primary HEAD and every
local branch recorded at build time. **All must match.** An advanced branch
refuses even if the primary checkout switches back to the old commit.
A deleted required branch makes the probe unverifiable. A detached worktree
leaves no private HEAD to follow after removal. For a temporary install,
building detached at the primary tip avoids relying on a temporary branch.
The guard neither fetches upstream nor treats the presence of an old object
as proof of currency.

If the repository is gone, `source_missing` still refuses. Restore access
or run `make install` from a clean checkout of the intended revision and
fully exit and relaunch the MCP client. Existing installations need a rebuild
and relaunch to gain the new record. If the primary has advanced, rebuild
from the new tip before relaunching.

### Development build evidence

With pinned Go 1.24.4, Git discovery recognizes a `.git` directory but ignores
linked worktrees' `.git` files. A sibling linked worktree gets no automatic VCS
metadata, even with `-buildvcs=true`; a nested one instead gets its enclosing
checkout's revision, dirtiness and module pseudo-version. Newer Go can recognize
the file, so this is a measured toolchain behavior, not a universal Git limit.

Development `make build` uses `internal/scripts/development-go-build` for the
host, staged bundled weft-local and standalone weft-local. After clearing inherited
`GIT_*` variables, the helper asks Git for the build directory's own toplevel.
Automatic stamping is enabled (`-buildvcs=auto`) only when that toplevel's `.git`
is a directory. File markers, missing repositories and failed probes select
`-buildvcs=false`. These targets own the policy, overriding GOFLAGS's buildvcs
setting. Ordinary clones retain correct metadata; linked builds conservatively
omit it even on newer Go. Plugin protocol `main.Version` remains linker-stamped.

The development host's single source of identity is the linker revision/dirtiness
pair sampled from its own Git checkout immediately before compilation. The
recipe includes staged, unstaged and non-ignored untracked changes; ignored
outputs do not count. Revision failure leaves both stamps empty; status failure
supplies unknown dirtiness and refuses. Correct automatic VCS evidence can
corroborate this pair, and disagreement still refuses with
`build_provenance_conflict`. Malformed evidence remains `build_provenance_invalid`.
No runtime refusal predicate is weakened. `make install` copies the same artifact.
Concurrent changes between the two observations can still correctly refuse.

Omitting native metadata has visible diagnostic consequences in linked builds:
applicable installed-plugin assessments report `host_version_unavailable`
(UNVERIFIABLE, exit 2), because Go's Main.Version is `(devel)`. A bundled-only
assessment remains NOT_APPLICABLE. `install --check-assets` reports revision
`unknown` and `binary_stamp=absent`; asset comparisons and their exits are
unchanged. The plugin comparator cannot observe host dirtiness without native
`vcs.modified`; MCP still refuses a dirty development linker stamp. Plugin-side
native dirtiness remains observable. CLI Version is not substituted for a Go
module version. Ordinary-clone diagnostics retain native revision and dirtiness.

This invariant covers development make-built hosts. Raw e2e TestMain and AA/AE/AF
fallback builds can still stamp an enclosing checkout and normally opt out of
freshness. AH's sibling make fixture uses the policy but does not distinguish the
nested defect. `stage-and-build-host`, release snapshots/CI and plugin source
installation retain raw build behavior; nested local builds on those paths may
still carry enclosing metadata. Release hosts use distribution admission rather
than the development pair. Arbitrary installers and release provenance are
outside this invariant.

The real-build regression creates divergent nested and sibling linked worktrees,
checks the actual pinned toolchain in all three outputs, and exercises production
MCP guard/decorator code. Ordinary clone controls preserve native evidence.
Its mandatory original-recipe bypass goes RED with a provenance conflict;
dirty-input and advanced-HEAD controls prove refusal. The explicitly guarded
RedispatchRecordedEngine capstone checks the response freshness envelope when
WEFT_CAPSTONE_BINARY selects a clean development make-built host; ordinary e2e
runs retain TestMain's opt-out and are not freshness acceptance evidence.

At startup the guard reads in-memory build information and the compiler filename,
looks up the executable, and performs its first evaluation. A healthy source-bound
TTL evaluation costs one executable stat, two directory stats to compare source-root
identity (including symlink aliases), and one Git child:

```sh
git --no-optional-locks -C <recorded-root> rev-parse HEAD --show-toplevel
```

After a missing linked checkout, the guard additionally checks path identities
and runs Git with the explicit common Git directory to resolve HEAD and,
when needed, one `show-ref --verify` for the recorded branches.
The shared Git deadline is five seconds, output is bounded, and inherited `GIT_*` overrides
(including `GIT_DIR`, `GIT_WORK_TREE`, `GIT_INDEX_FILE`) are removed. Git’s C-locale
error distinguishes a missing checkout from other Git failures. Distribution mode
costs one executable stat and no Git child. Within the 30-second TTL there are
zero stats and zero children. All outcomes, including unavailable evidence, are
cached; probes are serialized. Git's internal syscall count depends on its inputs.

`daemon_started` is the watcher construction reference raised to the initial
binary mtime, **not** an OS-measured process birth time. Refusals retain
`binary_modtime`, `daemon_started`, and `recovery_action`, adding `freshness`,
`reason`, `evaluation_mode`, executable/source paths, revisions, build dirtiness,
check time, and PID. Unknown timestamps are empty strings. Every refusal begins
“weft daemon is stale:” and contains “Fully exit and relaunch your MCP client”.
The remedy includes `/mcp reconnect` clarification. A revision mismatch requires
rebuilding/updating the named executable **before** relaunch; relaunch alone does
not fix an already-stale file.

Source: `internal/mcp/stale_binary.go`, `internal/mcp/stale_binary_provenance.go`,
`internal/mcp/stale_binary_linked.go`, and `internal/mcp/daemon_freshness.go`. The states, reason codes and modes are
declared once in `internal/freshness`, and the producers emit only those
declared values. Three mechanisms keep them aligned, replacing the former
generator AST cross-check between switch cases and emission sites, which could
only report that two hand-maintained lists disagreed:

- `internal/freshness`'s own test pins every wire value and asserts each
  enumerator is total and unique.
- `TestStalenessRemedyExhaustiveOverVocabulary` in `internal/mcp` iterates the
  vocabulary and fails if a reason has no remedy case, so a new reason cannot
  silently fall through to the generic remedy.
- `lint-freshness-vocab` fails a bare reason-code literal at any site outside
  `internal/freshness`, and any bare state/reason/mode/scope literal at a
  freshness field or `fail()` call in a file that imports the vocabulary —
  including a comparison or a switch case label, not just an assignment.

<!-- weft:generated id=stale-binary-constants -->
| Category | Value |
|---|---|
| freshness_state | `current` |
| freshness_state | `disabled` |
| freshness_state | `stale` |
| freshness_state | `unverifiable` |
| reason_code | `binary_rebuilt_after_start` |
| reason_code | `build_provenance_conflict` |
| reason_code | `build_provenance_invalid` |
| reason_code | `build_provenance_missing` |
| reason_code | `dirty_build` |
| reason_code | `executable_unavailable` |
| reason_code | `source_missing` |
| reason_code | `source_probe_failed` |
| reason_code | `source_repository_invalid` |
| reason_code | `source_revision_mismatch` |
| reason_code | `source_root_unknown` |
| reason_code | `staleness_check_disabled` |
<!-- /weft:generated id=stale-binary-constants -->

A green `verify-generated` / `doc-regions verify` proves only byte-equality
between a region body and the generator's current output. It does not prove the
generator reads the right source files, and it does not prove the unmarked prose
around the region is current — including the inline reason-code mentions in
numbered rules 1–10, which are derivable in principle but deliberately left as
prose because each is the subject of an ordering-reasoning sentence, and are
therefore not guarded.

## Pervasive response evidence

The **admission-snapshot freshness envelope** is part of
`wrapToolHandlerWithStaleBinaryHardFail`, still the outermost decorator. The order
remains freshness guard → escalation hint → worker-lane injection → capability
gate → handler. The guard calls `status()` once before dispatch and reuses that
snapshot after the inner chain returns, including for calls served from the cache.
Both normal registration and catalog refresh use this same composition.

Every tool result returned through this chain has one host-owned
`daemon_freshness` object. Admitted calls append a separate JSON text content
block. Two consequences have each inverted a real measurement: a probe that reads
only content block `[0]` can read an admitted call as a failure, and the same body
returned by two processes hashes differently because the envelope carries the PID.
Never compare MCP response hashes across processes; compare the envelope-stripped
body, or compare on disk. An example envelope:

```json
{"daemon_freshness":{"freshness":"current","reason":"","evaluation_mode":"source","binary_path":"/example/weft","binary_modtime":"2026-09-20T16:00:00Z","daemon_started":"2026-09-20T16:00:05Z","checked_at":"2026-09-20T16:00:05Z","assessment_scope":"admission_snapshot","cache_ttl_seconds":30,"pid":1234,"currency_scope":"source_revision","currency_notice":""}}
```

An admitted distribution `current` uses the same keys. `reason` stays empty.
`currency_scope` is `image_identity` and `currency_notice` carries the publication
window. That sentence is never written into `reason`.

```json
{"daemon_freshness":{"freshness":"current","reason":"","evaluation_mode":"distribution","binary_path":"/example/weft","binary_modtime":"2026-09-20T16:00:00Z","daemon_started":"2026-09-20T16:00:05Z","checked_at":"2026-09-20T16:00:05Z","assessment_scope":"admission_snapshot","cache_ttl_seconds":30,"pid":1234,"currency_scope":"image_identity","currency_notice":"current means this image was not replaced; it does not mean the binary contains main. Host binaries publish only on v* tags (.github/workflows/release.yml); merge CI verifies and publishes no host binary (.github/workflows/ci.yml)."}}
```

**Appending a block rather than reserializing the payload is what keeps
host document bodies byte-identical.** The freshness decorator leaves `Content[0]`
and every other original block untouched, preserving existing escalation-hint
merging and consumers of `Content[0]`. It copies the result and content slice,
retains metadata and `IsError`, and supports plain text, JSON, empty text,
images/resources, and multiple blocks. Empty content or a nil result gets a
freshness-only result. Freshness is execution evidence, separate from optional
workflow `pattern_guidance`.

Only `current` and `disabled` pass admission. Current has source or distribution
mode and the cached assessment's evidence. Explicit opt-out renders
`freshness=disabled`, `reason=staleness_check_disabled`, and
`evaluation_mode=disabled`; unavailable path and timestamps stay empty strings.
It never invents provenance or renders as current. Its `currency_scope` is
`not_assessed` and `currency_notice` is empty: disabled is not a currency claim.
A nil watcher, used by some internal callers, has the same disabled rendering.

`currency_scope` and `currency_notice` are present on every outcome, so the key
set does not change between current, disabled, stale, and unverifiable.
`currency_scope` is what the assessment established, not a relabel of
`evaluation_mode`. Admitted source `current` is `source_revision`. Admitted
distribution `current` is `image_identity`. A refusal establishes nothing, in
either mode, so it is `not_assessed` — including `build_provenance_missing`,
which never compared a source revision. Disabled is also `not_assessed`.
`reason` stays a token, including empty on an admitted pass. `currency_notice`
is empty except for admitted distribution `current`.

`stale` and `unverifiable` still refuse before any inner work. Their existing
refusal object gains `daemon_freshness` with exactly the same keys and types as
on admitted calls, without another appended block. All pre-existing flat fields
remain unchanged: `error`, `message`, `binary_modtime`, `daemon_started`,
`recovery_action`, `freshness`, `reason`, `evaluation_mode`, `binary_path`,
`source_root`, `build_revision`, `source_revision`, `build_modified`, `checked_at`,
and `pid`. Agents can inspect the nested object regardless of outcome.

Annotation adds **zero additional freshness probes**: one content-slice copy
and one small fixed-shape marshal per admitted result, without parsing or copying
body bytes. It does not call `status()` again after work completes. This is not a
claim of zero latency or wire overhead.

An in-flight call admitted before replacement completes with its original result
and admission snapshot. The next call after cache expiry refuses. No process or
client is signaled, killed, re-executed, or interrupted by annotation or refusal.
Recovery remains manual client exit/relaunch; the operator controls when to do it.
The owning client's connection remains alive on refusal. A manual relaunch can
interrupt other in-flight work, so the guard never initiates one.

The supervisor's running-daemon measurement on 2026-09-20 found service continued
four seconds after replacement, including after re-initialization on the same
process; after the 30-second cache expired it refused with
`stale/binary_rebuilt_after_start`, both timestamps, and recovery instructions.
For that measured replacement case, reconnect, re-initialize, and waiting did not
restore service; SIGHUP terminated the process. This does not establish
impossibility under arbitrary filesystem changes. Some `unverifiable` causes,
such as lost executable or Git access, recover after access returns and the cache
expires. The implementation's in-process blocking-handler/fake-clock test proves
completion followed by refusal without launching or signaling an MCP process.

## Limits and rollout

1. On a merge to main, no workflow publishes a host binary, and nothing builds, installs, or restarts a running daemon. A merged fix is not in the binary an operator is already running.
   Re-read those two workflow files; this sentence is not a copy of their runner
   images, timeouts, or permissions.
2. Multiple live `weft mcp` processes from different paths can still coexist.
   Each decorated session identifies its own PID and available evidence; it does
   not inventory or certify other sessions. Recovery remains manual and divergence
   remains per-session: two agents can read different bytes until both relaunch.
3. A binary predating this fix keeps the old blind predicate. No live daemon gains
   protection until its executable is rebuilt and the process is relaunched.
   Likewise, pervasive response evidence requires the new executable and relaunch;
   an already-running process does not gain the annotation automatically.
4. The guard does not detect uncommitted source edits: a binary built cleanly from
   HEAD reads `current` even if that working tree has since been edited. A binary
   **built dirty** instead refuses because its exact inputs cannot be recovered.
5. Git provenance is not a build-input hash: ignored embedded artifacts, external
   module replacements, flags, and compilation races are not attested. Replacement
   detection retains its mtime limitations (preserved mtimes and the tolerance).
6. TTL sampling allows delay and is not an atomic source snapshot. The measured
   up-to-30-second window is unchanged: stale bytes can still be served with cached
   `current` evidence. `checked_at`, `assessment_scope=admission_snapshot`, and
   `cache_ttl_seconds=30` disclose that limit. A long-running call can finish with
   an assessment older than the TTL. Source-bound binaries remain associated with
   their build checkout except for the verified linked teardown described above.
7. Distribution mode does not establish latest-release currency. CLI commands,
   headless workers, and plugin executables do not gain this MCP guard.
8. Host-embedded topics have no runtime on-disk body to reload; only rebuilding
   changes them. Plugin doc-body live reading is a separate mechanism. The added
   content block changes the response envelope, not existing body bytes; plugin
   bodies remain live on bare and qualified topics, with snapshot fallback.
9. Handler-returned Go errors pass through with their original result and error
   unchanged and unannotated. The pinned mcp-go transport discards the accompanying
   result and returns a JSON-RPC INTERNAL_ERROR, so that path delivers no tool
   result or freshness envelope. Protocol failures outside registered handlers
   also carry no envelope. Startup-degraded tools bypass this decorator chain and
   retain their existing diagnostic responses.

Source: `.github/workflows/ci.yml` and `.github/workflows/release.yml`.

<!-- weft:generated id=ci-triggers -->
`.github/workflows/ci.yml` runs on pull_request to main and push to main and repository publication, and its only check step is `bash .github/scripts/ci-check`. `.github/workflows/release.yml` publishes a host binary only on tags matching `v*`.
<!-- /weft:generated id=ci-triggers -->

## Tag-only publication is intended

Operator decision `4b9a6301-bf6c-46bf-bad4-dfcfbbedae9e` (2026-09-21) ratified
tag-only publication. The system cannot force an operator to run current code;
it can only make running stale code impossible to miss. Per-merge artifact
publishing was rejected because availability is not adoption — a published binary
is not an installed binary — and the cost is per-merge and permanent. Tag-cadence
enforcement was rejected on a different ground: it bounds the publication window
without closing it, and it adds a standing process obligation. The running daemon
says so with `currency_scope=image_identity`, the `currency_notice` sentence
(not `reason`), and the default staleness remedy clause that installing a
distribution build does not track main.

This section is the record because the decision is a human ratification, not
generated inventory. Generated regions exist for facts derived from code. A
ratified operator decision is not derived from anything, so a generated region
is the wrong home for it. Verification includes this document through its
registered regions; that coverage does not make the ratification itself a
candidate for a generated region.

## Three independent staleness mechanisms — do not apply the wrong remedy

| | (a) in-memory registry cache | (b) different binary | (c) installed-pin lag |
|---|---|---|---|
| subject | **plugin-served** doc bodies cached before a disk update | **host-embedded** doc bodies | higher-precedence plugin's stale on-disk vendored body |
| on-disk source | plugin documentation file | **none** — compiled in | installed plugin documentation file |
| remedy | live re-read observes updated bytes; restart reloads registration | rebuild the serving executable and restart | the provider re-vendors and releases, then the operator installs or updates the plugin |
| status | registered bodies are re-read live, with snapshot fallback on read failure | guarded as described above | observable through documentation provenance; propagation remains separate |

`weft docs get` re-registers plugin documentation from disk on every invocation.
That avoids an old in-memory body but can still serve the same stale INSTALLED
asset on every invocation. Neither restarting a process nor rebuilding the host
updates that plugin's vendored files. See
[shared documentation propagation and installed-provider lag](served-doc-surfaces.md#shared-documentation-propagation-and-installed-provider-lag)
for the deployment and installation path and its unbounded deployment lag.

Searching for a filename alone cannot establish which candidate supplied a body;
absence under `~/.weft` does not exclude project overrides or other sources.
Use `weft docs get <topic> --provenance` to identify the selected owner, source,
path and read mode. These mechanisms are independent: live reading addresses
cached bodies, while the host guard addresses executable freshness. Neither
certifies installed-provider currency.

Managed client skills and slash commands have a separate installed-copy surface,
documented in [installed asset freshness](installed-asset-freshness.md).
Its `--check-assets` checks managed client copies against active plugin sources;
it does not establish the upstream currency of a served documentation body.

Documentation requests refresh topic declarations, descriptions and paths from
already-registered plugin manifests, retaining the last admitted set on refresh
failure. Plugin inventory discovery remains a boot snapshot: newly installed or
removed plugins require restart for rediscovery. Manifest refresh and live body
reads do not update stale installed files. See
[Live MCP topic sets](served-doc-surfaces.md#live-mcp-topic-sets).

## Related

- [bundled-plugins.md](bundled-plugins.md) — staged assets, embedding and materialization.
- [daemon-stdio-protocol.md](daemon-stdio-protocol.md) — host/plugin protocol.

## CLI installed-plugin alignment

MCP freshness compares a running host with its executable replacement and
recorded source provenance; CLI plugin diagnostics compare the running host's
declared module versions with those embedded in a separately installed plugin
executable. Neither process-start time nor installed-artifact mtime can
substitute for these cross-artifact operands.

The explicit plugin check and automatic CLI failure diagnostics share an
assessor. They read build information without launching the inspected plugin.
Both directions of same-module version divergence are diagnostic clues, not
compatibility predicates: even contract-module releases can be backward
compatible. Equality establishes declared alignment only, never authentication
health or identical build inputs. Missing workspace versions, replacements,
unreadable artifacts and unsupported evidence remain unevaluatable; a known
divergence is retained when another comparison cannot be evaluated.

Working commands are not blocked or scanned. Proxy failures identify their
owner; startup failures can occur before Cobra's pre-run hook and are diagnosed
at that earlier boundary too. Unknown startup ownership produces an explicitly
labelled candidate inventory. Evidence describes the discovered on-disk
artifact at inspection time, not necessarily the image of an already-running
child. Diagnostics go directly to stderr because ordinary logging suppresses
warnings. An explicit environment opt-out disables automatic reporting, while
the dedicated command still evaluates evidence. Automatic diagnostics are
limited to typed evidence of skew: a version handshake mismatch, a framing or
unknown-method refusal, or a strict decoder refusing a newer wire field (an ad
hoc reference or strict-JSON upgrade refusal). An unrelated domain refusal is
not skew. The original command failure and exit status remain authoritative.

Bundled and embedded distributions are outside the independently installed
artifact comparison. An empty applicable inventory is an explicit non-success
assessment, not an alignment certificate. Discovery may materialize its normal
bundled cache; the check does not install plugins or client assets. Its exit
contract deliberately parallels the installed-asset diagnostic: alignment,
divergence, incomplete assessment, and absent assessment scope are distinct.

The historical unauthorized incident motivates making installation evidence
visible, but reinstallation resolving it does not prove a particular dependency
change caused it. This CLI diagnostic does not annotate MCP-only failures.
