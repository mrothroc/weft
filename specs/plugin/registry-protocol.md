# Plugin Registry Protocol Specification

**Version**: 1.0
**Status**: Draft (forward-looking — no public registry server is operated yet)

> **Forward-looking specification.** This document defines a protocol that weft *will* speak when a public plugin registry exists. At the time of writing, no public registry server is operated by the weft project, and the `weft plugin install <name>` flow described below is not yet wired up in the CLI. The default URL `https://registry.wefthq.dev/v1/index.json` is illustrative — the repo it points at may not yet be public. Treat all `releases.wefthq.dev` URLs in this document as **placeholders for whichever public download host operates the registry**, not as URLs you can fetch today. The specification is published now so that registry operators (including but not limited to the weft project) can implement against a stable contract once the server is stood up.
>
> Until then, install plugins manually by placing a plugin directory in `~/.weft/plugins/` or `.weft/plugins/`. See `specs/plugin/package-format.md` for the on-disk layout.

## Overview

A plugin registry is an HTTP-accessible index of weft plugins available for installation. The registry serves two purposes: it lets users discover plugins they have not yet installed, and it provides download URLs for retrieving plugin packages (as defined in `specs/plugin/package-format.md`).

Weft does not require a registry for normal operation. Plugins can always be installed manually by placing a plugin directory in `~/.weft/plugins/` or `.weft/plugins/`. The registry is a convenience layer for automated discovery and installation via `weft plugin install <name>` once that command and a registry server are implemented.

Participants:

- **Registry** — an HTTP server (or static file host) that serves an `index.json` file and plugin archives.
- **Client** (weft CLI) — fetches the index, resolves versions and platforms, downloads archives, and extracts them into the plugin directory.

## Registry URL

The client resolves the registry URL in the following order:

1. **Command-line flag** — `--registry <url>` on any `weft plugin` subcommand.
2. **Configuration file** — `registry_url` field in the weft configuration file (`~/.weft/config.yaml` or `.weft/config.yaml`).
3. **Default** — `https://registry.wefthq.dev/v1/index.json`.

The registry URL must point directly to the `index.json` resource. If a URL is provided without a trailing path component, the client appends `/index.json` automatically.

| Source | Example |
|--------|---------|
| Default | `https://registry.wefthq.dev/v1/index.json` |
| Custom (config) | `registry_url: https://registry.example.com/plugins/index.json` |
| Custom (flag) | `--registry https://internal.corp.dev/weft/index.json` |

## Index Format

The registry root serves an `index.json` file conforming to the JSON Schema at `specs/plugin/schemas/registry-index.json`. The index is a single JSON object containing a format version and an array of plugin entries.

The example below is illustrative only. `example-remote` is an example plugin used to show the shape of a binary-only plugin entry, and `releases.example.com` stands in for whichever HTTPS host a registry operator chooses to serve archives from. Neither these URLs nor the `example-remote` archives they reference are real; the `"license": "proprietary"` value is a schema fixture illustrating a commercially licensed plugin.

```json
{
  "registry_version": "1.0",
  "plugins": [
    {
      "name": "example-remote",
      "version": "1.2.0",
      "description": "Example remote plugin providing reviews and database storage (illustrative example)",
      "author": "wefthq",
      "license": "proprietary",
      "homepage": "https://example.com/plugins/example-remote",
      "platforms": {
        "darwin/arm64": {
          "url": "https://releases.example.com/plugins/example-remote/1.2.0/example-remote-darwin-arm64.tar.gz",
          "sha256": "a1b2c3d4e5f6..."
        },
        "darwin/amd64": {
          "url": "https://releases.example.com/plugins/example-remote/1.2.0/example-remote-darwin-amd64.tar.gz",
          "sha256": "f6e5d4c3b2a1..."
        },
        "linux/amd64": {
          "url": "https://releases.example.com/plugins/example-remote/1.2.0/example-remote-linux-amd64.tar.gz",
          "sha256": "1a2b3c4d5e6f..."
        },
        "linux/arm64": {
          "url": "https://releases.example.com/plugins/example-remote/1.2.0/example-remote-linux-arm64.tar.gz",
          "sha256": "6f5e4d3c2b1a..."
        }
      },
      "source_url": null
    },
    {
      "name": "weft-github",
      "version": "0.3.1",
      "description": "GitHub integration for issues, PRs, and CI status (illustrative — community plugin)",
      "author": "community",
      "license": "MIT",
      "homepage": "https://github.com/community/weft-github",
      "platforms": {},
      "source_url": "https://github.com/community/weft-github/archive/refs/tags/v0.3.1.tar.gz"
    }
  ]
}
```

### registry_version

The `registry_version` field is a string that identifies the format of the index file. Clients must check this field before parsing the `plugins` array. If the major version component is higher than the client understands, the client must abort with an error directing the user to upgrade weft.

| Version | Meaning |
|---------|---------|
| `"1.0"` | Initial format as defined in this specification |

## Plugin Entry

Each element in the `plugins` array describes a single plugin at a specific version.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | yes | Plugin identifier. Must match `^[a-z0-9-]+$`. |
| `version` | string | yes | SemVer version string (e.g., `"1.2.0"`). |
| `description` | string | no | Human-readable summary of the plugin. |
| `author` | string | no | Author name or organization. |
| `license` | string | no | SPDX license identifier (e.g., `"Apache-2.0"`, `"MIT"`, `"proprietary"`). |
| `homepage` | string | no | URL to the plugin's homepage or documentation. |
| `platforms` | object | no | Map of platform keys to download metadata. See [Platform Matching](#platform-matching). |
| `source_url` | string | no | URL to a source archive (tar.gz) for source-only plugins. |

A plugin entry must have at least one of `platforms` (with one or more entries) or `source_url`. An entry with neither is invalid and the client skips it with a warning.

### Platform Download Metadata

Each key in the `platforms` object is a platform string in `"os/arch"` format (matching Go's `runtime.GOOS/runtime.GOARCH`). Each value is an object with:

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `url` | string | yes | HTTPS URL to the plugin archive for this platform. |
| `sha256` | string | yes | Hex-encoded SHA-256 digest of the archive file. |

## Download Protocol

Plugin archives are retrieved via HTTP GET. The client follows this sequence:

1. **Resolve the download URL** from the plugin entry (see [Version Resolution](#version-resolution) and [Platform Matching](#platform-matching)).
2. **Send an HTTP GET request** to the resolved URL. If the registry requires authentication, include the bearer token (see [Authentication](#authentication)).
3. **Verify the response status**. The server must return `200 OK`. Any other status is treated as a download failure.
4. **Stream the response body** to a temporary file.
5. **Compute the SHA-256 digest** of the downloaded file and compare it to the `sha256` value from the index entry. If the digest does not match, the client deletes the temporary file and reports an integrity error.
6. **Extract the archive**. The archive is a gzip-compressed tar file (`.tar.gz`) containing a single top-level directory. The directory must contain a `plugin.json` manifest (see `specs/plugin/package-format.md`).
7. **Move the extracted directory** to the installation path (`~/.weft/plugins/<name>/`). If a previous version exists, the client renames it to `<name>.bak` before moving the new version into place. On success, the backup is deleted. On failure, the backup is restored.

### Archive Structure

The tar.gz archive must contain a single top-level directory named after the plugin. The directory must contain a valid `plugin.json` manifest.

```
example-remote/
  plugin.json
  bin/
    darwin-arm64/
      example-remote
    linux-amd64/
      example-remote
```

If the archive contains multiple top-level entries or no `plugin.json`, extraction fails and the client reports a malformed archive error.

### Download Timeouts

| Parameter | Default | Description |
|-----------|---------|-------------|
| Connect timeout | 10s | TCP connection establishment |
| Response header timeout | 30s | Time to receive response headers |
| Total download timeout | 5m | Maximum time for the entire download |

## Version Resolution

The client resolves which version to install based on the user's request:

### Latest (Default)

When the user runs `weft plugin install <name>` without a version qualifier, the client selects the entry with the highest SemVer version from all entries matching the given name.

```
weft plugin install example-remote
# Installs the latest version of example-remote
```

### Pinned Version

When the user specifies a version with the `@` syntax, the client selects the exact matching entry.

```
weft plugin install example-remote@1.2.0
# Installs exactly version 1.2.0
```

If no entry matches the requested version, the client reports an error listing available versions.

### Multiple Versions in Index

The index may contain multiple entries for the same plugin name at different versions. This allows the registry to serve both current and older versions for pinned installations.

```json
{
  "registry_version": "1.0",
  "plugins": [
    { "name": "example-remote", "version": "1.2.0", "platforms": { "..." : {} } },
    { "name": "example-remote", "version": "1.1.0", "platforms": { "..." : {} } },
    { "name": "example-remote", "version": "1.0.0", "platforms": { "..." : {} } }
  ]
}
```

### Pre-release Versions

Pre-release versions (e.g., `1.3.0-beta.1`) are never selected by the "latest" resolution strategy. They can only be installed with an explicit `@version` pin. This follows standard SemVer precedence rules.

## Platform Matching

When a plugin entry contains a `platforms` object, the client selects the download URL using the following algorithm:

1. Build the platform key: `runtime.GOOS + "/" + runtime.GOARCH` (e.g., `"darwin/arm64"`, `"linux/amd64"`).
2. Look up the key in the entry's `platforms` object.
3. If found, use the `url` and `sha256` from that platform entry.
4. If not found and `source_url` is present, fall back to the source archive.
5. If neither a platform binary nor `source_url` is available, report a platform mismatch error.

### Common Platform Keys

| Key | OS | Architecture |
|-----|----|-------------|
| `darwin/arm64` | macOS | Apple Silicon (M1+) |
| `darwin/amd64` | macOS | Intel x86_64 |
| `linux/amd64` | Linux | x86_64 |
| `linux/arm64` | Linux | ARM64 (aarch64) |
| `windows/amd64` | Windows | x86_64 |
| `windows/arm64` | Windows | ARM64 |

### Source Fallback

When the client falls back to `source_url`, it downloads the source archive and builds the plugin from source. This requires the appropriate build toolchain (e.g., Go) to be installed on the user's system. If the build fails, the client reports the error and does not install the plugin.

Source archives must contain a top-level directory with a `plugin.json` manifest and compilable source code.

## Authentication

Registries may require authentication to access the index or download archives. The client supports optional bearer token authentication.

### Configuration

Authentication is configured per-registry in the weft configuration file:

```yaml
# ~/.weft/config.yaml
registry_url: https://registry.example.com/plugins/index.json
registry_token: ${WEFT_REGISTRY_TOKEN}
```

The `registry_token` field supports `${VAR}` environment variable substitution. The token is resolved once at command invocation time.

Alternatively, the token can be provided via the `--registry-token` flag:

```
weft plugin install example-remote --registry https://private.example.com/index.json --registry-token $TOKEN
```

### Request Headers

When a registry token is configured, the client includes it in all HTTP requests to the registry (both index fetch and archive download):

```
GET /plugins/index.json HTTP/1.1
Host: registry.example.com
Authorization: Bearer <token>
User-Agent: weft/<version>
```

If no token is configured, the `Authorization` header is omitted. The default public registry does not require authentication.

### Token Scope

The bearer token is sent only to the configured registry URL's host. If a download URL in the index points to a different host (e.g., a CDN), the token is not forwarded to that host. This prevents credential leakage to third-party download servers.

## Caching

The client caches the registry index locally to avoid fetching it on every command invocation.

### Cache Location

The index cache is stored at `~/.weft/cache/registry/<host>/index.json`, where `<host>` is the hostname of the registry URL. This allows caching multiple registries independently.

### Cache TTL

The default cache TTL is **1 hour** (3600 seconds). Within the TTL window, the client uses the cached index without making a network request.

| Parameter | Default | Description |
|-----------|---------|-------------|
| Cache TTL | 3600s (1 hour) | Maximum age of cached index before refresh |

### Cache Invalidation

The cache is invalidated (and a fresh fetch is forced) in these situations:

- The TTL has expired.
- The user runs `weft plugin update` (always fetches a fresh index).
- The user passes the `--no-cache` flag to any `weft plugin` subcommand.
- The registry URL changes (different host produces a different cache path).

### Offline Behavior

If the registry is unreachable and a cached index exists (even if expired), the client uses the stale cache and logs a warning:

```
warning: registry unreachable, using cached index (age: 3h42m)
```

If the registry is unreachable and no cache exists, the operation fails with an error.

## Error Handling

The client handles failure conditions at each stage of the protocol.

### Registry Unreachable

| Condition | Behavior |
|-----------|----------|
| DNS resolution failure | Use stale cache if available; otherwise fail with network error |
| TCP connection timeout | Use stale cache if available; otherwise fail with timeout error |
| TLS handshake failure | Fail immediately (do not fall back to stale cache for TLS errors) |
| HTTP 5xx response | Use stale cache if available; otherwise fail with server error |

### Index Errors

| Condition | Behavior |
|-----------|----------|
| HTTP 401/403 | Fail with authentication error; prompt user to check `registry_token` |
| HTTP 404 | Fail with "registry index not found" error |
| Invalid JSON | Fail with parse error; do not update cache |
| Unknown `registry_version` major | Fail with "unsupported registry format" error; prompt user to upgrade weft |
| Empty `plugins` array | Succeed (no plugins available); log informational message |

### Plugin Not Found

When the requested plugin name does not appear in the index, the client reports an error listing similar plugin names (Levenshtein distance <= 3) as suggestions:

```
error: plugin "example-remoted" not found in registry
did you mean: example-remote?
```

### Platform Mismatch

When no binary is available for the current platform and no `source_url` is provided:

```
error: plugin "example-remote" v1.2.0 has no binary for darwin/arm64 and no source fallback
available platforms: linux/amd64, linux/arm64
```

### Integrity Failure

When the SHA-256 digest of a downloaded archive does not match the expected value:

```
error: integrity check failed for example-remote-darwin-arm64.tar.gz
  expected: a1b2c3d4e5f6...
  got:      9z8y7x6w5v4u...
```

The client deletes the downloaded file and does not install the plugin. This may indicate a corrupted download or a tampered archive.

## Security Considerations

### Transport Security

All registry communication must use HTTPS. The client refuses to connect to plain HTTP registry URLs unless the `--insecure` flag is explicitly provided (intended for local development only). Download URLs within the index must also use HTTPS; HTTP download URLs are rejected.

### Archive Integrity

Every platform download entry includes a `sha256` digest. The client verifies the digest after download and before extraction. This provides tamper detection for the archive contents. It does not provide authentication of the publisher — code signing is out of scope for this specification and will be addressed in a future revision.

### Credential Handling

- Registry tokens are never written to log output or error messages.
- Tokens are scoped to the registry host and not forwarded to download CDNs on different hosts.
- The `${VAR}` substitution in `registry_token` allows tokens to be stored in environment variables or secret managers rather than in plaintext configuration files.

### Archive Extraction Safety

The client validates the archive structure before extraction:

- Path traversal attacks (`../` in tar entry paths) are detected and rejected.
- Symbolic links pointing outside the extraction directory are rejected.
- The archive must contain exactly one top-level directory.
- File permissions are preserved from the archive but limited to user-accessible modes (no setuid/setgid).

### Plugin Trust

Installing a plugin from a registry executes arbitrary code on the user's system. Users should only install plugins from trusted registries. A default public registry maintained by the weft project team is planned (see the forward-looking notice at the top of this document); until it ships, users supply their own registry URL via `--registry` or `registry_url` in config, or install plugins manually.

## Versioning

This specification follows semantic versioning. The `registry_version` field in the index tracks the format version.

- **Patch** (1.0.x): Clarifications, examples, non-normative additions.
- **Minor** (1.x.0): New optional fields in plugin entries. Old clients ignore unknown fields and continue to work.
- **Major** (x.0.0): Breaking changes to the index structure. Old clients must refuse to parse the index and prompt for upgrade.
