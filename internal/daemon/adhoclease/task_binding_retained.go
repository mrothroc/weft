package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// ErrorKindTaskBindingRetained is the typed refusal for a fresh dispatch of a
// task whose earlier run left an unresolved ad hoc binding. The task binding
// unique index (plugin_owner, plugin_store_id, task_ref WHERE phase<>'closed')
// is what makes the collision; the refusal names the recovery command instead
// of surfacing raw SQLite text.
const ErrorKindTaskBindingRetained = "adhoc_task_binding_retained"

// TaskBindingRetainedError names the retained binding that blocks a redispatch
// and the exact recovery-list command that settles it. It never carries raw
// storage text: Error() states identity only, and PublicAdhocError() is the one
// sanitized envelope offered to callers.
type TaskBindingRetainedError struct {
	BindingID string
	RunID     string
	TaskRef   string
	Command   []string
}

func (e *TaskBindingRetainedError) Error() string {
	switch {
	case e.BindingID == "" && e.TaskRef == "":
		return "task already has a retained ad hoc binding"
	case e.BindingID == "":
		return "task " + e.TaskRef + " already has a retained ad hoc binding"
	case e.TaskRef == "":
		return "retained ad hoc binding " + e.BindingID + " from run " + e.RunID
	default:
		return "task " + e.TaskRef + " already has retained ad hoc binding " + e.BindingID + " from run " + e.RunID
	}
}

// PublicAdhocError exposes the typed fields the text and JSON dispatch outputs
// render: the error kind, the binding and run that left it, and the exact
// recover-binding command.
func (e *TaskBindingRetainedError) PublicAdhocError() *transport.ProtocolError {
	details := map[string]any{
		daemonproto.ErrorKindDetailKey: ErrorKindTaskBindingRetained,
		"binding_id":                   e.BindingID,
		"run_id":                       e.RunID,
		"task_ref":                     e.TaskRef,
	}
	if len(e.Command) != 0 {
		details["recover_binding_command"] = strings.Join(e.Command, " ")
	}
	return &transport.ProtocolError{
		Code:    transport.ProtocolCodeConflict,
		Message: "task has a retained ad hoc binding from an earlier run",
		Details: details,
	}
}

// TaskBindingRetainedFailure renders a retained recovery-list row as the typed
// refusal. It reuses the row's command builder, so no second command format is
// composed here.
func TaskBindingRetainedFailure(row BindingRecoveryEntry) error {
	return &TaskBindingRetainedError{
		BindingID: row.ID,
		RunID:     row.Run,
		TaskRef:   row.Task,
		Command:   append([]string(nil), row.Command...),
	}
}

// RetainedTaskBinding returns the unresolved binding that blocks a fresh
// dispatch for owner/store/task, or nil when none is retained. The partial
// unique index adhoc_task_bindings_unresolved_task is keyed only by
// (plugin_owner,plugin_store_id,task_ref), so its scope is store-wide: a
// redispatch from a linked git worktree shares one daemon.db even though its
// source root differs. The lookup therefore must not filter by source; it
// prefers a binding whose grant recorded the caller's root, and otherwise
// names the originating root so the recovery command targets the right worktree.
func (s *Store) RetainedTaskBinding(ctx context.Context, source, owner, storeID, taskRef string) (*BindingRecoveryEntry, error) {
	if source == "" || owner == "" || storeID == "" || taskRef == "" {
		return nil, nil
	}
	var id, bindingSource string
	err := s.db.QueryRowContext(ctx, `SELECT b.binding_id, g.source_root FROM adhoc_task_bindings b
JOIN adhoc_grants g USING(lease_token)
WHERE b.plugin_owner=? AND b.plugin_store_id=? AND b.task_ref=? AND b.phase<>'closed'
ORDER BY (g.source_root = ?) DESC, b.binding_id LIMIT 1`, owner, storeID, taskRef, source).Scan(&id, &bindingSource)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.retainedBinding(ctx, s.db, bindingSource, id)
}

// errTaskBindingRetained is the in-transaction sentinel for "an unresolved
// binding for this task already exists". RequestTaskBinding translates it (and
// the unique index backstop) through RetainedTaskBinding so the refusal carries
// the recovery command.
var errTaskBindingRetained = errors.New("task binding retained")

// isUnresolvedTaskBindingConflict maps the partial unique index violation on
// (plugin_owner, plugin_store_id, task_ref) to the retained-binding sentinel.
// The four-column UNIQUE that also names lease_token is a different conflict
// and is left to the caller as ErrConflict.
func isUnresolvedTaskBindingConflict(err error) bool {
	var coded *sqlite.Error
	if !errors.As(err, &coded) || coded.Code() != sqlite3.SQLITE_CONSTRAINT_UNIQUE {
		return false
	}
	text := coded.Error()
	return strings.Contains(text, "adhoc_task_bindings.plugin_owner") &&
		strings.Contains(text, "adhoc_task_bindings.task_ref") &&
		!strings.Contains(text, "lease_token")
}
