package sqlite

import (
	"context"
	"database/sql"
	"log/slog"
	"slices"
	"time"
)

// Repair existing dispatch sessions without changing schema or lease authority.
func migrateV53ToV54(tx *sql.Tx) error {
	// Older partial stores can lack this optional table until schema initialization.
	// Absence proves there are no session rows to repair; other errors are fatal.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='work_sessions'`).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return nil
	}

	summary, err := repairLegacyDispatchSessions(tx)
	roots := make([]string, 0, len(summary))
	for root := range summary {
		roots = append(roots, root)
	}
	slices.Sort(roots)
	if len(roots) == 0 {
		roots = []string{""}
		summary.root("")
	}
	for _, root := range roots {
		counts := summary[root]
		level := slog.LevelInfo
		phase := "step_applied_commit_pending"
		for reason := range counts.PreservedByReason {
			switch reason {
			case "missing_task", "malformed_metadata", "malformed_timestamp", "current_binding_unresolved", "root_or_backend_unknown", "terminal_time_unknown", "lease_state_unknown", "reservation_or_unlinked":
				level = slog.LevelWarn
			}
		}
		if err != nil {
			level = slog.LevelWarn
			phase = "step_failed"
		}
		slog.Log(context.Background(), level, "work-session migration repair summary",
			"migration_from", 53, "migration_to", 54, "phase", phase, "repo_root", root,
			"active_scanned", counts.ActiveScanned, "closed_applied", counts.ClosedApplied, "preserved_total", counts.PreservedTotal,
			"closed_by_reason", counts.ClosedByReason, "preserved_by_reason", counts.PreservedByReason, "terminal_status_counts", counts.TerminalStatuses,
			"queue_quiescent", counts.QueueQuiescent, "live_lease", counts.LiveLease, "queue_observation_unknown", counts.QueueUnknown,
			"sample_session_ids", counts.Samples, "truncated_samples", counts.Truncated, "error", err)
	}
	return err
}
