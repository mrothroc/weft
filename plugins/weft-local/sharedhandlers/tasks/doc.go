// Package tasks is an earlier spike for a shared tasks-tool handler shared
// between weft-local and the cloud plugin. It is NOT production-ready and
// is NOT wired into either binary. The spike question this package answers:
//
//	Can a single Claim/Complete implementation back both local-SQLite and
//	cloud-BFF storage by depending only on small neutral interfaces?
//
// Verdict and follow-up notes: the bottom line is
// that the *handler-layer logic* (parse task_id-or-id, owner check,
// status-machine check, lifecycle write with OCC, audit best-effort) IS
// extractable to a neutral package — but the cloud backend's current
// CompleteTask shape physically cannot accept agent_id, so the cloud
// adapter MUST route lifecycle writes through UpdateTaskLifecycle (the
// existing /lifecycle endpoint already supports expected_updated_at and
// null clears via the executor_entities path) rather than CompleteTask.
//
// This package intentionally lives under pkg/ (publishable, OSS-bound) so
// the cloud plugin can import it without dragging weft-local internals.
// All persistence-shaped types are defined here; adapters in each plugin
// translate to/from their native models.
package tasks
