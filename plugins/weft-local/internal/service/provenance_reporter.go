// Package service hosts the weft-local plugin's SDLC-specific service-layer
// implementations. The ProvenanceReporter concrete here owns ALL SDLC
// vocabulary interpretation for the provenance-UX surface: it maps the live
// PrerequisitePolicy decision onto the operator-facing PrimerStatus values that
// auth/daemon status renders.
//
// Trick test: renaming "design" to "lab notebook" throughout this file
// AND the sibling SDLCPrerequisitePolicy
// must not require any change to internal/provenance.ProvenanceReporter or to
// any core caller outside this plugin. The reporter never inlines the
// string "design" except inside human-readable VALUES that flow into
// PrimerStatusDetail / NextAction — those are plugin-supplied by
// contract and never leak into core field NAMES.
package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/internal/provenance"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// TaskGetter is the minimal task-store surface the reporter needs: fetch
// the full Task for a recorded session.TaskID so the provenance policy
// can evaluate against the current task status + acceptance criteria.
// Implementations live in plugin packages (the production wiring uses
// the host's TaskStore directly via a tiny adapter); tests inject a
// hand-built map.
//
// The interface is local-to-plugin: keeping it here (rather than
// importing storage.TaskStore) avoids dragging the full task-store
// surface into the reporter's dependency graph. A future contributor
// can swap it for storage.TaskStore.GetTask without changing the
// reporter's signature.
type TaskGetter interface {
	GetTask(ctx context.Context, id string) (*model.Task, error)
}

// SDLCProvenanceReporter implements provenance.ProvenanceReporter for the SDLC
// workflow. It composes the existing collaborators (no duplication):
//
//   - WorkSessionStore: source of active session records
//   - PrerequisitePolicy: source of "what primer kind does this task
//     need?" — used to render the "missing primer" detail text
//   - TaskGetter: fetches the per-session task so the policy can evaluate
//
// The reporter is read-only — it never writes to the WorkSessionStore.
// Errors from the underlying stores/policies are surfaced verbatim so
// the caller (auth/daemon status enrichment) can render them in the
// dedicated provenance_error field.
type SDLCProvenanceReporter struct {
	sessions storage.WorkSessionStore
	prereq   PrerequisitePolicy
	tasks    TaskGetter
}

// provenanceSessionPageSize bounds each storage read without imposing a
// correctness ceiling. listAllActiveSessions advances through every page, so
// hosts with more than one batch of active sessions still receive a complete
// status view.
const provenanceSessionPageSize = 100

// NewSDLCProvenanceReporter constructs the SDLC provenance reporter.
// All three dependencies are REQUIRED — a nil session store, prereq policy,
// or task getter would produce silently-wrong
// status output (no row data, no decisions). Panicking at construction
// makes production wiring fail loudly.
func NewSDLCProvenanceReporter(
	sessions storage.WorkSessionStore,
	prereq PrerequisitePolicy,
	tasks TaskGetter,
) *SDLCProvenanceReporter {
	if sessions == nil {
		panic("SDLCProvenanceReporter: sessions store is required")
	}
	if prereq == nil {
		panic("SDLCProvenanceReporter: prereq policy is required")
	}
	if tasks == nil {
		panic("SDLCProvenanceReporter: task getter is required")
	}
	return &SDLCProvenanceReporter{
		sessions: sessions,
		prereq:   prereq,
		tasks:    tasks,
	}
}

// Compile-time guard: SDLCProvenanceReporter satisfies the core
// interface. Pins the signature so a core refactor breaks the build
// here rather than silently dropping the reporter at runtime.
var _ provenance.ProvenanceReporter = (*SDLCProvenanceReporter)(nil)

// PolicyOwner returns the canonical plugin name. The auth/daemon status
// surface uses this to attribute the policy_owner field.
func (r *SDLCProvenanceReporter) PolicyOwner() string {
	return "weft-local"
}

// ActiveProvenance implements provenance.ProvenanceReporter. Returns one row
// per active work session in the given repoRoot (empty = no filter).
// When zero sessions match, returns a SINGLE synthetic
// no_active_session row so callers never need to handle an empty slice
// as a special case.
//
// Algorithm:
//
//  1. List WorkSessionStatusActive sessions from the store, pushing the
//     repoRoot filter into WorkSessionFilter when non-empty.
//  2. If no sessions match: return [{no_active_session}].
//  3. For each matching session:
//     a. session.DirtyTreeHash != "" -> render dirty_baseline row
//     (overrides primer status; the work's diff is mixed with
//     pre-existing changes, so the policy result would be incomplete).
//     b. Fetch the task. If the task is not found (deleted, stale),
//     render a best-effort row with PrimerStatus=unknown and a detail
//     hint because the policy cannot run without the task.
//     c. Call prereq.CheckPrerequisites(force=false). MayBegin=true maps to
//     ok; MayBegin=false maps to missing with RequiredPrimers rendered in the
//     detail. Timestamp ordering is intentionally absent: authorship continuity
//     now owns the design-to-implementation assurance.
//  5. Populate NextAction per the documented value reference.
func (r *SDLCProvenanceReporter) ActiveProvenance(ctx context.Context, repoRoot string) ([]provenance.ProvenanceStatus, error) {
	all, err := r.listAllActiveSessions(ctx, repoRoot)
	if err != nil {
		return nil, fmt.Errorf("list active work sessions: %w", err)
	}

	if len(all) == 0 {
		// Uniform "nothing to report" row so callers always get a
		// populated slice. NextAction empty (nothing to act on).
		return []provenance.ProvenanceStatus{{
			PrimerStatus: provenance.PrimerStatusNoActiveSession,
			PolicyOwner:  r.PolicyOwner(),
		}}, nil
	}

	rows := make([]provenance.ProvenanceStatus, 0, len(all))
	for _, s := range all {
		row := r.rowForSession(ctx, s)
		rows = append(rows, row)
	}
	return rows, nil
}

// listAllActiveSessions fetches EVERY active work session matching the
// repoRoot filter by paging through ListWorkSessions with an advancing
// Offset until the store returns a short (< provenanceSessionPageSize) page.
//
// The previous implementation hard-coded Limit:100 with no pagination,
// silently dropping the 101st+ active session — a host with more than
// 100 concurrent active sessions would have had its provenance status
// truncated without warning. Correctness of the status surface must not
// depend on a guessed ceiling: pagination continues until the store has
// no more rows. The store orders sessions deterministically
// (created_at DESC, id DESC) so Offset-based paging is stable within a
// single call.
func (r *SDLCProvenanceReporter) listAllActiveSessions(ctx context.Context, repoRoot string) ([]model.WorkSession, error) {
	var all []model.WorkSession
	for offset := 0; ; offset += provenanceSessionPageSize {
		page, err := r.sessions.ListWorkSessions(ctx, storage.WorkSessionFilter{
			RepoRoot: repoRoot,
			Status:   model.WorkSessionStatusActive,
			Limit:    provenanceSessionPageSize,
			Offset:   offset,
		})
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		// A page shorter than the requested size means the store has no
		// more rows — we've exhausted the active sessions.
		if len(page) < provenanceSessionPageSize {
			break
		}
	}
	return all, nil
}

// rowForSession builds a single ProvenanceStatus from one active session.
// Split out so the per-session decision tree is easy to read and unit
// tests can target it directly via the public ActiveProvenance surface.
func (r *SDLCProvenanceReporter) rowForSession(ctx context.Context, s model.WorkSession) provenance.ProvenanceStatus {
	row := provenance.ProvenanceStatus{
		ActiveSessionID: s.ID,
		TaskID:          s.TaskID,
		ReleaseID:       s.ReleaseID,
		AgentID:         s.AgentID,
		BaselineSHA:     s.BaselineGitSHA,
		// timefmt-format-allow: field of the ProvenanceStatus report DTO, not a SQLite column
		StartedAt:   s.StartedAt.UTC().Format(time.RFC3339),
		PolicyOwner: r.PolicyOwner(),
	}

	// Dirty baseline overrides primer status. The session's work diff is
	// mixed with pre-existing uncommitted changes, so an otherwise-clean
	// prerequisite result would be misleading. Operators must clean the
	// tree and restart.
	if s.DirtyTreeHash != "" {
		row.PrimerStatus = provenance.PrimerStatusDirtyBaseline
		row.PrimerStatusDetail = "session opened against a workspace with uncommitted changes"
		row.NextAction = "commit or stash workspace changes and begin a fresh session"
		return row
	}

	// Release-scoped sessions (TaskID empty) cannot run the per-task
	// policy; render the row as OK with no detail. Release deployment owns
	// its independent task/review/git checks rather than this status view.
	if s.TaskID == "" {
		row.PrimerStatus = provenance.PrimerStatusOK
		row.PrimerStatusDetail = "release-scoped session (no per-task primer policy applies)"
		return row
	}

	task, err := r.tasks.GetTask(ctx, s.TaskID)
	if err != nil {
		// Missing task is unusual but possible (deleted under us). Render
		// best-effort: we cannot compute primer status without the task.
		// Surface as unknown with a hint so operators know to investigate.
		row.PrimerStatus = provenance.PrimerStatusUnknown
		if errors.Is(err, model.ErrNotFound) {
			row.PrimerStatusDetail = fmt.Sprintf("task %s not found (deleted or stale session)", s.TaskID)
		} else {
			row.PrimerStatusDetail = fmt.Sprintf("task lookup failed: %v", err)
		}
		row.NextAction = "investigate the stale/deleted task reference; the primer policy could not be evaluated"
		return row
	}

	result, err := r.prereq.CheckPrerequisites(ctx, task, false)
	if err != nil {
		row.PrimerStatus = provenance.PrimerStatusUnknown
		row.PrimerStatusDetail = fmt.Sprintf("policy evaluation failed: %v", err)
		row.NextAction = "retry status; if it persists, inspect the prerequisite policy error in the detail"
		return row
	}

	if result.MayBegin {
		row.PrimerStatus = provenance.PrimerStatusOK
		return row
	}

	prereqDetail := describeRequired(result.RequiredPrimers)
	row.PrimerStatus = provenance.PrimerStatusMissing
	if prereqDetail != "" {
		row.PrimerStatusDetail = fmt.Sprintf("task requires primer: %s", prereqDetail)
	} else {
		row.PrimerStatusDetail = result.Reason
		if row.PrimerStatusDetail == "" {
			row.PrimerStatusDetail = "task prerequisite policy did not allow work to begin"
		}
	}
	row.NextAction = "satisfy the task prerequisite and retry"
	return row
}

// describeRequired renders the prereq.RequiredPrimers list as a compact
// human-readable string for the PrimerStatusDetail field. Kept local
// so the reporter's only dependency on the service package is the policy
// interfaces themselves.
func describeRequired(refs []PrimerRef) string {
	if len(refs) == 0 {
		return ""
	}
	out := ""
	for i, r := range refs {
		if i > 0 {
			out += ", "
		}
		out += fmt.Sprintf("%s (%s)", r.Type, r.State)
	}
	return out
}
