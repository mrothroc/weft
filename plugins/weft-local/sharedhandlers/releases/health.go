// Package releases — release-health helper shared between weft-local and
// the cloud plugin's `releases.health` handler.
//
// This file is the canonical source of the health-classification rules
// + response shape for BOTH modes. weft-local consumes it now;
// the cloud plugin's existing `health.HealthClassification` migrates to
// consume it in a follow-up. Once both sides import this package,
// cross-mode equivalence is guaranteed by construction — neither side
// can drift without breaking this package's tests.
//
// The shared types deliberately live in pkg/handlers/releases (already
// the home of the shared Create handler) rather than a sibling package
// so the release-handler surface stays cohesive.

package releases

// HealthMetrics is the task-rollup counted off the release's task list.
// Top-level keys (lowercase JSON) lock the parity contract for the
// `releases.health` response across modes.
type HealthMetrics struct {
	Total      int `json:"total"`
	Completed  int `json:"completed"`
	InProgress int `json:"in_progress"`
	Blocked    int `json:"blocked"`
}

// ReleaseSummary is the release-shaped sub-payload of HealthResponse.
// Intentionally narrow — richer fields (Labels, ReviewedAt, SourceSHA,
// etc.) stay mode-specific and travel through other handlers. The
// fields listed here are the cross-mode-stable subset on which
// equivalence tests assert.
type ReleaseSummary struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
}

// TaskSummary is the task-shaped sub-payload of HealthResponse.tasks[].
// Same narrow-stable-subset principle as ReleaseSummary.
type TaskSummary struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Priority string `json:"priority,omitempty"`
}

// ProjectSummary is the project-shaped sub-payload of HealthResponse.project.
// Narrow-stable-subset matching ReleaseSummary / TaskSummary so cross-mode
// equivalence tests can assert on the same shape. Surfaced by the
// releases.health `include` enum (project/full) added in an earlier change.
type ProjectSummary struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status,omitempty"`
}

// HealthResponse is the canonical JSON shape returned by the
// `releases.health` MCP action in both modes. Top-level keys
// (`release`, `health_classification`, `metrics`, `tasks`, `project`)
// MUST remain stable — cross-mode equivalence tests assert on this exact
// set. The `project` field is OPTIONAL (omitempty) and is populated by
// the `include` enum (project/full). Tasks is similarly populated unless
// the caller passed `include=project` (narrow opt-in).
type HealthResponse struct {
	Release              ReleaseSummary  `json:"release"`
	HealthClassification string          `json:"health_classification"`
	Metrics              HealthMetrics   `json:"metrics"`
	Tasks                []TaskSummary   `json:"tasks,omitempty"`
	Project              *ProjectSummary `json:"project,omitempty"`
}

// HealthClassification computes a release's health label from its
// status + task metrics. Classification rules (precedence top→bottom):
//
//  1. "deployed"    — release status is "deployed" (terminal-success).
//  2. "cancelled"   — release status is "cancelled" (terminal-non-success).
//  3. "at_risk"     — any task is blocked (metrics.Blocked > 0).
//  4. "on_track"    — both completed > 0 AND in_progress > 0.
//  5. "not_started" — completed == 0 AND in_progress == 0.
//  6. "in_progress" — default fall-through (work is in flight but no
//     other rule applies, e.g. completed > 0 with no in_progress, or
//     in_progress > 0 with no completed).
//
// These rules mirror the cloud plugin's existing HealthClassification
// helper. Cloud will migrate to consume this shared function in a
// follow-up so the two sides cannot drift.
func HealthClassification(releaseStatus string, metrics HealthMetrics) string {
	switch releaseStatus {
	case "deployed":
		return "deployed"
	case "cancelled":
		return "cancelled"
	}
	if metrics.Blocked > 0 {
		return "at_risk"
	}
	if metrics.Completed > 0 && metrics.InProgress > 0 {
		return "on_track"
	}
	if metrics.Completed == 0 && metrics.InProgress == 0 {
		return "not_started"
	}
	return "in_progress"
}

// ComputeMetrics counts task statuses into the canonical buckets used
// by HealthClassification. Adapters convert their native task type
// to a status-string slice at the boundary (keeps this package free
// of internal/model dependencies — matches the rest of
// pkg/handlers/releases).
//
// Bucket assignment (per local task lifecycle in
// internal/model/task.go; cloud's smaller status surface is a
// subset and reuses these rules):
//
//   - Completed:  "completed", "verified"
//   - Blocked:    "blocked", "escalated", "waiting_for_human"
//   - InProgress: "in_progress", "reviewing", "claimed",
//     "ready_for_implementation", "design_ready", "needs_design"
//   - Neither:    "todo", "cancelled" (and any unknown status —
//     contributes to Total only, never to a bucket; new lifecycle
//     states surface in TestComputeMetrics_BucketAssignment as
//     unclassified until the mapping is updated).
//
// Total is always len(taskStatuses).
func ComputeMetrics(taskStatuses []string) HealthMetrics {
	m := HealthMetrics{Total: len(taskStatuses)}
	for _, s := range taskStatuses {
		switch s {
		case "completed", "verified":
			m.Completed++
		case "blocked", "escalated", "waiting_for_human":
			m.Blocked++
		case "in_progress", "reviewing", "claimed",
			"ready_for_implementation", "design_ready", "needs_design":
			m.InProgress++
		}
	}
	return m
}
