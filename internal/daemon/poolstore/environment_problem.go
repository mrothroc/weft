package poolstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// EnvironmentProblemBinding is the provider scope recorded by a coordinated
// pool run. It is read-only inspection evidence, never authority.
type EnvironmentProblemBinding struct {
	ProviderNamespace string
	Root              string
	TaskID            string
}

// EnvironmentProblemBinding reads the provider scope from the pool commands
// already retained for runID.
func (s *Store) EnvironmentProblemBinding(ctx context.Context, runID string) (EnvironmentProblemBinding, bool, error) {
	return s.readEnvironmentProblemBinding(ctx, runID)
}

// ReadEnvironmentProblemBinding opens the existing catalog read-only. An
// absent database or catalog has no binding and creates nothing.
func ReadEnvironmentProblemBinding(ctx context.Context, canonicalRoot, runID string) (EnvironmentProblemBinding, bool, error) {
	var binding EnvironmentProblemBinding
	if !filepath.IsAbs(canonicalRoot) {
		return binding, false, ErrInvalid
	}
	root, err := filepath.EvalSymlinks(canonicalRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return binding, false, nil
		}
		return binding, false, err
	}
	if root != canonicalRoot {
		return binding, false, ErrInvalid
	}
	path := filepath.Join(root, ".weft", "daemon.db")
	return InspectEnvironmentProblemBinding(ctx, path, runID)
}

// InspectEnvironmentProblemBinding reads the existing database at dbPath
// without creating tables, rows, or a missing file.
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
	s := &Store{db: db, root: filepath.Dir(filepath.Dir(dbPath))}
	return s.readEnvironmentProblemBinding(ctx, runID)
}

func (s *Store) readEnvironmentProblemBinding(ctx context.Context, runID string) (EnvironmentProblemBinding, bool, error) {
	var binding EnvironmentProblemBinding
	if strings.TrimSpace(runID) == "" {
		return binding, false, nil
	}
	var catalog bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='pool_runs')`).Scan(&catalog); err != nil || !catalog {
		return binding, false, err
	}
	var rowKey, taskRef string
	var request []byte
	err := s.db.QueryRowContext(ctx, `SELECT row_key, COALESCE(task_ref,''), request FROM pool_runs WHERE run_id=?`, runID).Scan(&rowKey, &taskRef, &request)
	if errors.Is(err, sql.ErrNoRows) {
		return binding, false, nil
	}
	if err != nil {
		return binding, false, err
	}
	binding.TaskID = taskRef
	type leaseRequest struct {
		OccurrenceKey string `json:"occurrence_key"`
	}
	var lease leaseRequest
	_ = json.Unmarshal(request, &lease)

	rows, err := s.db.QueryContext(ctx, `SELECT intent FROM pool_operations WHERE run_row=? AND intent IS NOT NULL ORDER BY created_at, op_key`, rowKey)
	if err != nil {
		return binding, false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var intent []byte
		if err := rows.Scan(&intent); err != nil {
			return binding, false, err
		}
		var record struct {
			Payload []byte `json:"Payload"`
		}
		if err := json.Unmarshal(intent, &record); err != nil {
			return binding, false, err
		}
		var command struct {
			Ref struct {
				Scope struct {
					ProjectRoot       string `json:"project_root"`
					ProviderNamespace string `json:"provider_namespace"`
				} `json:"scope"`
			} `json:"ref"`
			Adopt *struct {
				ExpectedDedupNamespaceID string `json:"expected_dedup_namespace_id"`
			} `json:"adopt,omitempty"`
		}
		if err := json.Unmarshal(record.Payload, &command); err != nil {
			continue
		}
		binding.Root = command.Ref.Scope.ProjectRoot
		binding.ProviderNamespace = command.Ref.Scope.ProviderNamespace
		if binding.ProviderNamespace == "" && command.Adopt != nil {
			binding.ProviderNamespace = command.Adopt.ExpectedDedupNamespaceID
		}
		if binding.ProviderNamespace != "" {
			return binding, true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return binding, false, err
	}
	return binding, false, nil
}
