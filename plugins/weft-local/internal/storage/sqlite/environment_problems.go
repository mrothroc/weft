package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// EnvironmentFailure checks the complete signed reason before task history or
// notifications can see it. Only the producer can safely rewrite that reason.
func EnvironmentFailure(reason string, secrets ...string) (*executor.EnvironmentProblem, error) {
	if !strings.HasPrefix(reason, executor.EnvironmentProblemCode+"/") && reason != executor.EnvironmentProblemCode {
		return nil, nil
	}
	problem, ok := executor.EnvironmentProblemFromReason(reason)
	if !ok || !safeEnvironmentText(reason, secrets...) {
		return nil, errors.New("invalid or unsafe environment report")
	}
	return &problem, nil
}

func safeEnvironmentText(text string, secrets ...string) bool {
	matcher, err := redaction.Environment(os.Environ())
	if err != nil || matcher.ReplaceWithPolicy(text) != text {
		return false
	}
	// Lease tokens belong only to this request, not the global inventory.
	return len(secrets) == 0 || redaction.New(secrets...).Replace(text) == text
}

// EnvironmentTerminal carries only the authenticated correlation, never a token.
type EnvironmentTerminal struct {
	Root, Source, RunID, ExecutionID, Generation, Operation, TaskID string
	Attempt                                                         uint64
}

// RecordEnvironmentProblem requires the same transaction that blocked the task.
// Replay is handled by the terminal owner, never by upserting history here.
func RecordEnvironmentProblem(ctx context.Context, tx storage.Store, b EnvironmentTerminal, p executor.EnvironmentProblem, now time.Time) error {
	t, err := completionTransactionStore(tx)
	if err != nil {
		return err
	}
	if !p.Valid() || !safeEnvironmentText(p.Detail) || !filepath.IsAbs(b.Root) ||
		!daemonproto.ValidLifecycleGeneration(b.Generation) || !daemonproto.ValidLifecycleID(b.RunID) ||
		!daemonproto.ValidLifecycleID(b.ExecutionID) {
		return errors.New("invalid environment terminal")
	}
	res, err := t.tx.ExecContext(ctx, `INSERT INTO run_environment_problems
 (root,run_id,attempt,source,execution_id,generation,operation,project_id,task_id,lifetime,kind,detail,occurred_at,pending)
 SELECT ?,?,?,?,?,?,?,t.project_id,t.id,i.lifetime,?,?,?,1
 FROM tasks t JOIN adhoc_task_incarnations i ON i.task_id=t.id
 WHERE t.id=? AND t.status='blocked'`, storage.CanonicalQueueRoot(b.Root), b.RunID, b.Attempt, b.Source, b.ExecutionID, b.Generation, b.Operation, p.Kind, p.Detail, timefmt.Format(now), b.TaskID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("environment terminal requires a blocked task")
	}
	return nil
}

// HasWorkerEnvironmentProblem distinguishes a conflicting ordinary retry from an ordinary duplicate.
func HasWorkerEnvironmentProblem(ctx context.Context, tx storage.Store, root string, b executor.LeaseBinding) (bool, error) {
	t, err := completionTransactionStore(tx)
	if err != nil {
		return false, err
	}
	var found bool
	err = t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM run_environment_problems WHERE root=? AND run_id=? AND attempt=? AND source='worker' AND execution_id=?)`, storage.CanonicalQueueRoot(root), b.Run.RunID, b.Run.Attempt, b.ExecutionID).Scan(&found)
	return found, err
}

// ReadEnvironmentProblems binds the selector to the local store and pages one snapshot.
func ReadEnvironmentProblems(ctx context.Context, store storage.Store, p daemonproto.EnvironmentProblemsParams) (json.RawMessage, error) {
	at, run, attempt, err := p.AfterPosition()
	if err != nil {
		return nil, err
	}
	out := daemonproto.EnvironmentProblemsResult{EnvironmentProblemsParams: p, Items: []daemonproto.EnvironmentProblemRow{}}
	err = storage.ReadTx(ctx, store, func(tx storage.Store) (readErr error) {
		t, err := completionTransactionStore(tx)
		if err != nil {
			return err
		}
		ns, err := queueDedupNamespace(ctx, t.tx)
		if err != nil {
			return err
		}
		if ns != p.ProviderNamespace {
			return errors.New("environment report provider mismatch")
		}
		query := `SELECT source,run_id,attempt,execution_id,generation,project_id,task_id,occurred_at,kind,detail,pending
 FROM run_environment_problems WHERE root=? AND (?='' OR project_id=?)`
		args := []any{p.Root, p.ProjectID, p.ProjectID}
		if p.Mode == "inspect" {
			query += " AND run_id=? ORDER BY attempt DESC LIMIT 1"
			args = append(args, p.RunID)
		} else {
			query += " AND pending=1 AND (occurred_at,run_id,attempt)>(?,?,?) ORDER BY occurred_at,run_id,attempt LIMIT ?"
			args = append(args, at, run, attempt, p.Limit+1)
		}
		rows, err := t.tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer func() { readErr = errors.Join(readErr, rows.Close()) }()
		for rows.Next() {
			if p.Limit > 0 && len(out.Items) == p.Limit {
				out.Next = p.Cursor(out.Items[p.Limit-1])
				break
			}
			var r daemonproto.EnvironmentProblemRow
			if err = rows.Scan(&r.Source, &r.RunID, &r.Attempt, &r.ExecutionID, &r.Generation, &r.ProjectID, &r.TaskID, &r.OccurredAt, &r.Kind, &r.Detail, &r.Pending); err != nil {
				return err
			}
			if !safeEnvironmentText(r.Detail) {
				return errors.New("unsafe stored environment report")
			}
			out.Items = append(out.Items, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	if _, err = daemonproto.DecodeEnvironmentProblemsResult(raw, p); err != nil {
		return nil, err
	}
	return raw, nil
}
