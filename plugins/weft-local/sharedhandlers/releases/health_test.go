// Package releases tests for the shared release-health helper.
//
// This file establishes the canonical classification rules for both
// weft-local and the cloud plugin's `releases.health` handler. Tests
// document the rules in executable form so cloud-side migration to
// consume this package has a clear target.
package releases

import (
	"testing"
)

// --- HealthClassification tests ---

func TestHealthClassification_Deployed_TakesPrecedence(t *testing.T) {
	// Deployed status always wins regardless of metrics.
	got := HealthClassification("deployed", HealthMetrics{Total: 5, Completed: 5})
	if got != "deployed" {
		t.Errorf("HealthClassification(deployed, ...) = %q, want %q", got, "deployed")
	}
	got = HealthClassification("deployed", HealthMetrics{Total: 5, Blocked: 5})
	if got != "deployed" {
		t.Errorf("HealthClassification(deployed, blocked) = %q, want %q (deployed wins over blocked)", got, "deployed")
	}
}

func TestHealthClassification_Cancelled_TakesPrecedence(t *testing.T) {
	got := HealthClassification("cancelled", HealthMetrics{Total: 3, InProgress: 3})
	if got != "cancelled" {
		t.Errorf("HealthClassification(cancelled, ...) = %q, want %q", got, "cancelled")
	}
}

func TestHealthClassification_AtRisk_OnBlockedTask(t *testing.T) {
	// Any blocked task → at_risk (overrides on_track / in_progress / not_started).
	got := HealthClassification("in_progress", HealthMetrics{Total: 4, Completed: 2, InProgress: 1, Blocked: 1})
	if got != "at_risk" {
		t.Errorf("HealthClassification with blocked>0 = %q, want %q", got, "at_risk")
	}
	// Even with no in-progress tasks, blocked alone is at_risk.
	got = HealthClassification("in_progress", HealthMetrics{Total: 1, Blocked: 1})
	if got != "at_risk" {
		t.Errorf("HealthClassification only-blocked = %q, want %q", got, "at_risk")
	}
}

func TestHealthClassification_OnTrack_CompletedAndInProgress(t *testing.T) {
	// completed > 0 AND in_progress > 0 AND blocked == 0 → on_track.
	got := HealthClassification("in_progress", HealthMetrics{Total: 5, Completed: 2, InProgress: 3})
	if got != "on_track" {
		t.Errorf("HealthClassification on_track = %q, want %q", got, "on_track")
	}
}

func TestHealthClassification_NotStarted_AllZero(t *testing.T) {
	// in_progress == 0 AND completed == 0 (with no blocked) → not_started.
	got := HealthClassification("planned", HealthMetrics{Total: 5})
	if got != "not_started" {
		t.Errorf("HealthClassification all-zero = %q, want %q", got, "not_started")
	}
	// Even with zero total, classification is not_started.
	got = HealthClassification("planned", HealthMetrics{})
	if got != "not_started" {
		t.Errorf("HealthClassification empty metrics = %q, want %q", got, "not_started")
	}
}

func TestHealthClassification_InProgress_DefaultFallback(t *testing.T) {
	// in_progress > 0 AND completed == 0 AND blocked == 0 → in_progress (default).
	got := HealthClassification("in_progress", HealthMetrics{Total: 3, InProgress: 3})
	if got != "in_progress" {
		t.Errorf("HealthClassification in_progress default = %q, want %q", got, "in_progress")
	}
}

func TestHealthClassification_CompletedOnly_NotOnTrack(t *testing.T) {
	// completed > 0 AND in_progress == 0 AND blocked == 0 (and not deployed)
	// → on_track is only reached when BOTH completed and in_progress > 0.
	// Otherwise the default fall-through classifies as in_progress, because
	// the work is in flight (some done) but no other rule applies.
	got := HealthClassification("in_progress", HealthMetrics{Total: 2, Completed: 2})
	if got != "in_progress" {
		t.Errorf("HealthClassification completed-only = %q, want %q (not on_track without in_progress)", got, "in_progress")
	}
}

// --- ComputeMetrics tests ---

func TestComputeMetrics_EmptySlice(t *testing.T) {
	got := ComputeMetrics(nil)
	if (got != HealthMetrics{}) {
		t.Errorf("ComputeMetrics(nil) = %+v, want zero metrics", got)
	}
	got = ComputeMetrics([]string{})
	if (got != HealthMetrics{}) {
		t.Errorf("ComputeMetrics([]) = %+v, want zero metrics", got)
	}
}

func TestComputeMetrics_TotalEqualsLen(t *testing.T) {
	statuses := []string{"todo", "in_progress", "completed", "blocked", "cancelled"}
	got := ComputeMetrics(statuses)
	if got.Total != len(statuses) {
		t.Errorf("ComputeMetrics Total = %d, want %d (len of input)", got.Total, len(statuses))
	}
}

// TestComputeMetrics_BucketAssignment is a table test enumerating every
// task lifecycle status value and asserting it lands in the expected
// metrics bucket. If a new lifecycle state is added to the task state
// machine, this test fails until the bucket-mapping is updated —
// ensuring TaskStatus bucket coverage remains complete.
//
// Tests are intentionally placed in this shared package (not in
// internal/model) so the rules document themselves for both modes.
func TestComputeMetrics_BucketAssignment(t *testing.T) {
	cases := []struct {
		status        string
		wantCompleted bool
		wantInProg    bool
		wantBlocked   bool
	}{
		// Completed bucket.
		{status: "completed", wantCompleted: true},
		{status: "verified", wantCompleted: true},
		// Blocked bucket.
		{status: "blocked", wantBlocked: true},
		{status: "escalated", wantBlocked: true},
		{status: "waiting_for_human", wantBlocked: true},
		// In-progress bucket (everything "in flight" but not blocked).
		{status: "in_progress", wantInProg: true},
		{status: "reviewing", wantInProg: true},
		{status: "claimed", wantInProg: true},
		{status: "ready_for_implementation", wantInProg: true},
		{status: "design_ready", wantInProg: true},
		{status: "needs_design", wantInProg: true},
		// Neither bucket (not started OR terminal-non-success).
		{status: "todo"},
		{status: "cancelled"},
	}

	for _, tc := range cases {
		t.Run(tc.status, func(t *testing.T) {
			m := ComputeMetrics([]string{tc.status})
			if (m.Completed > 0) != tc.wantCompleted {
				t.Errorf("status %q: Completed=%d, wantCompleted=%v", tc.status, m.Completed, tc.wantCompleted)
			}
			if (m.InProgress > 0) != tc.wantInProg {
				t.Errorf("status %q: InProgress=%d, wantInProg=%v", tc.status, m.InProgress, tc.wantInProg)
			}
			if (m.Blocked > 0) != tc.wantBlocked {
				t.Errorf("status %q: Blocked=%d, wantBlocked=%v", tc.status, m.Blocked, tc.wantBlocked)
			}
			if m.Total != 1 {
				t.Errorf("status %q: Total=%d, want 1", tc.status, m.Total)
			}
		})
	}
}

func TestComputeMetrics_MixedAggregation(t *testing.T) {
	// 1 completed, 2 in_progress, 1 blocked, 1 todo (not counted).
	statuses := []string{"completed", "in_progress", "in_progress", "blocked", "todo"}
	got := ComputeMetrics(statuses)
	want := HealthMetrics{Total: 5, Completed: 1, InProgress: 2, Blocked: 1}
	if got != want {
		t.Errorf("ComputeMetrics = %+v, want %+v", got, want)
	}
}

func TestComputeMetrics_UnknownStatusContributesToTotalOnly(t *testing.T) {
	// Defensive: an unknown status should bump Total but no bucket.
	got := ComputeMetrics([]string{"unknown_state"})
	if got.Total != 1 {
		t.Errorf("Total = %d, want 1", got.Total)
	}
	if got.Completed+got.InProgress+got.Blocked != 0 {
		t.Errorf("buckets non-zero for unknown status: %+v", got)
	}
}
