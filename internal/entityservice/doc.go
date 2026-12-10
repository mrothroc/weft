// Package entityservice is the host-side facade that routes neutral
// entity operations (CRUD, list, lifecycle transitions, history) to the
// active Provider in a core/registry.DomainRegistry.
//
// It is the single entry point host code (MCP handlers, CLI handlers,
// services) uses for entity operations without coupling to any specific
// Provider implementation or to typed legacy structs from internal/model.
//
// # Architecture
//
//	caller (MCP / CLI / service)
//	         |
//	         v
//	entityservice.Service     <-- this package
//	         |
//	         v
//	registry.DomainRegistry   (core/registry — Kind -> Provider lookup)
//	         |
//	         v
//	entity.Provider           (core/entity — implemented by plugin or adapter)
//
// # Responsibilities
//
// The facade is a thin dispatch layer that adds exactly three concerns
// on top of the registry:
//
//  1. Per-operation Provider lookup keyed by Kind.
//  2. Capability fail-fast: when the resolved Provider's Capabilities for
//     the Kind do not advertise the requested op, the facade returns
//     entity.ErrServiceUnavailable WITHOUT invoking the Provider method.
//  3. Provider-unavailable failure class: when no Provider is registered
//     for the requested Kind, the facade returns an error wrapping
//     ErrProviderUnavailable (which itself wraps entity.ErrServiceUnavailable
//     so the broader errors.Is check still matches).
//
// All other Provider errors flow back unchanged. The facade never
// interprets or rewrites Provider-returned sentinels.
//
// # Neutrality
//
// This package imports core/entity and core/registry (plus stdlib) and
// nothing else. It MUST NOT import internal/model, internal/storage,
// internal/service, internal/review, plugins/, or sdlc-contract.
// Identifiers in production files MUST NOT contain the domain words
// Task, Release, Project, Journey, Epic, Design, Quest, or Strand;
// these may appear inside *_test.go files when needed to demonstrate
// expressiveness against concrete fixtures.
//
// # Construction
//
// New(reg) accepts a nil *DomainRegistry and treats it as an empty
// registry: every dispatch returns an error wrapping
// ErrProviderUnavailable, Capabilities returns the zero value, and
// Kinds returns an empty slice. This matches the initial walking-skeleton
// state where the host constructs an empty registry by default.
package entityservice
