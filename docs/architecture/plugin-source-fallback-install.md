# Plugin source-fallback install (build from source)

Status: implemented (weft OSS)

## What this is

When `weft plugin install <name>` resolves a registry entry that has **no binary
artifact for the running `os/arch`** but does carry a `source_url` (a `tar.gz`
source archive), weft downloads the source archive, builds the plugin with the
local Go toolchain, and installs the built plugin. This implements the "Source
Fallback" behavior of [`specs/plugin/registry-protocol.md`](../../specs/plugin/registry-protocol.md).

Binary artifacts are always preferred: the fallback only triggers when
`ResolveArtifact` finds no usable binary for the current platform.

## Flow

1. `installFromRegistry` looks up the entry, then asks
   `entry.SourceFallbackURL(GOOS, GOARCH)`:
   - a **binary** exists for this platform → not a fallback; the existing
     `coreplugin.Install` (download + sha256-verify + extract) path runs.
   - **no binary but `source_url` present** → the source-fallback path runs.
   - neither → the existing platform-mismatch error.
2. `coreplugin.DownloadSourceArchive` downloads the archive (size-capped by the
   same `maxArchiveSize` guard as binary archives), computes its SHA-256, and
   extracts it into a fresh temp directory (with the same tar-extraction safety:
   path-traversal rejection, single-top-level-dir strip, decompression-bomb
   caps).
3. Integrity handling (see below).
4. The extracted directory is handed to the **existing** `installFromLocal`
   path, which already knows how to: load the manifest, build a Go stdio plugin
   from `go.mod` + `cmd/<name>/main.go`, place the built binary at
   `bin/<name>`, and atomically rename into `~/.weft/plugins/<name>/`. If the
   build fails, nothing is installed (no partial state).

This reuses two existing, tested mechanisms rather than duplicating them:
- `core/plugin`'s download/extract/cap/safety primitives, and
- `internal/cli`'s `detectGoSourceLayout` / `buildGoPluginBinary` /
  `installBuiltBinary` (already used by local `weft plugin install <path>`).

## Integrity / verification model for source archives

Binary artifacts carry a mandatory per-platform `sha256` in the registry index,
which the client verifies before extraction. **Source archives have no checksum
field in the index today** — the registry-index schema's `plugin_entry` is
`additionalProperties: false` and defines only `source_url`, and the protocol
spec's Security Considerations explicitly defer publisher authentication and code
signing to a future revision.

Rather than silently install an unverified download, the source-fallback path
implements **trust-on-first-use with an explicit, loud warning** plus an
**optional operator verification path**. This is an **operator decision**
(approved by the weft operator during the OSS launch; also recorded in the weft
knowledge base as a durable architectural decision). The precise contract:

1. **HTTPS is enforced** on `source_url`: a non-`https://` source URL is rejected
   before any download.
2. The download is **size-capped** by the same `maxArchiveSize` guard and the
   same `downloadCapped` machinery the binary path uses (no second cap invented).
3. weft **computes and prints the SHA-256** of exactly what it downloaded.
4. Before building, weft prints a **prominent warning** (it must not scroll past
   unnoticed in normal output) naming the plugin and `source_url`, showing the
   computed digest, and stating plainly that source installs are **not**
   integrity-verified against the registry and that installing executes arbitrary
   code — telling the operator to verify out of band if required.
5. The operator may pass **`--source-sha256 <hex>`** (a digest obtained out of
   band, e.g. from the plugin author's release notes). When supplied, weft
   verifies the computed digest equals the flag value and **aborts with a clear
   mismatch error before building** if it does not; when absent, it proceeds
   trust-on-first-use with the warning above.
6. The warning path is the **floor, not an option** — weft never installs a
   silently-unverified source download.

This keeps parity with how the spec already treats source distribution (no
publisher authentication), never installs a download *silently*, and avoids
expanding the registry index format. A future revision may add an optional
`source_sha256` index field (a backward-compatible minor bump); that is
deliberately out of scope here and tracked separately.

### Binary-path HTTPS asymmetry (follow-up)

This source path enforces HTTPS on the download URL. The existing **binary**
`Install` path does **not** yet enforce HTTPS on its artifact URLs, so the two
download paths are asymmetric until the binary path is brought into line. That
alignment is tracked as a separate follow-up (see the deferrals in the PR).
