package sqlite

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestValidateTaskLifecycleState(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name        string
		status      string
		claimedBy   string
		claimedAt   *time.Time
		completedAt *time.Time
		wantErr     bool
		errContains string
	}{
		// in_progress invariant: non-empty claimed_by required.
		{name: "in_progress empty claimed_by rejected", status: "in_progress", claimedBy: "", wantErr: true, errContains: "non-empty claimed_by"},
		{name: "in_progress whitespace claimed_by rejected", status: "in_progress", claimedBy: "   ", wantErr: true, errContains: "non-empty claimed_by"},
		{name: "in_progress non-empty claimed_by nil claimed_at allowed", status: "in_progress", claimedBy: "agent-1", claimedAt: nil},
		{name: "in_progress non-empty claimed_by with claimed_at allowed", status: "in_progress", claimedBy: "agent-1", claimedAt: &now},

		// claimed invariant: non-empty claimed_by AND non-nil claimed_at required.
		{name: "claimed empty claimed_by rejected", status: "claimed", claimedBy: "", claimedAt: &now, wantErr: true, errContains: "non-empty claimed_by"},
		{name: "claimed nil claimed_at rejected", status: "claimed", claimedBy: "agent-1", claimedAt: nil, wantErr: true, errContains: "claimed_at"},
		{name: "claimed valid", status: "claimed", claimedBy: "agent-1", claimedAt: &now},

		// completed invariant: non-nil completed_at AND claim fields cleared.
		{name: "completed nil completed_at rejected", status: "completed", claimedBy: "", completedAt: nil, wantErr: true, errContains: "completed_at"},
		{name: "completed lingering claimed_by rejected", status: "completed", claimedBy: "agent-1", completedAt: &now, wantErr: true, errContains: "claim fields"},
		{name: "completed lingering claimed_at rejected", status: "completed", claimedBy: "", claimedAt: &now, completedAt: &now, wantErr: true, errContains: "claim fields"},
		{name: "completed valid", status: "completed", claimedBy: "", claimedAt: nil, completedAt: &now},

		// Unconstrained statuses.
		{name: "todo no constraint", status: "todo"},
		{name: "blocked no constraint", status: "blocked"},
		{name: "cancelled no constraint", status: "cancelled"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateTaskLifecycleState(model.TaskStatus(tt.status), tt.claimedBy, tt.claimedAt, tt.completedAt)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("validateTaskLifecycleState(%q, %q) = nil; want error", tt.status, tt.claimedBy)
				}
				if !errors.Is(err, model.ErrInvalid) {
					t.Fatalf("error = %v; want model.ErrInvalid", err)
				}
				if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Fatalf("error = %q; want it to contain %q", err.Error(), tt.errContains)
				}
			} else if err != nil {
				t.Fatalf("validateTaskLifecycleState(%q, %q) = %v; want nil", tt.status, tt.claimedBy, err)
			}
		})
	}
}

func TestRepairSQL_ClaimedTasks(t *testing.T) {
	nowExpr := "strftime('%Y-%m-%dT%H:%M:%fZ','now')"
	auditSQL, repairSQL := repairClaimedTasksSQL(nowExpr)

	if !strings.Contains(auditSQL, "task_status_log") {
		t.Errorf("auditSQL should insert into task_status_log, got: %s", auditSQL)
	}
	if !strings.Contains(auditSQL, "pre-migration repair: malformed claimed lifecycle row") {
		t.Errorf("auditSQL should contain reason string")
	}
	if !strings.Contains(auditSQL, nowExpr) {
		t.Errorf("auditSQL should embed nowExpr %q", nowExpr)
	}
	if !strings.Contains(repairSQL, "status = 'todo'") {
		t.Errorf("repairSQL should revert status to todo")
	}
	if !strings.Contains(repairSQL, "WHERE status = 'claimed'") {
		t.Errorf("repairSQL should filter claimed rows")
	}
}

func TestRepairSQL_InProgressTasks(t *testing.T) {
	nowExpr := "strftime('%Y-%m-%dT%H:%M:%fZ','now')"
	auditSQL, repairSQL := repairInProgressTasksSQL(nowExpr)

	if !strings.Contains(auditSQL, "task_status_log") {
		t.Errorf("auditSQL should insert into task_status_log")
	}
	if !strings.Contains(auditSQL, "stale empty-agent in_progress claim") {
		t.Errorf("auditSQL should contain reason string")
	}
	if !strings.Contains(auditSQL, nowExpr) {
		t.Errorf("auditSQL should embed nowExpr %q", nowExpr)
	}
	if !strings.Contains(repairSQL, "WHERE status = 'in_progress'") {
		t.Errorf("repairSQL should filter in_progress rows")
	}
	if !strings.Contains(repairSQL, "status = 'todo'") {
		t.Errorf("repairSQL should revert status to todo")
	}
}

func TestRepairSQL_CompletedTasks(t *testing.T) {
	nowExpr := "strftime('%Y-%m-%dT%H:%M:%fZ','now')"
	auditSQL, repairSQL := repairCompletedTasksSQL(nowExpr)

	if !strings.Contains(auditSQL, "task_status_log") {
		t.Errorf("auditSQL should insert into task_status_log")
	}
	if !strings.Contains(auditSQL, "malformed completed lifecycle row") {
		t.Errorf("auditSQL should contain reason string")
	}
	if !strings.Contains(auditSQL, nowExpr) {
		t.Errorf("auditSQL should embed nowExpr %q", nowExpr)
	}
	if !strings.Contains(repairSQL, "WHERE status = 'completed'") {
		t.Errorf("repairSQL should filter completed rows")
	}
	if !strings.Contains(repairSQL, "COALESCE") {
		t.Errorf("repairSQL should use COALESCE for completed_at")
	}
}

// TestRepairSQL_SafetyContract asserts the narrow safety invariant that lets
// schema_lifecycle_repair.go be an authorized task-lifecycle SQL owner (see
// the allowlist comment in
// plugins/weft-local/internal/service/lifecycle_writes_guard_test.go): the
// repair SQL may ONLY revert malformed rows to a safe state. It must never set
// an arbitrary status, and it must always clear the claim fields. Claimed and
// in_progress repairs revert to 'todo'; the completed repair leaves the
// (terminal) status untouched and backfills completed_at via COALESCE. This
// keeps the migration-repair path from becoming a backdoor for arbitrary
// lifecycle writes.
func TestRepairSQL_SafetyContract(t *testing.T) {
	nowExpr := "strftime('%Y-%m-%dT%H:%M:%fZ','now')"

	for _, tc := range []struct {
		name         string
		fn           func(string) (string, string)
		wantSetTodo  bool // repair flips status to 'todo'
		wantSetCompl bool // repair backfills completed_at (and must not set status)
	}{
		{"claimed", repairClaimedTasksSQL, true, false},
		{"in_progress", repairInProgressTasksSQL, true, false},
		{"completed", repairCompletedTasksSQL, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, repairSQL := tc.fn(nowExpr)

			// Scope the assignment checks to the SET clause only — the WHERE
			// clause legitimately filters on `status = '<malformed-state>'`
			// and must not be mistaken for a write.
			setClause := repairSQL
			if idx := strings.Index(repairSQL, "WHERE"); idx >= 0 {
				setClause = repairSQL[:idx]
			}

			// The only status the repair path may write is 'todo'. Any other
			// `status = '<x>'` assignment in the SET clause would be an
			// arbitrary lifecycle write.
			for _, m := range statusAssignmentRE.FindAllStringSubmatch(setClause, -1) {
				if m[1] != "todo" {
					t.Errorf("repairSQL SET clause writes status = '%s'; the only allowed repair status is 'todo'", m[1])
				}
			}
			if tc.wantSetTodo && !strings.Contains(setClause, "status = 'todo'") {
				t.Errorf("%s repair must revert status to 'todo'", tc.name)
			}
			if tc.wantSetCompl {
				if statusAssignmentRE.MatchString(setClause) {
					t.Errorf("completed repair must NOT write status (terminal); SET clause: %s", setClause)
				}
				if !strings.Contains(setClause, "completed_at = COALESCE(") {
					t.Errorf("completed repair must backfill completed_at via COALESCE")
				}
			}

			// Every repair must clear the claim fields so a reverted row holds
			// no stale ownership.
			if !strings.Contains(setClause, "claimed_by = ''") {
				t.Errorf("%s repair must clear claimed_by", tc.name)
			}
			if !strings.Contains(setClause, "claimed_at = NULL") {
				t.Errorf("%s repair must clear claimed_at", tc.name)
			}
		})
	}
}

// statusAssignmentRE matches a SQL `status = '<value>'` assignment so the
// repair safety contract can assert which statuses the repair path may write.
var statusAssignmentRE = regexp.MustCompile(`status\s*=\s*'([^']*)'`)
