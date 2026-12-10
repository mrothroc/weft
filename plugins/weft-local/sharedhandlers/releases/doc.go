// Package releases is a shared releases-tool handler
// shared between the local and cloud plugins. The spike question
// it answers:
//
//	Can the pkg/handlers/tasks shared-handler pattern be extended to the
//	releases tool, given the action-semantics divergence on `status`?
//
// The literal-truth proof refactors a single operation — `create` — and
// records the verdict on whether to proceed past create. `create` was
// chosen over `status` because `status` is the action-semantics question
// itself (cloud `releases.status` = poll review session, local
// `releases.status` = release health). This package intentionally does NOT
// attempt to unify `status`; instead the verdict in the knowledge
// decision records whether `status` should be addressed via
// action-versioning (e.g. status_v2), paired-PR backports, or escalation
// to a separate design discussion.
//
// What this package extracts:
//
//   - ReleaseStore narrow interface (CreateRelease only; List/Get/Update
//     are out of scope here and tracked in a follow-up
//     task).
//   - Handler.Create pipeline (validate name+project_id, default status,
//     parse labels via shared ParseLabels, build neutral
//     CreateReleaseParams envelope, call store.CreateRelease).
//   - Neutral Release + CreateParams + sentinel errors so adapters can
//     translate to/from their native model.Release / domain.Release.
//
// Divergences this package closes (per the behavioral divergence catalog):
//
//   - releases-sb-4: cloud's handleCreate drops project_id (schema omits
//     it, handler never reads it). The shared handler validates
//     project_id is non-empty up front, mirroring local
//     internal/service/releases.go Create.
//   - releases-sb-5: cloud's handleCreate (+update+list) drops labels.
//     The shared handler parses labels via ParseLabels and passes them
//     through to the store, mirroring local release creation behavior.
//
// A later change extended the handler with Update/List/Get/Delete/Archive/
// Unarchive/AddDep/RemoveDep/ListDeps so the cross-mode parity contract
// covers the full op set:
//
//   - releases-sb-6 (id vs release_id) — handler reads a single ID; the
//     dispatch wrapper normalizes release_id -> id at the cloud + local
//     entry points. Closed for create/get/delete/archive/unarchive, later
//     completed for update.
//   - releases-sb-7 (empty-string clearing) — UpdateParams uses
//     tri-state pointer semantics (non-nil empty string = clear); the
//     adapter threads the pointer through unchanged. Corrected via the
//     cloud MCP update intercept; already correct on local via
//     internal/model.UpdateRelease.
//   - releases-sb-8 (acceptance_criteria) — REJECTED, not propagated.
//     There is no release-level acceptance column on ANY backend
//     (local model.Release / SQLite, cloud domain.Release / BigQuery /
//     Firestore), so a non-nil value was historically dropped silently
//     at every storage write and never read back. The earlier
//     "propagation" only threaded the value as far as the cloud BFF
//     request body — it never persisted to a column, and the
//     equivalence test asserted propagation against fakes, not
//     persistence. Update() now rejects a non-nil AcceptanceCriteria
//     with ErrInvalid, pointing callers at task/epic acceptance
//     criteria (which ARE modeled, persisted, and consumed by the
//     plan/review gates). User decision 2026-06-16.
//
// Divergences not yet closed (left for the follow-up):
//
//   - releases-sb-1 (status action semantics) — left open.
//   - releases-sb-2/3 (list filter shape, statemap regression)
//   - releases-sb-9 (review swallows task-lookup errors)
//
// This package lives under pkg/ (publishable, OSS-bound) so the cloud
// plugin can import it without dragging weft-local internals. All
// persistence-shaped types are defined here; adapters in each plugin
// translate to/from their native models.
package releases
