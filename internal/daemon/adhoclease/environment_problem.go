package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"

	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// EnvironmentProblemBinding is the provider scope already recorded by the
// host for one run. It is read-only inspection evidence, never authority.
type EnvironmentProblemBinding struct {
	ProviderNamespace string
	Root              string
	TaskID            string
}

// InspectEnvironmentProblemBinding reads the task binding recorded for runID.
// An absent database or task binding is not an error; a present but unreadable
// binding is.
func InspectEnvironmentProblemBinding(ctx context.Context, dbPath, runID string) (EnvironmentProblemBinding, bool, error) {
	var binding EnvironmentProblemBinding
	if strings.TrimSpace(runID) == "" {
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
	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='adhoc_task_bindings')").Scan(&exists); err != nil || !exists {
		return binding, false, err
	}
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='adhoc_grants')").Scan(&exists); err != nil || !exists {
		return binding, false, err
	}
	var owner, storeID, taskID, root string
	err = db.QueryRowContext(ctx, `SELECT b.plugin_owner, b.plugin_store_id, COALESCE(b.task_ref,g.task_ref,''), g.source_root
FROM adhoc_task_bindings b JOIN adhoc_grants g ON g.lease_token=b.lease_token
WHERE g.run_id=? AND b.plugin_store_id<>''
ORDER BY CASE WHEN b.phase<>'closed' THEN 0 ELSE 1 END, CAST(g.attempt AS INTEGER) DESC LIMIT 1`, runID).
		Scan(&owner, &storeID, &taskID, &root)
	if errors.Is(err, sql.ErrNoRows) {
		return binding, false, nil
	}
	if err != nil {
		return binding, false, err
	}
	if !strings.HasPrefix(owner, "weft-local") {
		return binding, false, nil
	}
	binding = EnvironmentProblemBinding{
		ProviderNamespace: "weft-local-sqlite:v1:" + storeID,
		Root:              root,
		TaskID:            taskID,
	}
	return binding, true, nil
}
