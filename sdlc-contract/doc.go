// Package sdlccontract publishes the canonical SDLC contract used by every weft
// SDLC plugin implementation.
//
// The contract is data-only. It publishes two kinds of shared SDLC data:
//
//   - four lifecycle YAML files describing the SDLC state machines
//     (software-engineering, design-lifecycle, release-lifecycle,
//     escalation-lifecycle), and
//   - eight SDLC doc markdown bodies — the planning topics (release-planning,
//     design-documents, acceptance-criteria, dependency-management) and the
//     agent/lifecycle topics (task-lifecycle, agent-onboarding,
//     agent-supervision, planning-workflow) — that every SDLC plugin surfaces
//     via `weft docs get topic=<name>`.
//
// It carries no runtime logic, no gates, no plugin code — those are the
// responsibility of each plugin implementation. The single Go type it exports
// (Doc) is inert metadata pairing a topic name with its one-line description.
// By owning both the workflow definition and the doc bodies, this module gives
// every plugin a single source of truth and makes it impossible for two plugins
// to silently diverge on what the SDLC workflow — or its guidance docs —
// actually is.
//
// # Public API
//
// Lifecycles:
//
//   - FS()  returns the embedded YAML files as an fs.FS rooted at "workflows/".
//   - Read(name)        returns the raw bytes for the named lifecycle.
//   - MustRead(name)    is Read + panic on error; safe at package init time.
//   - Names()           returns the canonical lifecycle names in deterministic
//     order.
//
// SDLC docs:
//
//   - DocsFS()   returns the embedded markdown files as a concrete embed.FS
//     rooted at "docs/" (the concrete type lets host callers register topics
//     with the docs registry directly).
//   - ReadDoc(name)     returns the raw markdown bytes for the named topic.
//   - Docs()            returns the canonical SDLC doc topics (name +
//     description) in deterministic order.
//   - DocNames()        returns the canonical SDLC doc topic names in
//     deterministic order.
//
// # Module path and scope
//
// The module path is wefthq.dev/weft/sdlc-contract, nested under the
// weft module. It is stdlib-only on purpose: any Go consumer (a weft plugin,
// a third-party tool, a future OSS replacement, the gen-lifecycle codegen)
// can import it without dragging in extra dependencies.
//
// Validation of YAML bytes is intentionally NOT part of this module's
// runtime API. Consumers should validate via core/process.ParseProcessYAML
// (the canonical parser) or their own equivalent. The package's tests do
// validate parse-success as a sanity check, but those test deps do not
// propagate to consumers.
//
// # Versioning and OSS extraction
//
// Future releases use subdir-aware Git tags of the form
// `sdlc-contract/vX.Y.Z`. The module can be extracted to its own repo via
// `git filter-repo --subdirectory-filter sdlc-contract` if/when its OSS
// release cadence diverges from weft's.
package sdlccontract
