// Package weftlocal hosts the SDLC-specific surface that core delegates to
// when running in local mode. Core remains a domain-neutral workflow runner;
// any vocabulary that is SDLC-shaped (release, task, journey, epic, queue
// expansion over those entities) lives in this plugin.
//
// The package's role has been broadened from "host of the
// entity/gate/tool providers" to also being the canonical
// provider of the daemon's *queue/context views*. An earlier refactor
// removed the last places where internal/daemon and internal/cli reach
// directly into task/release storage to expand work for local workers, and
// instead routes those expansions through a generic queue-provider contract
// owned by core and implemented here.
//
// Concretely, this package owns:
//
//   - The SDLC entity provider seam (entity_provider.go, entityservice/).
//   - The deterministic SDLC gate provider seam (gate_provider.go,
//     gateprovider/).
//   - The SDLC tool handlers (handlers_*.go).
//   - The local-SDLC queue/frontier provider that translates the generic
//     core work-item contract into release/task queries
//     (queue_provider.go).
//
// Nothing in this package may be imported by core/, internal/daemon, or
// internal/cli except through interfaces those callers declare for
// themselves. This is the architectural boundary that prior domain-extraction
// work established; new code added here must respect the inversion (callers
// depend on contracts, this package satisfies them).
package weftlocal
