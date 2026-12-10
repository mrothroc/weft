# internal/config — host configuration tiers

`.weft/config.json` at two tiers (project, user). Small package, sharp edges. Full
doc: **[config-resolution.md](../../docs/architecture/config-resolution.md)**.

## What bites

- **`Resolve` layers the tiers per key, on raw maps.** Key presence is the signal;
  the typed struct cannot tell "false" from "omitted". Anything describing
  `Config.Save` or whole-tier selection is out of date.
- **`Load` reads one tier and belongs only to the write path.** Do not "fix" it into
  `Resolve`; consumers and `config get` use `Resolve`.
- **Write through `WriteKey`; remove through `DeleteKey` (`weft config unset`).**
  Absence means "inherit", so removal is never "set to zero". `plugins` is one value
  and cannot be unset per component.
- ⛔ **Do not add `omitempty` to `ExportEnabled` or `Process`**: `set false` would
  write nothing and `get` would still print the other tier's `true`.
- **`pruneEmptyPluginConfigs` returns a non-nil empty map on purpose**; a `nil` would
  let a project inherit the user's plugins and silently undo a disable.
- **Auth keys do not go through this merge**: [`../authconfig/AGENTS.md`](../authconfig/AGENTS.md).
