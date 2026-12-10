// Package entityservice provides the weft-local plugin's concrete
// implementation of the neutral entity.Provider contract defined in
// core/entity. The host-side facade in internal/entityservice routes
// neutral entity operations to instances of this Provider.
//
// # Architecture
//
//	host facade (internal/entityservice)
//	         |
//	         v
//	registry.DomainRegistry (Kind -> Provider lookup)
//	         |
//	         v
//	weft-local Provider (THIS PACKAGE) -- 1:1 mirror of entity.Provider
//	         |
//	         v
//	per-kind adapter (one file per entity kind)
//	         |
//	         v
//	internal/service.*Service (typed weft-local business logic)
//	         |
//	         v
//	internal/storage.*Store (typed weft-local persistence)
//
// # Responsibilities
//
// The Provider in this package is a thin dispatch shim plus a registry of
// per-kind adapters. Each adapter is responsible for:
//
//  1. Translating an entity.Op (neutral map[string]any payload, neutral
//     Filter, neutral Ref) into the corresponding typed weft-local
//     service call.
//  2. Translating the typed response (model.Project, model.Task, etc.)
//     back into entity.Record with map[string]any Data.
//  3. Translating model.Err* sentinels (plugins/weft-local/internal/model)
//     into the canonical core/apperrors sentinels that core/entity
//     re-exports. The local model.Err* values are distinct error.New
//     instances; errors.Is across them does NOT match without the
//     translation step.
//  4. Preserving OCC semantics: weft-local uses time-based OCC via
//     UpdatedAt.Format(time.RFC3339Nano) as the opaque Version token in
//     entity.Record.
//
// # Supported kinds
//
// This package implements entity.Provider for the 11 weft-local entity
// kinds:
//
//   - project
//   - epic
//   - journey
//   - release
//   - task
//   - design
//   - review_result
//   - decision
//   - task_dependency
//   - release_dependency
//   - status_log
//
// review_result and status_log are read-only at this surface. The two
// *_dependency kinds are immutable edges: they can be created, listed, and
// deleted, but not updated. design also implements entity.ValidationProvider
// for validate-only create/update/transition checks.
//
// # OCC token format
//
// The opaque entity.Record.Version field is the entity's UpdatedAt
// (or CreatedAt for immutable kinds) formatted as time.RFC3339Nano. The
// adapter parses the token back to time.Time when forwarding to the
// service layer's ExpectedUpdatedAt parameter. Callers MUST treat the
// token as opaque and only echo it back via op.IfMatchVersion.
//
// # Sentinel translation
//
// model.ErrNotFound -> apperrors.ErrNotFound (re-exported as entity.ErrNotFound)
// model.ErrConflict -> apperrors.ErrConflict
// model.ErrInvalid -> apperrors.ErrInvalid
// model.ErrForbidden -> apperrors.ErrForbidden
// model.ErrUnauthorized -> apperrors.ErrUnauthorized
// model.ErrQueued -> apperrors.ErrQueued
//
// The translation is performed by the shared errors.go helper. The
// translated error preserves the original error's message via fmt.Errorf
// %w wrapping, so callers see the same human-readable text while
// errors.Is succeeds against the canonical sentinels.
package entityservice
