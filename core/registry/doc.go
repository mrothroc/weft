// Package registry provides the host-side wiring primitive that installs
// the neutral entity contract (core/entity) and routing contract
// (core/routing) into the runtime.
//
// Scope: initial walking-skeleton. This package PROVES the contracts can be
// installed together without breaking existing host construction. It does
// NOT migrate existing services onto the contracts — that work belongs to
// later domain-extraction phases.
//
// # Contract summary
//
//   - DomainRegistry holds a snapshot of registered entity.Providers (one
//     or more per plugin) and the host-owned *routing.Registry. Both
//     fields are optional: a zero-value DomainRegistry is a valid no-op
//     (the existing-behavior-preserved case).
//   - New(opts ...Option) constructs a DomainRegistry with optional
//     providers and a pre-built routing.Registry. Kind collisions across
//     providers are detected at construction time — a deterministic error
//     fails fast so a misconfigured host never reaches dispatch with two
//     providers claiming the same Kind.
//   - ProviderFor(kind) is the per-kind lookup the runtime uses to
//     dispatch entity operations once the entityadapter comes online.
//   - Routes() returns the underlying *routing.Registry so callers
//     (CLI/MCP) can Dispatch without coupling to the registry struct.
//
// # Neutrality invariants
//
//   - This package imports only core/entity and core/routing plus stdlib.
//   - It imports NO domain packages (internal/model, internal/service,
//     internal/storage, plugins/, provider contracts). The lint-core-purity
//     guard enforces this at every CI run.
//   - No domain vocabulary appears in any exported identifier. Adding a
//     new entity kind is a plugin concern; the registry is kind-agnostic.
//
// # Lifecycle
//
// The host (internal/app) constructs the registry once at startup, after
// plugins activate but before tools dispatch. Initially it is wired as a
// no-op (empty DomainRegistry); providers are populated from active plugin
// manifests' components.entities declarations as plugins are introduced.
package registry
