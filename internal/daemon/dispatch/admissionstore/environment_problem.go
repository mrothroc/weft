package admissionstore

import (
	"context"
	"database/sql"
	"errors"
	"os"

	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// EnvironmentProblemBinding is the provider scope recorded in the admission
// journal for one run. It is inspection evidence, never write authority.
type EnvironmentProblemBinding struct {
	ProviderNamespace string
	Root              string
	TaskID            string
}

// EnvironmentProblemBinding reads the submitted run's provider namespace.
func (s *Store) EnvironmentProblemBinding(ctx context.Context, runID string) (EnvironmentProblemBinding, bool, error) {
	return readEnvironmentProblemBinding(ctx, s.path, runID)
}

// InspectEnvironmentProblemBinding reads, without creating or writing, the
// provider namespace the admission journal recorded for runID.
func InspectEnvironmentProblemBinding(ctx context.Context, dbPath, runID string) (EnvironmentProblemBinding, bool, error) {
	return readEnvironmentProblemBinding(ctx, dbPath, runID)
}

func readEnvironmentProblemBinding(ctx context.Context, dbPath, runID string) (EnvironmentProblemBinding, bool, error) {
	var binding EnvironmentProblemBinding
	if runID == "" {
		return binding, false, nil
	}
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		return binding, false, nil
	} else if err != nil {
		return binding, false, err
	}
	db, err := sql.Open("sqlite", sqliteuri.File(dbPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		return binding, false, err
	}
	defer func() { _ = db.Close() }()
	exists := func(table string) (bool, error) {
		var found bool
		err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)", table).Scan(&found)
		return found, err
	}
	for _, query := range []struct {
		table string
		sql   string
	}{
		{"dispatch_enqueue_submissions", `SELECT namespace FROM dispatch_enqueue_submissions WHERE run_id=? AND namespace<>'' LIMIT 1`},
		{"dispatch_provider_handles", `SELECT namespace FROM dispatch_provider_handles WHERE run_id=? AND namespace<>'' LIMIT 1`},
		{"dispatch_preparations", `SELECT namespace, COALESCE(repo_root,''), COALESCE(task_id,'') FROM dispatch_preparations WHERE bound_run_id=? AND namespace<>'' LIMIT 1`},
	} {
		found, err := exists(query.table)
		if err != nil {
			return binding, false, err
		}
		if !found {
			continue
		}
		if query.table == "dispatch_preparations" {
			err = db.QueryRowContext(ctx, query.sql, runID).Scan(&binding.ProviderNamespace, &binding.Root, &binding.TaskID)
		} else {
			err = db.QueryRowContext(ctx, query.sql, runID).Scan(&binding.ProviderNamespace)
		}
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return binding, false, err
		}
		if binding.ProviderNamespace != "" {
			return binding, true, nil
		}
	}
	return binding, false, nil
}
