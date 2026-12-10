# Bundled Plugins

Bundled plugins are plugin material embedded in the host binary, then materialized to an on-disk cache before normal plugin loading. They let the host ship a plugin payload without requiring a separate install step, but they are always ranked at the lowest discovery precedence so project-local, user-installed, and embedded plugins can replace them by name.

## Precedence

Higher rank wins when more than one plugin source provides the same plugin name.

| Source | Rank | Notes |
|--------|------|-------|
| `project` | 4 | Project-local plugin under `.weft/plugins/<name>/`. |
| `user` | 3 | User-global plugin under `$HOME/.weft/plugins/<name>/`. |
| `installed` | 3 | Installed binary plugin discovered from a plugin registry manifest. |
| `embedded` | 2 | Plugin compiled directly into the host process. |
| `bundled` | 1 | Host-bundled plugin material after cache materialization. |
| unknown | 0 | Fallback rank for an unrecognized source string. |

`user` and `installed` share rank 3 because an installed binary plugin is discovered from the same user-global directory as a user YAML plugin (a plugin manifest that declares per-platform binaries is tagged `installed`; one that does not is tagged `user`). When two same-rank plugins share a name, the rank comparison keeps the first one already discovered, and on-disk discovery visits the project-local directory before the user-global one. A same-name collision within rank 3 is therefore resolved by discovery order, not by an explicit precedence rule — give plugins unique names to avoid relying on it.

`DiscoverAll` folds bundled plugins in after embedded and on-disk discovery. It builds a set of already-seen manifest names and only appends a bundled plugin when its manifest name is not already present, so a project-local or user plugin with the same name shadows the bundled copy. In non-strict mode, bundled discovery failure is non-fatal: the failure is logged as a warning and discovery returns the embedded and on-disk plugins already found.

## Cache location

The default bundled plugin cache root is:

```text
$HOME/.weft/cache/bundled-plugins-v2
```

Set `WEFT_BUNDLED_PLUGIN_CACHE` to a nonempty base path to use its `-v2` sibling. Relative bases resolve from the current working directory. If the setting is unset or empty and `WEFT_RUNTIME_DIR` is nonempty, the cache root is `<runtime-root>/cache/bundled-plugins-v2`. The runtime override must be an absolute directory. An existing runtime root must be 0700, owned by the invoking user, with no symlinked runtime children. New runtime roots are created 0700. Invalid runtime settings fail closed. The CLI checks explicit runtime-root containment against its current Git checkout and common directory before bootstrap materialization. Worker admission revalidates it. Context-free cache callers outside the CLI skip that early project check.

The cache layout is:

```text
<root>/
├── <plugin-name>.lock
└── <plugin-name>/
    └── <version>-<digest16>/
        ├── .weft-materialized.json
        ├── plugin.yaml
        └── ...
```

`.weft-materialized.json` records the materialized version, content digest, and checksums. The per-plugin lock file uses a kernel lock and waits up to five seconds during materialization. Closing the handle or exiting the process releases ownership and leaves the file in place. Use a local filesystem with working kernel file locks. Keep lock files in place during cache cleanup.

### Reclaim the legacy cache

The new host uses the `-v2` cache. Older hosts keep using the original cache, and the new host leaves it untouched. Once all older hosts, daemons, and workers have stopped, remove the legacy directory used by that installation. For the home default, remove `$HOME/.weft/cache/bundled-plugins`. For a runtime override, remove `<runtime-root>/cache/bundled-plugins`. For an explicit cache base, remove the unsuffixed directory. Keep the `-v2` sibling.

## Cache lifecycle

Bundled cache events are logged at INFO level through `logBundledEvent` with message `bundled plugin cache` and an `event` attribute.

| Event | When it fires | Attributes |
|-------|---------------|------------|
| `cache-hit` | A valid cached version exists, so no extraction runs. | `plugin`, `version` |
| `cache-miss` | No valid cache exists and files were extracted fresh. | `plugin`, `version`, `duration_ms` |
| `cache-override` | `WEFT_BUNDLED_PLUGIN_CACHE` is set for this materialized plugin. | `default_root`, `override_root` |
| `checksum-failure` | A staged file's SHA-256 does not match the embedded inventory during extraction. | `path`, `expected`, `actual` |
| `stale-artifact-replacement` | A prior version directory exists, or the existing marker mismatches the current manifest version or inventory. | `plugin`, `prior_version`, `new_version` |

A cache hit means the marker and every staged file passed validation, so extraction is skipped. A cache miss extracts to a temporary directory, verifies every staged file's SHA-256, writes the marker, then publishes the version directory. A stale-artifact replacement removes the whole `<root>/<plugin-name>` cache directory and re-extracts the current version. A checksum failure aborts extraction with an error. A cache override is logged once per materialized plugin when the environment override is active.

Cache validity requires `.weft-materialized.json` to exist, `marker.Version` to equal the plugin manifest version, every inventory path to appear in the marker with the expected checksum, and every on-disk file to exist with matching size and a full SHA-256 re-hash. The validator does not trust size plus mtime as a shortcut; size-matching tampering or bit-rot is rejected.

## Packaging & inventory

The bundled package inventory is committed at:

```text
internal/plugin/bundled/inventory.json
```

Its shape is:

```json
{
  "aggregate_size_bytes": 0,
  "entries": [
    {
      "path": "staged/weft-local/plugin.yaml",
      "size_bytes": 0,
      "sha256": "..."
    }
  ]
}
```

Inventory paths use forward slashes and are rooted at the bundled filesystem root, such as `staged/weft-local/plugin.yaml`. `bundled.Inventory()` parses the embedded `inventory.json` without starting any plugin subprocess. The authoritative aggregate cap lives in `internal/plugin/bundled/bundledcap.MaxAggregateBytes` and is re-exported as `bundled.MaxAggregateBytes` (currently 50 MB).

Use these Make targets to manage the committed package:

| Command | Purpose |
|---------|---------|
| `make stage-bundled-package` | Regenerate `internal/plugin/bundled/staged/` and `internal/plugin/bundled/inventory.json`. |
| `make verify-bundled-package` | Re-run staging into a temp directory, fail if the committed staged tree or inventory differs, enforce the aggregate cap from `internal/plugin/bundled/bundledcap.MaxAggregateBytes`, and assert the bundled `weft-local` manifest plus a non-empty `bin/` entry are present. |

## Worked example

### Inspect the bundled inventory

Inspect the committed inventory that is embedded into the built host binary:

```bash
jq '{aggregate_size_bytes, entries: (.entries|length)}' internal/plugin/bundled/inventory.json
jq '.entries[].path' internal/plugin/bundled/inventory.json
```

Validate that the built package still matches the committed inventory:

```bash
make verify-bundled-package
```

Successful verification prints:

```text
verify-bundled-package: OK (aggregate=<n> bytes, manifest+binary present)
```

There is no `weft plugin inventory` subcommand; use `jq` for inventory inspection and `make verify-bundled-package` for package validation.

### Override the cache location

Choose an explicit cache root, then run a weft command that initializes plugins:

```bash
export WEFT_BUNDLED_PLUGIN_CACHE=/tmp/weft-bundled-cache
weft auth status
```

With only the bundled local plugin, `auth status` exits successfully and
prints the active mode, config scope, and capability sources as JSON. To
inspect config scope and path diagnostics, use `auth status --diagnose` in a
terminal or call the MCP `auth` tool with `action=status` and `verbose=true`.

During materialization, the log stream includes an INFO event with message `bundled plugin cache`, `event=cache-override`, `default_root=$HOME/.weft/cache/bundled-plugins-v2`, and `override_root=/tmp/weft-bundled-cache-v2`. The materialized files land under:

```text
/tmp/weft-bundled-cache-v2/<plugin>/<version>-<digest16>/.weft-materialized.json
/tmp/weft-bundled-cache-v2/<plugin>.lock
```

On the first valid extraction you should also see `cache-miss`. On later runs with the same inventory and version, expect `cache-hit`.

### Verify project-local precedence

Create or copy a valid project-local plugin manifest under `.weft/plugins/<name>/` with the same manifest name as a bundled plugin:

```bash
mkdir -p .weft/plugins/<name>
cp path/to/plugin.yaml .weft/plugins/<name>/plugin.yaml
weft plugin list
```

The table header is:

```text
NAME VERSION SOURCE TRANSPORT COMPONENTS
```

The `weft-local` row should show `SOURCE` as `project`. That is rank 4, so it shadows the bundled source at rank 1. This is the same name-dedup behavior used by `DiscoverAll`: once the project-local manifest name is present, the bundled plugin with that name is not appended.

For machine-readable output, use:

```bash
weft plugin list -o json
```

The JSON `source` field uses the same source strings: `project`, `user`, `installed`, `embedded`, or `bundled`.

## See also

- `{{invoke "docs" "get" "topic" "plugin-authoring"}}` for authoring plugin manifests, bundle sections, docs, skills, and local test installs.
