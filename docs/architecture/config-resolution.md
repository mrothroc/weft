# Host configuration: per-key tier layering and the presence-preserving write path

Host configuration is `.weft/config.json` at two tiers, project and user, owned by
[`internal/config/config.go`](../../internal/config/config.go). The read side
layers the tiers per key; the write side preserves key presence. They are one
design: the read rule only works because the write rule never invents or drops a
key. Auth precedence is a separate mechanism (see the end of this page).

The generic key set is `Keys()` in `config.go`; read it there rather than from any
list in prose.

## Read: `Resolve` layers the tiers per key

`Resolve` merges the two tiers key by key with `mergeRawByKey(project, user, ks)`.
A key set only at the user tier is honoured inside a project; a project value
overrides the user value for that key alone. `ResolvedConfig.KeySources` reports
which tier each key came from. When a `*KeySet` is supplied, plugin-declared keys
merge the same way.

The merge runs on **raw maps, not the typed struct**, deliberately: the struct
cannot tell "set to false" from "omitted", and key *presence* is the signal.

**Why.** The previous implementation selected the project tier wholesale and
inherited exactly one key (`review_roots`). A user-global
`install.auto_sync_disabled` therefore silently did nothing inside a project. If a
doc, comment or task describes `Config.Save`, whole-tier selection, or "only
`review_roots` crosses tiers", it predates this design and is wrong.

## `Load` and `Resolve` are both live, for different jobs

- **`Resolve`** gives the effective value after tier precedence. Everything that
  consumes config uses it, and so do `config get` and `config list`, so the operator
  sees what consumers obey.
- **`Load(root)`** reads a single tier's file. It is used only on the write path
  (`internal/cli/config.go`, `internal/mcp/config.go`), so a `set` cannot pull keys
  inherited from the other tier into this file and silently turn them into explicit
  overrides.

Reading one tier is correct there; do not "fix" it into a `Resolve`. `config get`
reporting something consumers do not obey would be a bug.

## Write: `WriteKey` and `DeleteKey`; there is no `Save`

The write funnel is `WriteKey(root, key, value)`. It preserves the presence of every
key it does not touch and validates the whole prospective file before writing a
byte. `Save` was deleted: it dropped keys whose value was zero and `omitempty`, so
it could not tell "the caller wants this absent" from "the caller never touched it".

Under presence semantics **absence is meaningful**: it is how a tier says "inherit,
or use the default". Removal therefore cannot be spelled "set it to zero" and has
its own verb, `DeleteKey(root, key)`, surfaced as `weft config unset <key>`.
Unsetting an absent key is a successful no-op that writes nothing.

`config set` writes the project tier by default; `--user` writes the user tier.
That is a binding maintainer decision; it keeps get and set symmetric.

`plugins` is the exception to per-key removal: it is stored as one value and never
merged per component, so a single component cannot be unset. Use
`config set <key> false` to disable it in this tier, or `config unset plugins` to
drop this tier's whole value and inherit the other tier's.

## `omitempty` is deliberately absent from `ExportEnabled` and `Process`

Both serialize without `omitempty`. An earlier attempt to add the tags was
rejected: under `omitempty`, `config set export.enabled false` in a project whose
user tier has `true` writes nothing, so `config get` prints `true` immediately after
you set `false`. With the struct-marshal write path gone the tags would be
read-side only; adding them re-creates the conflation the raw-map funnel exists to
avoid.

## The empty-plugins prune

`pruneEmptyPluginConfigs` drops plugin entries with no enabled component, because
`Validate` rejects such entries and writing one would leave weft unable to start.
It returns a **non-nil empty map**, so `plugins` persists as an explicitly present
`{}`.

That distinction is load-bearing. A naive per-key merge would otherwise let an
absent project `plugins` key inherit the user's whole map, turning the
last-component disable into a silent no-op. This is why the write path had to
change in the same commit as the read path: they are one change, not two.

## Auth precedence is a different mechanism

`authconfig.BuildPluginConfigSnapshot` does its own merge for the `auth.*` keys
(manifest, then user, then project, then environment, with the environment
winning). None of those keys are in `Keys()`, and they never pass through this
package's merge. Do not reason about one from the other:
[`internal/authconfig/AGENTS.md`](../../internal/authconfig/AGENTS.md).
