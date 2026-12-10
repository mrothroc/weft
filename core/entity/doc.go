// Package entity defines the host-facing, domain-neutral contract for
// plugin-owned records.
//
// Scope: contract types and interfaces only. This package contains no
// registry, router, adapter, persistence, or plugin implementation.
//
// Neutrality rule:
//
//   - Identifiers and normative comments in this package use only generic
//     record vocabulary.
//   - This package must not import internal packages, plugin packages, or
//     workflow data packages.
//   - Concrete kind names, fields, and lifecycle stages belong to plugins.
//
// Contract layers:
//
//  1. Identity: Kind, Ref, Record.
//  2. Calls: create, get, list, update, delete, batch update, and optional
//     custom action operations.
//  3. Filtering: Filter, FieldPredicate, Op, Page.
//  4. Lifecycle: LifecycleStage, LifecycleOp, Transition.
//  5. Validation: ValidationProvider, ValidationOp, ValidationResult.
//  6. Provider: Provider, ActionProvider, Capabilities.
//  7. Errors: stable sentinels plus JSON error-code mappings.
//
// Optimistic concurrency is expressed with opaque version tokens. Providers
// compare tokens for equality only; callers must not parse them.
package entity
