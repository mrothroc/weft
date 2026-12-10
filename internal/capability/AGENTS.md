# internal/capability — the capability registry

Tracks which capabilities (for example `review:code`) are active, their trust level, and
the sovereignty report built from them. Activation and daemon startup publish each
plugin's manifest-declared capabilities here.

Full doc: [bundled-plugins.md § Capability registry resolution](../../docs/architecture/bundled-plugins.md#3-capability-registry-resolution)
— the precedence ladder, tie-breaks, and how direct registrations interact with
manifest contributions.

## What bites

- **A same-name capability resolves by plugin source precedence, not load order.** The
  rank comes from `internal/plugin.PluginSourceRank`; never add a second ladder or an
  ad-hoc source comparison here. Equal ranks tie-break by plugin id, then component.
- **The winner's record is the whole answer.** Trust, label, source and sovereignty come
  from the winning contributor; nothing is merged from losers. Do not "fill in" a field
  from another contributor.
- **Publish a contributor's set with `ReplaceNamespace`, not a loop of `Register`.** It
  swaps the whole snapshot atomically, so a removed declaration disappears and a
  conflicting declaration leaves the previous snapshot untouched.
- **Direct `Register` is replacement by name at rank zero.** Any ranked manifest
  contribution supersedes it; removing that manifest reveals the latest direct record.
- **This registry does not choose the component that serves a request by name**, but
  `internal/plugin`'s `ComponentRouter.ComponentForCapability` now applies the same
  precedence via `capability.Precedes`, so capability lookup and this registry agree;
  see [internal/plugin/AGENTS.md](../plugin/AGENTS.md).
